package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type uaLoadRuntime struct {
	pool    *pgxpool.Pool
	app     *application
	cfg     uaLoadSeedConfig
	now     time.Time
	cookies []string
	seed    uaLoadSeedResult
	server  *httptest.Server
	trace   *uaLoadExplainTrace
}

// This caller owns all authority/source truth. The COPY helper owns projections only.
func newUALoadRuntime(t *testing.T, full bool) *uaLoadRuntime {
	t.Helper()
	original := testDB(t)
	config := original.Config()
	config.MaxConns = 8
	trace := &uaLoadExplainTrace{}
	config.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	original.Close()
	t.Cleanup(pool.Close)
	cfg := uaLoadPureConfig()
	cfg.Now = time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	cfg.FullDays = 7
	if full || os.Getenv("PULSE_UA_LOAD") == "footprint" {
		cfg.FullDays = 90
		cfg.IntentsPerDay = 100000
		cfg.OutcomesPerDay = 100000
	}
	if os.Getenv("PULSE_UA_LOAD") == "footprint" {
		cfg.FullDays = 2
	}
	r := &uaLoadRuntime{pool: pool, cfg: cfg, now: cfg.Now, trace: trace}
	c := testConfig()
	c.AuthMode = "local"
	c.PoolSize = 8
	r.app = New(c, pool, &fakeML{})
	store := r.app.store
	store.WithUAClock(func() time.Time { return r.now }).WithUAProducer("research", "", "api").WithUASources(true, cfg.Subjects[0].Eligibility.Sources)
	ledger, err := ualedger.Create(filepath.Join(t.TempDir(), "independent-ledger"))
	if err != nil {
		t.Fatal(err)
	}
	store.WithUALedgerGuard(ledger)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	var role int64
	if err = pool.QueryRow(ctx, `INSERT INTO auth_role(name)VALUES('synthetic load runtime')RETURNING id`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for _, key := range cfg.Subjects[0].Eligibility.Authorization.Permissions {
		keys = append(keys, string(key))
	}
	keys = append(keys, "ua.product.read", "ua.usage.self.read", "wells.update", "wells.export", "checks.run", "equipment_passports.update")
	exec(`INSERT INTO auth_role_permission(role_id,permission_key)SELECT $1,k FROM unnest($2::text[])k ON CONFLICT DO NOTHING`, role, keys)
	oldest := cfg.Now.Truncate(24*time.Hour).AddDate(0, 0, -cfg.FullDays)
	for i := range cfg.Subjects {
		cookie := fmt.Sprintf("synthetic-ua-load-session-%03d", i)
		digest := sha256.Sum256([]byte(cookie))
		cfg.Subjects[i].SessionDigest = hex.EncodeToString(digest[:])
		var id int64
		if err = pool.QueryRow(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope,organization_scope,authz_epoch)VALUES($1,'Synthetic load','unused','viewer','{"funds":["operational"]}','{"kind":"organization","ngdu_id":null,"department_id":null}',1)RETURNING id`, fmt.Sprintf("ua-runtime-%03d", i)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO auth_user_role(user_id,role_id)VALUES($1,$2)`, id, role)
		exec(`INSERT INTO auth_session(token_hash,user_id,authz_epoch,created_at,expires_at)VALUES($1,$2,1,$3,$4)`, cfg.Subjects[i].SessionDigest, id, oldest, cfg.Now.AddDate(1, 0, 0))
		exec(`INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES($1,$2,$3,$4,$5)`, id, cfg.CohortID, cfg.AppScope, cfg.CohortVersion, oldest)
		exec(`INSERT INTO ua_policy_notice(subject_id,policy_version,acknowledged_at)VALUES($1,$2,$3)`, id, cfg.PolicyVersion, oldest)
		cfg.Subjects[i].Eligibility.Authorization, err = store.Authorization(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if e := cfg.Subjects[i].Eligibility.Authorization.Require(); e != nil {
			t.Fatal("invalid caller authorization", e)
		}
		r.cookies = append(r.cookies, cookie)
	}
	exec(`INSERT INTO well(ngdu,department)VALUES(0,0)`)
	exec(`UPDATE ua_activation SET generation=1,policy_approved=true,policy_version='p1',restore_ready=true,collection=true,tasks=true,self_history=true,manager_usage=true,product=true,feedback=true,cutoff_at=$1`, oldest)
	// Source/well and all100 roles are fixed synthetic truth across this interval.
	opts := uaIngestOptions(&r.now, domain.UAIngestLimits{})
	r.app.http.UAAccess, err = service.NewUAAccess(store, opts)
	if err != nil {
		t.Fatal(err)
	}
	r.app.http.UAUsage, err = service.NewUAUsage(store, opts)
	if err != nil {
		t.Fatal(err)
	}
	r.app.http.UATasks, err = service.NewUATasks(store, opts)
	if err != nil {
		t.Fatal(err)
	}
	r.app.http.UAResults, err = service.NewUAResults(store, opts)
	if err != nil {
		t.Fatal(err)
	}
	r.app.http.Access, err = service.NewAccess(store, true)
	if err != nil {
		t.Fatal(err)
	}
	r.app.http.Access.WithRBACMode(domain.RBACEnforce)
	r.cfg = cfg
	var beforeWAL string
	if err = pool.QueryRow(ctx, `SELECT pg_current_wal_lsn()::text`).Scan(&beforeWAL); err != nil {
		t.Fatal(err)
	}
	seedStarted := time.Now()
	r.seed, err = seedUALoad(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO ua_task(creator_id,assignee_id,visibility,status,title,description,due_date,org_kind,app_scope,cohort_version)SELECT id,id,'personal','assigned','Synthetic load task','','2026-12-01','organization','research','' FROM auth_user CROSS JOIN generate_series(1,100)`)
	var walBytes string
	if err = pool.QueryRow(ctx, `SELECT pg_wal_lsn_diff(pg_current_wal_lsn(),$1::pg_lsn)::text`, beforeWAL).Scan(&walBytes); err != nil {
		t.Fatal(err)
	}
	t.Logf("actual seed_elapsed=%s wal_generated_bytes=%s", time.Since(seedStarted), walBytes)
	// ANALYZE does not change indexes/constraints/durability or application limits.
	rows, err := pool.Query(ctx, `SELECT relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relkind='r'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err = rows.Scan(&table); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		exec(`ANALYZE ` + pgx.Identifier{config.ConnConfig.RuntimeParams["search_path"], table}.Sanitize())
	}
	r.server = httptest.NewServer(r.app.Handler())
	t.Cleanup(r.server.Close)
	t.Logf("load fixture full=%t counts=%+v pool_max=%d", full, struct{ Intents, Deliveries, Outcomes int64 }{r.seed.Intents, r.seed.DeliveryRows, r.seed.Outcomes}, pool.Config().MaxConns)
	return r
}
func (r *uaLoadRuntime) request(ctx context.Context, subject int, method, path string, body any, headers ...map[string]string) (int, []byte, error) {
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, r.server.URL+"/api/v1"+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.AddCookie(&http.Cookie{Name: "pulse_session", Value: r.cookies[subject]})
	req.Header.Set("Content-Type", "application/json")
	for _, group := range headers {
		for key, value := range group {
			req.Header.Set(key, value)
		}
	}
	response, err := r.server.Client().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	raw, err = io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, raw, err
}

type uaLoadSamples struct {
	mu      sync.Mutex
	Latency []time.Duration
	Codes   map[int]int
	Errors  int
}

func (s *uaLoadSamples) add(d time.Duration, code int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Latency = append(s.Latency, d)
	if s.Codes == nil {
		s.Codes = map[int]int{}
	}
	s.Codes[code]++
	if err != nil {
		s.Errors++
	}
}
func (s *uaLoadSamples) p95() time.Duration {
	sort.Slice(s.Latency, func(i, j int) bool { return s.Latency[i] < s.Latency[j] })
	if len(s.Latency) == 0 {
		return 0
	}
	return s.Latency[(len(s.Latency)*95-1)/100]
}

// Explicit opt-in only: tiny is a harness/footprint check, full is capacity evidence.
func TestUALoadAcceptance(t *testing.T) {
	profile := os.Getenv("PULSE_UA_LOAD")
	if profile != "tiny" && profile != "full" && profile != "footprint" {
		t.Skip("explicit PULSE_UA_LOAD=tiny|footprint|full required")
	}
	r := newUALoadRuntime(t, profile == "full")
	var size int64
	if err := r.pool.QueryRow(context.Background(), `SELECT sum(pg_total_relation_size(c.oid)) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relkind IN('r','m')`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	t.Logf("actual schema_relation_bytes=%d", size)
	rows, e := r.pool.Query(context.Background(), `SELECT relname,pg_table_size(c.oid),pg_indexes_size(c.oid) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relkind='r' AND relname IN('ua_intent','ua_intent_delivery','ua_outcome','ua_eligibility_day','ua_ingest_day','ua_ingest_rate','ua_task') ORDER BY relname`)
	if e != nil {
		t.Fatal(e)
	}
	for rows.Next() {
		var name string
		var tableBytes, indexBytes int64
		if e = rows.Scan(&name, &tableBytes, &indexBytes); e != nil {
			rows.Close()
			t.Fatal(e)
		}
		t.Logf("actual relation=%s table_bytes=%d index_bytes=%d", name, tableBytes, indexBytes)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		t.Fatal(e)
	}

	r.trace.enabled.Store(true)
	code, raw, err := r.request(context.Background(), 0, "GET", "/ua/product?window_days=7", nil)
	r.trace.enabled.Store(false)
	if err != nil || code != 200 {
		if profile == "full" {
			t.Errorf("full report probe code=%d err=%v body=%s", code, err, raw)
		} else {
			t.Fatalf("report code=%d err=%v body=%s", code, err, raw)
		}
	}
	t.Logf("report bytes=%d", len(raw))
	if profile == "full" {
		r.measure(t)
		r.explain(t)
	}
}

// Arrival times are paced independently of response latency; all counts are bounded.
func uaLoadAtRate(count, rps int, call func(int) (int, error)) *uaLoadSamples {
	out := &uaLoadSamples{}
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		if delay := time.Until(start.Add(time.Duration(i) * time.Second / time.Duration(rps))); delay > 0 {
			time.Sleep(delay)
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			at := time.Now()
			code, err := call(i)
			out.add(time.Since(at), code, err)
		}(i)
	}
	wg.Wait()
	return out
}
func (r *uaLoadRuntime) tokens(t *testing.T) []string {
	t.Helper()
	tokens := make([]string, 100)
	for i := range tokens {
		code, raw, e := r.request(context.Background(), i, "GET", "/ua/capabilities", nil)
		var caps domain.UACapabilities
		if e != nil || code != 200 || json.Unmarshal(raw, &caps) != nil || caps.Collection.Token == nil {
			t.Fatalf("collection capability %d code%d err%v", i, code, e)
		}
		tokens[i] = *caps.Collection.Token
	}
	return tokens
}
func (r *uaLoadRuntime) measure(t *testing.T) {
	t.Helper()
	// A saturated91-day fixture has no honest current-day new-event headroom.
	// Phase1 measures full-capacity reads and exact slot1 replays, never rejection as throughput.
	tokens := r.tokens(t)
	var task, ingest *uaLoadSamples
	reports := &uaLoadSamples{}
	self := &uaLoadSamples{}
	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		task = uaLoadAtRate(600, 20, func(i int) (int, error) {
			code, raw, e := r.request(context.Background(), i%100, "GET", "/ua/tasks?view=self&limit=100", nil)
			if code == 200 {
				var page domain.UATaskPage
				if json.Unmarshal(raw, &page) != nil || len(page.Items) > 100 {
					e = fmt.Errorf("unbounded task page")
				}
			}
			return code, e
		})
	}()
	go func() {
		defer wg.Done()
		ingest = uaLoadAtRate(750, 25, func(i int) (int, error) {
			si := i % 100
			body := uaBatch(tokens[si], r.seed.Replay[si].Events...)
			code, raw, e := r.request(context.Background(), si, "POST", "/ua/intents", body)
			if code == 200 {
				var out domain.UAIngestResult
				if json.Unmarshal(raw, &out) != nil || len(out.Accepted) != 20 || !uaLoadAllReplay(out.Accepted) || len(out.Rejected) != 0 {
					e = fmt.Errorf("exact replay not accepted")
				}
			}
			return code, e
		})
	}()
	for worker := 0; worker < 2; worker++ {
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				path := "/ua/product?window_days=90"
				samples := reports
				if i%2 == 1 {
					path = "/ua/usage/self?window_days=90"
					samples = self
				}
				at := time.Now()
				code, _, e := r.request(context.Background(), worker, "GET", path, nil)
				samples.add(time.Since(at), code, e)
			}
		}(worker)
	}
	wg.Wait()
	uaLoadCheckBudget(t, "full_tasks_20RPS_30s", task, 500*time.Millisecond)
	uaLoadCheckBudget(t, "full_replay_25RPS_30s", ingest, 500*time.Millisecond)
	uaLoadCheckBudget(t, "full_product_2concurrent", reports, 2*time.Second)
	uaLoadCheckBudget(t, "full_self_2concurrent", self, 2*time.Second)
	r.measureSourceWriter(t)
	// Phase2 advances the explicit synthetic clock naturally; old first-day rows
	// stay physically present but are expired by read-time TTL. No quota rows reset.
	r.now = r.now.AddDate(0, 0, 1)
	tokens = r.tokens(t)
	admitted := uaLoadAtRate(750, 25, func(i int) (int, error) {
		si := i % 100
		events := make([]domain.UAIntentEvent, 20)
		for j := range events {
			events[j] = uaIntent(900000 + i*20 + j)
		}
		code, raw, e := r.request(context.Background(), si, "POST", "/ua/intents", uaBatch(tokens[si], events...))
		if code == 200 {
			var out domain.UAIngestResult
			if json.Unmarshal(raw, &out) != nil || len(out.Accepted) != 20 || uaLoadAnyReplay(out.Accepted) || len(out.Rejected) != 0 {
				e = fmt.Errorf("new admission not accepted")
			}
		}
		return code, e
	})
	uaLoadCheckBudget(t, "new_admission_nextday_25RPS_30s", admitted, 500*time.Millisecond)
	var physical, retained int64
	if e := r.pool.QueryRow(context.Background(), `SELECT count(*),count(*)FILTER(WHERE accepted_at>=$1::timestamptz-interval '90 days')FROM ua_intent`, r.now.Truncate(24*time.Hour)).Scan(&physical, &retained); e != nil {
		t.Fatal(e)
	}
	t.Logf("nextday actual physical_intents=%d logical_retained_intents=%d", physical, retained)
	if physical != 9115000 || retained != 9015000 {
		t.Errorf("unexpected new-admission counts %d/%d", physical, retained)
	}
}
func uaLoadCheckBudget(t *testing.T, label string, samples *uaLoadSamples, budget time.Duration) {
	t.Helper()
	p95 := samples.p95()
	t.Logf("metric=%s n=%d p95=%s status=%v validation_errors=%d budget=%s", label, len(samples.Latency), p95, samples.Codes, samples.Errors, budget)
	if samples.Errors != 0 || samples.Codes[200] != len(samples.Latency) || p95 > budget {
		t.Errorf("budget failed %s", label)
	}
}

