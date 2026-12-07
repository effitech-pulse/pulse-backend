package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/telemetry"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type capacityWire struct {
	pages     []*capacityPage
	transport *http.Transport
}

func (w *capacityWire) last() *capacityPage {
	if len(w.pages) == 0 {
		return nil
	}
	return w.pages[len(w.pages)-1]
}
func (w *capacityWire) RoundTrip(req *http.Request) (*http.Response, error) {
	p := w.last()
	if p == nil || req.URL.Scheme != "http" || req.URL.Host != "stand-data:8092" || req.URL.Path != "/v1/stream" {
		return nil, fmt.Errorf("unexpected capacity source request")
	}
	p.Since = req.URL.Query().Get("since")
	if _, e := time.Parse(time.RFC3339Nano, p.Since); e != nil {
		return nil, fmt.Errorf("exact source cursor required")
	}
	response, e := w.transport.RoundTrip(req)
	if e != nil {
		return nil, e
	}
	p.HTTPStatus = response.StatusCode
	response.Body = &capacityBody{ReadCloser: response.Body, page: p, digest: sha256.New()}
	return response, nil
}

type capacityBody struct {
	io.ReadCloser
	page   *capacityPage
	digest hash.Hash
}

func (b *capacityBody) Read(p []byte) (int, error) {
	n, e := b.ReadCloser.Read(p)
	b.page.BodyBytes += int64(n)
	_, _ = b.digest.Write(p[:n])
	return n, e
}
func (b *capacityBody) Close() error {
	b.page.BodySHA256 = hex.EncodeToString(b.digest.Sum(nil))
	return b.ReadCloser.Close()
}

type capacityConnector struct {
	wire     *capacityWire
	delegate telemetry.Connector
}

func (c capacityConnector) Fetch(ctx context.Context, s domain.TelemetrySource, secret string) (rows []map[string]any, e error) {
	p := &capacityPage{SourceProfileVersion: s.ProfileVersion, CursorBefore: s.LastMeasured}
	c.wire.pages = append(c.wire.pages, p)
	start := time.Now()
	defer func() {
		p.FetchMS = float64(time.Since(start)) / float64(time.Millisecond)
		p.InputRows = len(rows)
		if e != nil {
			p.ErrorCode = "fetch_failed"
		}
	}()
	rows, e = c.delegate.Fetch(ctx, s, secret)
	if e == nil && len(rows) > 3000 {
		return nil, fmt.Errorf("capacity Data page exceeds approved3000")
	}
	return rows, e
}

type capacityStore struct {
	*postgres.Repository
	wire *capacityWire
}

func (s capacityStore) CommitTelemetry(ctx context.Context, in domain.TelemetryWrite) (out domain.CollectionLog, e error) {
	p := s.wire.last()
	if p == nil {
		return out, fmt.Errorf("unmeasured collection commit refused")
	}
	start := time.Now()
	defer func() {
		p.CommitMS = float64(time.Since(start)) / float64(time.Millisecond)
		if e != nil {
			p.ErrorCode = "commit_failed"
		}
	}()
	out, e = s.Repository.CommitTelemetry(ctx, in)
	if e == nil {
		p.Accepted = out.Accepted
		p.Duplicates = out.Duplicates
		p.Rejected = out.Rejected
		p.IndependentlyHashChecked = len(in.Points)
	}
	return out, e
}

type capacityCollector struct {
	delegate *service.Integrations
	wire     *capacityWire
	repo     *postgres.Repository
}

func (c capacityCollector) Collect(ctx context.Context, id string, due bool) (out domain.CollectionLog, e error) {
	start := time.Now()
	pagesBefore := len(c.wire.pages)
	out, e = c.delegate.Collect(ctx, id, due)
	if len(c.wire.pages) == pagesBefore {
		c.wire.pages = append(c.wire.pages, &capacityPage{ErrorCode: "collection_before_fetch"})
	}
	p := c.wire.last()
	p.CycleMS = float64(time.Since(start)) / float64(time.Millisecond)
	if e != nil {
		p.ErrorCode = "collection_failed"
		return out, e
	}
	source, err := c.repo.Source(ctx, id)
	if err != nil {
		p.ErrorCode = "readback_failed"
		return out, err
	}
	p.CursorAfter = source.LastMeasured
	return out, nil
}