func uaLoadAllReplay(events []domain.UAIntentAccepted) bool {
	for _, e := range events {
		if !e.Replay {
			return false
		}
	}
	return true
}
func uaLoadAnyReplay(events []domain.UAIntentAccepted) bool {
	for _, e := range events {
		if e.Replay {
			return true
		}
	}
	return false
}

func (r *uaLoadRuntime) measureSourceWriter(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	var intents [10][]string
	for si := 0; si < 10; si++ {
		rows, e := r.pool.Query(ctx, `SELECT intent_id::text FROM ua_intent WHERE subject_id=$1 AND accepted_day=$2 AND action='well_card.save_metadata' ORDER BY intent_id LIMIT 42`, r.cfg.Subjects[si].Eligibility.Authorization.AccountID, r.cfg.Now.Truncate(24*time.Hour))
		if e != nil {
			t.Fatal(e)
		}
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				t.Fatal(e)
			}
			intents[si] = append(intents[si], id)
		}
		e = rows.Err()
		rows.Close()
		if e != nil || len(intents[si]) != 42 {
			t.Fatal("source correlation fixture incomplete", e)
		}
	}
	var off, on *uaLoadSamples
	for _, enabled := range []bool{false, true} {
		// Explicit same-day phase boundary; existing rotating counters advance normally.
		r.now = r.now.Add(time.Minute)
		if _, e := r.pool.Exec(ctx, `UPDATE ua_activation SET collection=$1 WHERE id`, enabled); e != nil {
			t.Fatal(e)
		}
		tokens := []string(nil)
		phase := "off"
		if enabled {
			tokens = r.tokens(t)
			phase = "on"
		}
		var revision, eventsBefore, originsBefore, outboxBefore int64
		if e := r.pool.QueryRow(ctx, `SELECT (SELECT revision FROM well WHERE id=1),(SELECT count(*)FROM well_event WHERE well_id=1),(SELECT count(*)FROM well_event WHERE well_id=1 AND ua_origin IS NOT NULL),(SELECT count(*)FROM ua_capture_outbox WHERE source_kind='well_event')`).Scan(&revision, &eventsBefore, &originsBefore, &outboxBefore); e != nil {
			t.Fatal(e)
		}
		samples := &uaLoadSamples{}
		for i := 0; i < 420; i++ {
			si := i % 10
			headers := map[string]string{}
			if enabled {
				headers["X-Pulse-UA-Intent"] = intents[si][i/10]
				headers["X-Pulse-UA-Token"] = tokens[si]
			}
			label, ordinal := "warmup", i
			if i >= 20 {
				label = "timed"
				ordinal = i - 20
			}
			at := time.Now()
			code, raw, e := r.request(ctx, si, "PATCH", "/wells/1", struct {
				Responsible string `json:"responsible"`
				Revision    int64  `json:"revision"`
			}{fmt.Sprintf("ua-source-%s-%d", label, ordinal), revision}, headers)
			elapsed := time.Since(at)
			var response struct {
				Revision int64 `json:"revision"`
			}
			if code == 200 {
				if json.Unmarshal(raw, &response) != nil || response.Revision != revision+1 {
					e = fmt.Errorf("source revision not advanced")
				} else {
					revision = response.Revision
				}
			}
			if i >= 20 {
				samples.add(elapsed, code, e)
			}
		}
		var eventsAfter, originsAfter, outboxAfter int64
		if e := r.pool.QueryRow(ctx, `SELECT (SELECT count(*)FROM well_event WHERE well_id=1),(SELECT count(*)FROM well_event WHERE well_id=1 AND ua_origin IS NOT NULL),(SELECT count(*)FROM ua_capture_outbox WHERE source_kind='well_event')`).Scan(&eventsAfter, &originsAfter, &outboxAfter); e != nil {
			t.Fatal(e)
		}
		t.Logf("sourcewriter phase=%s changed_events=%d ua_origins=%d outbox_rows=%d", phase, eventsAfter-eventsBefore, originsAfter-originsBefore, outboxAfter-outboxBefore)
		if eventsAfter-eventsBefore != 420 {
			t.Error("source writer did not perform420changed revisions")
		}
		if enabled && (originsAfter-originsBefore != 420 || outboxAfter-outboxBefore != 420) {
			t.Error("active source capture path not proven")
		}
		t.Logf("sourcewriter phase=%s raw_latency_ns=%v", phase, uaLoadNanoseconds(samples.Latency))
		if enabled {
			on = samples
		} else {
			off = samples
		}
	}
	off95, on95 := off.p95(), on.p95()
	t.Logf("sourcewriter=current_gatecost n=400_each off_p95=%s on_p95=%s ratio=%.4f off_status=%v on_status=%v errors=%d/%d", off95, on95, float64(on95)/float64(off95), off.Codes, on.Codes, off.Errors, on.Errors)
	if off.Errors != 0 || on.Errors != 0 || off.Codes[200] != 400 || on.Codes[200] != 400 {
		t.Error("source writer failed business requests")
	}
	baseline, e := strconv.ParseInt(os.Getenv("PULSE_UA_SOURCE_BASELINE_P95_NS"), 10, 64)
	if e != nil || baseline <= 0 {
		t.Error("actual pinned511d source baseline P95 required; gatecost is not whole-change proof")
		return
	}
	t.Logf("sourcewriter=pinned511d_vs_current baseline_p95_ns=%d current_p95_ns=%d regression_percent=%.3f", baseline, on95.Nanoseconds(), (float64(on95.Nanoseconds())/float64(baseline)-1)*100)
	if float64(on95.Nanoseconds()) > float64(baseline)*1.10 {
		t.Error("source writer whole-change regression exceeds10percent")
	}
}

func uaLoadNanoseconds(samples []time.Duration) []int64 {
	out := make([]int64, len(samples))
	for i, d := range samples {
		out[i] = d.Nanoseconds()
	}
	return out
}

// The seeded second delivery is the real source-header alias, not a third alias
// that would be denied while the primary business PATCH silently succeeds.
func TestUALoadHeaderAliasCaptureTiny(t *testing.T) {
	if os.Getenv("PULSE_UA_LOAD") != "tiny" {
		t.Skip("explicit bounded load caller required")
	}
	r := newUALoadRuntime(t, false)
	r.now = r.now.Add(time.Minute)
	tokens := r.tokens(t)
	var intent string
	for _, event := range r.seed.Replay[0].Events {
		if event.ActionID == "well_card.save_metadata" {
			intent = event.IntentID
			break
		}
	}
	if intent == "" {
		t.Fatal("missing synthetic metadata correlation")
	}
	code, raw, e := r.request(context.Background(), 0, "PATCH", "/wells/1", struct {
		Responsible string `json:"responsible"`
		Revision    int64  `json:"revision"`
	}{"ua-source-tiny", 1}, map[string]string{"X-Pulse-UA-Intent": intent, "X-Pulse-UA-Token": tokens[0]})
	if e != nil || code != 200 {
		t.Fatalf("primary source code%d err%v body%s", code, e, raw)
	}
	var events, origins, outbox, attributed, quota int64
	if e = r.pool.QueryRow(context.Background(), `SELECT (SELECT count(*)FROM well_event),(SELECT count(*)FROM well_event WHERE ua_origin IS NOT NULL),(SELECT count(*)FROM ua_capture_outbox WHERE source_kind='well_event'),(SELECT count(*)FROM ua_capture_outbox WHERE source_kind='well_event' AND intent_id=$1 AND subject_id=$2),(SELECT accepted_count FROM ua_ingest_day WHERE day=$3 AND subject_id=0)`, intent, r.cfg.Subjects[0].Eligibility.Authorization.AccountID, r.cfg.Now.Truncate(24*time.Hour)).Scan(&events, &origins, &outbox, &attributed, &quota); e != nil {
		t.Fatal(e)
	}
	if events != 1 || origins != 1 || outbox != 1 || attributed != 1 || quota != 1600 {
		t.Fatalf("source header did not exercise active exact alias: events%d origins%d outbox%d attributed%d dayquota%d", events, origins, outbox, attributed, quota)
	}
	t.Log("real source header: changed revision1, origin1, attributed outbox1, unchanged event quota1600")
}