type capacityReceipt struct {
	NewRowsAvailable          bool                             `json:"new_rows_available"`
	ThroughputAvailable       bool                             `json:"throughput_available"`
	ProgressAvailable         bool                             `json:"progress_available"`
	ForecastAvailable         bool                             `json:"forecast_available"`
	SchemaVersion             int                              `json:"schema_version"`
	Status                    string                           `json:"status"`
	ErrorCode                 string                           `json:"error_code,omitempty"`
	BackendSHA                string                           `json:"backend_sha"`
	BindingSHA256             string                           `json:"binding_sha256"`
	Mode                      string                           `json:"mode"`
	SourceID                  string                           `json:"source_id"`
	TargetID                  string                           `json:"target_id"`
	RecipeSHA256              string                           `json:"recipe_sha256"`
	StartedAt                 time.Time                        `json:"started_at"`
	EndedAt                   time.Time                        `json:"ended_at"`
	CollectionSeconds         float64                          `json:"collection_seconds"`
	NewAcceptedRows           int64                            `json:"new_accepted_rows"`
	OverlapDuplicates         int64                            `json:"overlap_duplicates"`
	CollectionUniquePerSecond float64                          `json:"collection_unique_per_second"`
	FetchP95MS                float64                          `json:"fetch_p95_ms"`
	CommitP95MS               float64                          `json:"commit_p95_ms"`
	Pages                     []capacityPage                   `json:"pages"`
	Baseline                  capacityBaseline                 `json:"baseline"`
	Before                    capacitySnapshot                 `json:"before"`
	After                     capacitySnapshot                 `json:"after"`
	Report                    domain.StandSeedCollectionReport `json:"collection_report"`
	Forecast                  capacityDiskForecast             `json:"forecast"`
	Violations                []string                         `json:"violations"`
	ProgressAccounted         bool                             `json:"persisted_progress_accounted"`
	ExternalEvidencePending   []string                         `json:"external_evidence_pending"`
}

// Schema2 omits unavailable proof-derived metrics after a failed readback.
func (r capacityReceipt) MarshalJSON() ([]byte, error) {
	type plain capacityReceipt
	raw, e := json.Marshal(plain(r))
	if e != nil {
		return nil, e
	}
	var fields map[string]json.RawMessage
	if e = json.Unmarshal(raw, &fields); e != nil {
		return nil, e
	}
	for _, stage := range []struct {
		available bool
		field     string
	}{
		{r.NewRowsAvailable, "new_accepted_rows"},
		{r.ThroughputAvailable, "collection_unique_per_second"},
		{r.ProgressAvailable, "persisted_progress_accounted"},
		{r.ForecastAvailable, "forecast"},
	} {
		if !stage.available {
			delete(fields, stage.field)
		}
	}
	return json.Marshal(fields)
}

// Readback can fail after counts succeed. Only a complete successful snapshot
// makes these derived values available, independently of raw snapshot flags.
func (r *capacityReceipt) recordReadback(after capacitySnapshot, readErr error) error {
	r.After = after
	r.NewRowsAvailable = false
	r.ThroughputAvailable = false
	r.ProgressAvailable = false
	r.ForecastAvailable = false
	if readErr != nil {
		return readErr
	}
	if !r.Before.CountsAvailable || !after.CountsAvailable || !after.SizesAvailable {
		return fmt.Errorf("complete readback required for derived metrics")
	}
	r.NewAcceptedRows = after.OperationalRows - r.Before.OperationalRows
	r.NewRowsAvailable = true
	r.ProgressAccounted = capacityProgressAccounted(r.Before, after, r.Pages)
	r.ProgressAvailable = true
	if r.CollectionSeconds > 0 {
		r.CollectionUniquePerSecond = float64(r.NewAcceptedRows) / r.CollectionSeconds
		r.ThroughputAvailable = true
	}
	return nil
}