type uaLoadCapturedQuery struct {
	SQL  string
	Args []any
}
type uaLoadExplainTrace struct {
	enabled atomic.Bool
	mu      sync.Mutex
	queries []uaLoadCapturedQuery
}

func (trace *uaLoadExplainTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !trace.enabled.Load() || len(data.SQL) > 16384 || !(strings.HasPrefix(data.SQL, "SELECT") || strings.HasPrefix(data.SQL, "WITH")) || !(strings.Contains(data.SQL, "ua_intent") || strings.Contains(data.SQL, "ua_outcome")) {
		return ctx
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if len(trace.queries) >= 8 {
		return ctx
	}
	for _, q := range trace.queries {
		if q.SQL == data.SQL {
			return ctx
		}
	}
	trace.queries = append(trace.queries, uaLoadCapturedQuery{data.SQL, append([]any(nil), data.Args...)})
	return ctx
}
func (trace *uaLoadExplainTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (r *uaLoadRuntime) explain(t *testing.T) {
	t.Helper()
	for i, q := range r.trace.queries {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if e == nil {
			_, e = tx.Exec(ctx, `SET LOCAL statement_timeout='3s';SET LOCAL lock_timeout='1s';SET LOCAL jit=off`)
		}
		if e == nil {
			rows, err := tx.Query(ctx, "EXPLAIN (ANALYZE,BUFFERS,FORMAT TEXT) "+q.SQL, q.Args...)
			e = err
			if e == nil {
				for rows.Next() {
					var line string
					if e = rows.Scan(&line); e != nil {
						break
					}
					t.Logf("explain%d %s", i, line)
				}
				if e == nil {
					e = rows.Err()
				}
				rows.Close()
			}
		}
		if tx != nil {
			tx.Rollback(ctx)
		}
		cancel()
		if e != nil {
			t.Errorf("actual report EXPLAIN%d failed under unchanged5s/3s/1s budget: %v", i, e)
		}
	}
}