// Explicit native operator: the only HTTP responder is the root-owned Python Data server.
// No fixture generation/reset, direct telemetry INSERT, cursor adjustment or source mutation occurs here.
func TestStandSeedNativeCapacityCollect(t *testing.T) {
	if os.Getenv("STAND_SEED_CAPACITY_RUN") != "1" {
		t.Skip("explicit native capacity collection disabled")
	}
	dsn := os.Getenv("TEST_DATABASE_URL")
	address, e := capacityLoopback(os.Getenv("STAND_SEED_CAPACITY_HTTP"))
	mode := os.Getenv("STAND_SEED_CAPACITY_MODE")
	if e != nil || !capacityDSNAllowed(dsn) || mode != "collect" && mode != "replay" || !capacityGitSHA.MatchString(os.Getenv("STAND_SEED_CAPACITY_BACKEND_SHA")) {
		t.Fatal("exact capacity DB/native origin/mode/fixed source required")
	}
	dir := os.Getenv("STAND_SEED_CAPACITY_HANDOFF_DIR")
	var h capacityHandoff
	bindingSHA, e := capacityReadPrivate(filepath.Join(dir, "binding.json"), &h)
	if e != nil || !capacitySHA.MatchString(os.Getenv("STAND_SEED_CAPACITY_BINDING_SHA256")) || bindingSHA != os.Getenv("STAND_SEED_CAPACITY_BINDING_SHA256") {
		t.Fatal("private capacity binding digest mismatch")
	}
	var baseline capacityBaseline
	baselineSHA, e := capacityReadPrivate(filepath.Join(dir, "baseline.json"), &baseline)
	if e != nil || !capacitySHA.MatchString(os.Getenv("STAND_SEED_CAPACITY_BASELINE_SHA256")) || baselineSHA != os.Getenv("STAND_SEED_CAPACITY_BASELINE_SHA256") || h.StorageLayout != capacityStorageLayout || baseline.StorageLayout != capacityStorageLayout || baseline.BindingSHA256 != bindingSHA || baseline.TargetID != h.Binding.TargetID || baseline.BackendSHA != os.Getenv("STAND_SEED_CAPACITY_BACKEND_SHA") {
		t.Fatal("private fresh capacity baseline mismatch")
	}
	output := os.Getenv("STAND_SEED_CAPACITY_RECEIPT_FILE")
	parent, e := os.Lstat(filepath.Dir(output))
	_, existsErr := os.Lstat(output)
	if e != nil || !parent.IsDir() || parent.Mode().Perm() != 0700 || !errors.Is(existsErr, os.ErrNotExist) {
		t.Fatal("new private receipt in0700 folder required")
	}
	free, freeErr := strconv.ParseInt(os.Getenv("STAND_SEED_CAPACITY_FREE_BYTES"), 10, 64)
	backup, backupErr := strconv.ParseInt(os.Getenv("STAND_SEED_CAPACITY_BACKUP_BYTES"), 10, 64)
	if freeErr != nil || backupErr != nil || free <= 0 || backup <= 0 {
		t.Fatal("fresh measured free/backup byte evidence required")
	}
	receipt, runErr := runNativeCapacity(dsn, address, mode, h, baseline, free, backup)
	if e = capacityWritePrivate(output, receipt); e != nil {
		t.Fatal("cannot persist private native receipt")
	}
	newRows := "unavailable"
	if receipt.NewRowsAvailable {
		newRows = strconv.FormatInt(receipt.NewAcceptedRows, 10)
	}
	t.Logf("native mode=%s status=%s new=%s duplicates=%d collection_seconds=%.3f receipt=%s", mode, receipt.Status, newRows, receipt.OverlapDuplicates, receipt.CollectionSeconds, output)
	if runErr != nil {
		t.Fatal("native operator failed; safe metrics receipt records phase and partial progress")
	}
}
func runNativeCapacity(dsn, address, mode string, h capacityHandoff, baseline capacityBaseline, free, backup int64) (out capacityReceipt, err error) {
	b := h.Binding
	out = capacityReceipt{SchemaVersion: 2, Status: "failed", BackendSHA: baseline.BackendSHA, BindingSHA256: baseline.BindingSHA256, Mode: mode, SourceID: b.SourceID, TargetID: b.TargetID, RecipeSHA256: b.RecipeSHA256, Baseline: baseline, ExternalEvidencePending: []string{"reader_and_producer_0.5cpu_256mib_runtime_constraints", "reader_and_producer_peak_rss_exit_oom_evidence", "producer_physical_kernel_elapsed_and_overall_net_rate", "fresh_free_and_backup_measurement_provenance", "Task6_immutable_capture_hold_release"}}
	phase := "open_exact_capacity_db"
	defer func() {
		if err != nil {
			out.ErrorCode = phase
		}
	}()
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		return out, e
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	cfg.ConnConfig.RuntimeParams["application_name"] = "standseed-native-capacity"
	cfg.MaxConns = 4
	ctx := domain.WithRBACMode(domain.WithSchedulerPrincipal(context.Background(), domain.ExecutionSystemCollect, domain.AccessScope{Funds: []string{"operational", "presentation"}}), domain.RBACEnforce)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	p, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return out, e
	}
	defer p.Close()
	var db string
	if e = p.QueryRow(ctx, `SELECT current_database()`).Scan(&db); e != nil || db != "pulse_standseed_capacity_test" {
		return out, fmt.Errorf("exact own capacity database required")
	}
	phase = "complete_ddl_validation"
	// Refuse older/partial databases; collection never runs migrations or repairs DDL.
	var version int
	if e = p.QueryRow(ctx, `SELECT max(version) FROM backend_schema_migration`).Scan(&version); e != nil || version != 30 {
		return out, fmt.Errorf("prepared complete30 required")
	}
	// Do not call Apply: this operator never repairs or creates an already populated fixture.
	var complete bool
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*)=4 FROM pg_index WHERE indexrelid IN(to_regclass('stand_seed_ingress.measurement_ack_pkey'),to_regclass('telemetry_stand_seed_owned'),to_regclass('stand_seed_ingress.stand_seed_measurement_time'),to_regclass('stand_seed_ingress.stand_seed_active_hold')) AND indisvalid AND indisready) AND (SELECT count(*)=4 FROM pg_trigger WHERE NOT tgisinternal AND tgenabled='O' AND (tgrelid,tgname) IN ((to_regclass('stand_seed_ingress.live_state'),'stand_seed_state_guard'),(to_regclass('stand_seed_ingress.live_measurement'),'stand_seed_measurement_guard'),(to_regclass('stand_seed_ingress.input_hold'),'stand_seed_hold_guard'),(to_regclass('stand_seed_ingress.measurement_ack'),'stand_seed_ack_guard'))) AND NOT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='stand_seed_ingress' AND table_name='live_measurement' AND column_name='acknowledged_at')`).Scan(&complete); e != nil || !complete {
		return out, fmt.Errorf("complete ownership/retention indexes and guard required")
	}
	r := postgres.New(p)
	phase = "current_binding_authority"
	if _, e = r.StandSeedCollectionProgress(ctx, b.TargetID); e != nil {
		return out, e
	}
	before, e := capacitySnapshotRead(ctx, p, b)
	if e != nil {
		return out, e
	}
	out.Before = before
	if before.SourceProfile != b.SourceProfileVersion || before.SourceConfigSHA256 != b.SourceConfigSHA256 || before.ProvenRows != before.OperationalRows || before.AcknowledgedRows != before.ProvenRows || before.LedgerRows != before.AcknowledgedRows || baseline.Snapshot.UpstreamRows != 0 || baseline.Snapshot.OperationalRows != 0 || baseline.Snapshot.AcknowledgedRows != 0 {
		return out, fmt.Errorf("exact fresh binding baseline required")
	}
	var disabled bool
	if e = p.QueryRow(ctx, `SELECT retention_receipt IS NULL AND NOT EXISTS(SELECT 1 FROM stand_seed_ingress.input_hold WHERE target_id=$1 AND released_at IS NOT NULL) FROM stand_seed_upstream_binding WHERE target_id=$1`, b.TargetID).Scan(&disabled); e != nil || !disabled {
		return out, fmt.Errorf("retention/capture defaults changed")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, remote string) (net.Conn, error) {
		if remote != "stand-data:8092" {
			return nil, fmt.Errorf("unexpected source dial")
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	wire := &capacityWire{transport: transport}
	original := http.DefaultTransport
	http.DefaultTransport = wire
	defer func() { http.DefaultTransport = original; transport.CloseIdleConnections() }()
	scope, e := service.NewFundScope(ctx, r, b.ActiveCohortVersion)
	if e != nil {
		return out, e
	}
	integrations := service.NewIntegrations(capacityStore{Repository: r, wire: wire}, capacityConnector{wire: wire, delegate: telemetry.Connector{AllowedHosts: []string{"stand-data"}}}, telemetry.Secrets{}).WithScope(scope)
	collector := capacityCollector{delegate: integrations, wire: wire, repo: r}
	phase = "ordinary_http_collection"
	out.StartedAt = time.Now().UTC()
	start := time.Now()
	if mode == "collect" {
		out.Report, e = service.NewStandSeedCollection(r, collector).CollectStandSeed(ctx, b.TargetID, 100, 30*time.Minute)
	} else {
		_, e = collector.Collect(ctx, b.SourceID, false)
	}
	out.CollectionSeconds = time.Since(start).Seconds()
	out.EndedAt = time.Now().UTC()
	for _, page := range wire.pages {
		out.Pages = append(out.Pages, *page)
		out.OverlapDuplicates += int64(page.Duplicates)
	}
	fetch, commit := []float64{}, []float64{}
	for _, page := range out.Pages {
		fetch = append(fetch, page.FetchMS)
		commit = append(commit, page.CommitMS)
	}
	out.FetchP95MS = capacityP95(fetch)
	out.CommitP95MS = capacityP95(commit)
	proofCtx, cancelProof := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelProof()
	after, readErr := capacitySnapshotRead(proofCtx, p, b)
	if readErr = out.recordReadback(after, readErr); readErr != nil {
		phase = "final_readback"
		return out, readErr
	}

	if e != nil {
		if !out.ProgressAccounted {
			out.Violations = append(out.Violations, "failure_unaccounted_progress")
		}
		return out, e
	}
	phase = "persisted_count_hash_cursor_proof"
	if after.SourceProfile != b.SourceProfileVersion || after.SourceConfigSHA256 != b.SourceConfigSHA256 || after.ProvenRows != after.OperationalRows || after.AcknowledgedRows != after.ProvenRows || after.LedgerRows != after.AcknowledgedRows || before.Cursor == nil || after.Cursor == nil || after.Cursor.Before(*before.Cursor) || after.UpstreamRows > 6000000 || after.OperationalRows > 6000000 || after.Upstream.Total > 6*(1<<30) || after.Operational.Total > 6*(1<<30) {
		return out, fmt.Errorf("persisted ownership/ack/source/cursor proof failed")
	}
	var accepted int64
	for _, page := range out.Pages {
		accepted += int64(page.Accepted)
		if page.HTTPStatus != 200 || page.InputRows > 3000 || page.Rejected != 0 || page.IndependentlyHashChecked != page.Accepted+page.Duplicates || !capacitySHA.MatchString(page.BodySHA256) {
			return out, fmt.Errorf("whole page hash/count proof failed")
		}
	}
	if accepted != out.NewAcceptedRows || !out.ProgressAccounted {
		return out, fmt.Errorf("new persisted rows differ from ordinary committed logs")
	}
	if mode == "replay" {
		phase = "replay_proof"
		if out.NewAcceptedRows != 0 || out.OverlapDuplicates < 1 || !after.Cursor.Equal(*before.Cursor) || after.AcknowledgedRows != before.AcknowledgedRows || after.AcknowledgementSHA256 != before.AcknowledgementSHA256 {
			return out, fmt.Errorf("replay changed source or owned keys")
		}
		out.Status = "replay_verified_external_evidence_pending"
		return out, nil
	}
	out.Violations = capacityPerformance(out.Pages, out.NewAcceptedRows, out.CollectionSeconds)
	if out.Report.Status != "waiting_upstream" && out.Report.Status != "caught_up" {
		out.Violations = append(out.Violations, "collection_incomplete")
	}
	phase = "disk_forecast"
	out.Forecast, e = capacityForecast(after.OperationalRows, after.UpstreamRows, after.Operational.Total-baseline.Snapshot.Operational.Total, after.Upstream.Total-baseline.Snapshot.Upstream.Total, after.OtherTablesTotal+baseline.Snapshot.Operational.Total+baseline.Snapshot.Upstream.Total, backup, free)
	if e != nil {
		return out, e
	}
	out.Forecast.OperationalProjectedBytes += baseline.Snapshot.Operational.Total
	out.Forecast.UpstreamProjectedBytes += baseline.Snapshot.Upstream.Total
	out.Forecast.CopiesWithinCap = out.Forecast.OperationalProjectedBytes <= 6*(1<<30) && out.Forecast.UpstreamProjectedBytes <= 6*(1<<30)
	out.Forecast.Fits = out.Forecast.Fits && out.Forecast.CopiesWithinCap
	out.ForecastAvailable = true
	if !out.Forecast.CopiesWithinCap {
		out.Violations = append(out.Violations, "projected_copy_cap")
	}
	if !out.Forecast.Fits {
		out.Violations = append(out.Violations, "disk_forecast")
	}
	phase = "local_measurement_gate"
	if len(out.Violations) > 0 {
		return out, fmt.Errorf("capacity local measurement gate failed")
	}
	out.Status = "local_measurements_passed_external_evidence_pending"
	return out, nil
}
