package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/telemetry"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestStandSeedCollectionAtomicAttributionAndAck(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	values := map[string]*float64{}
	zero := 0.
	for _, k := range domain.StandSeedChannels() {
		values[k] = &zero
	}
	values["R_izol"] = nil
	raw, _ := json.Marshal(values)
	well := b.Members[0].WellID
	hash, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, well, b.Epoch, values, "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256)VALUES($1,$2,$3,$4,$5,$6)`, b.TargetID, b.RecipeSHA256, well, b.Epoch, raw, hash); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2 WHERE target_id=$1`, b.TargetID, b.Epoch); e != nil {
		t.Fatal(e)
	}
	point := domain.Measurement{WellID: service.PulseTelemetryID(well), Timestamp: b.Epoch, Values: values}
	var original time.Time
	for attempt := 0; attempt < 2; attempt++ {
		if attempt == 1 {
			if _, e = p.Exec(ctx, `UPDATE telemetry_source SET error='transient HTTP failure' WHERE id=$1`, b.SourceID); e != nil {
				t.Fatal(e)
			}
			var available int
			if e = p.QueryRow(ctx, `SELECT count(*) FROM stand_seed_dataset.live_binding`).Scan(&available); e != nil || available != 1 {
				t.Fatal("runtime diagnostic disabled exact source identity/retry", available, e)
			}
		}
		lease, e := r.ClaimSource(ctx, b.SourceID, false)
		if e != nil || lease == nil {
			t.Fatal("manual backfill claim", e)
		}
		log, e := r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: []domain.Measurement{point}})
		if e != nil {
			t.Fatal(e)
		}
		if attempt == 0 && log.Accepted != 1 || attempt == 1 && (log.Accepted != 0 || log.Duplicates != 1) {
			t.Fatal("exact replay counts", log)
		}
		var attributed bool
		var acknowledged *time.Time
		if e = p.QueryRow(ctx, `SELECT m.stand_seed_target_id=$1 AND m.stand_seed_recipe_sha256=$2 AND m.stand_seed_content_sha256=$3 AND encode(a.acknowledged_content_sha256,'hex')=$3,a.acknowledged_at FROM telemetry_measurement m JOIN stand_seed_ingress.live_measurement u ON u.well_id=$4 AND u.measured_at=m.measured_at JOIN stand_seed_ingress.measurement_ack a ON a.target_id=u.target_id AND a.well_id=u.well_id AND a.measured_at=u.measured_at WHERE m.well_id=$5`, b.TargetID, b.RecipeSHA256, hash, well, point.WellID).Scan(&attributed, &acknowledged); e != nil || !attributed || acknowledged == nil {
			t.Fatal("attribution and ack missing", e)
		}
		if attempt == 0 {
			original = *acknowledged
		} else if !original.Equal(*acknowledged) {
			t.Fatal("replay rewrote acknowledgement time")
		}
	}
	recovered, e := r.Source(ctx, b.SourceID)
	if e != nil || recovered.Error != "" || recovered.Status != "running" {
		t.Fatal("transient runtime error did not recover", e)
	}
	// A forged HTTP response must not alter the accepted original or release/advance its lease.
	changed := map[string]*float64{}
	for k, v := range values {
		changed[k] = v
	}
	one := 1.
	changed["Ia"] = &one
	point.Values = changed
	lease, e := r.ClaimSource(ctx, b.SourceID, false)
	if e != nil || lease == nil {
		t.Fatal(e)
	}
	if _, e = r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: []domain.Measurement{point}}); e == nil {
		t.Fatal("mapped payload mismatch accepted")
	}
	var untouched bool
	if e = p.QueryRow(ctx, `SELECT last_measured=$2 AND lease_until>clock_timestamp() AND (SELECT count(*)=2 FROM telemetry_collection_log WHERE source_id=$1) FROM telemetry_source WHERE id=$1`, b.SourceID, b.Epoch).Scan(&untouched); e != nil || !untouched {
		t.Fatal("failed commit changed cursor/lease/receipt", e)
	}
	// Generic/manual writers cannot silently treat an owned protected row as an ordinary duplicate.
	if _, e = r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: "manual", Points: []domain.Measurement{point}}); e == nil {
		t.Fatal("manual collision with seed attribution accepted")
	}
}

func TestStandSeedCollectionAckReplayPreservesTupleVersions(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	if err := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); err != nil {
		t.Fatal(err)
	}
	values := map[string]*float64{}
	zero := 0.
	for _, key := range domain.StandSeedChannels() {
		values[key] = &zero
	}
	well := b.Members[0].WellID
	points := []domain.Measurement{}
	for _, at := range []time.Time{b.Epoch, b.Epoch.Add(time.Hour)} {
		hash, err := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, well, at, values, "")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256)VALUES($1,$2,$3,$4,$5,$6)`, b.TargetID, b.RecipeSHA256, well, at, raw, hash); err != nil {
			t.Fatal(err)
		}
		points = append(points, domain.Measurement{WellID: service.PulseTelemetryID(well), Timestamp: at, Values: values})
	}
	for _, point := range points {
		if _, err := p.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2 WHERE target_id=$1`, b.TargetID, point.Timestamp); err != nil {
			t.Fatal(err)
		}
	}
	type tuple struct {
		xmin, ctid, ackxmin, ackctid string
		acked                        bool
	}
	readTuple := func(at time.Time) tuple {
		t.Helper()
		var got tuple
		if err := p.QueryRow(ctx, `SELECT u.xmin::text,u.ctid::text,coalesce(a.xmin::text,''),coalesce(a.ctid::text,''),coalesce(encode(a.acknowledged_content_sha256,'hex')=u.content_sha256,false) FROM stand_seed_ingress.live_measurement u LEFT JOIN stand_seed_ingress.measurement_ack a USING(target_id,well_id,measured_at) WHERE u.target_id=$1 AND u.recipe_hash=$2 AND u.well_id=$3 AND u.measured_at=$4`, b.TargetID, b.RecipeSHA256, well, at).Scan(&got.xmin, &got.ctid, &got.ackxmin, &got.ackctid, &got.acked); err != nil {
			t.Fatal(err)
		}
		return got
	}
	commit := func(batch []domain.Measurement) domain.CollectionLog {
		t.Helper()
		lease, err := r.ClaimSource(ctx, b.SourceID, false)
		if err != nil || lease == nil {
			t.Fatal("claim for ordinary collection", err)
		}
		log, err := r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: batch})
		if err != nil {
			t.Fatal(err)
		}
		return log
	}
	pending := readTuple(points[0].Timestamp)
	if pending.acked {
		t.Fatal("fresh upstream row already acknowledged")
	}
	if log := commit(points[:1]); log.Accepted != 1 || log.Duplicates != 0 {
		t.Fatal("first acknowledgement counts", log)
	}
	original := readTuple(points[0].Timestamp)
	if !original.acked || original.xmin != pending.xmin || original.ctid != pending.ctid || original.ackxmin == "" || original.ackctid == "" {
		t.Fatal("first acknowledgement did not create its exact receipt")
	}
	// A suppressed pending ACK must fail the final all-key proof and roll back the new insert.
	if _, err := p.Exec(ctx, `CREATE FUNCTION dev_stand.suppress_test_ack() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NULL; END$$;CREATE TRIGGER suppress_test_ack BEFORE INSERT ON stand_seed_ingress.measurement_ack FOR EACH ROW EXECUTE FUNCTION dev_stand.suppress_test_ack()`); err != nil {
		t.Fatal(err)
	}
	lease, err := r.ClaimSource(ctx, b.SourceID, false)
	if err != nil || lease == nil {
		t.Fatal(err)
	}
	if _, err = r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: points}); err == nil {
		t.Fatal("missing pending acknowledgement receipt accepted")
	}
	var rolledBack bool
	if err = p.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM telemetry_measurement WHERE measured_at=$2) AND (SELECT count(*)=1 FROM telemetry_collection_log WHERE source_id=$1) AND (SELECT last_measured=$3 AND lease_until>clock_timestamp() FROM telemetry_source WHERE id=$1)`, b.SourceID, points[1].Timestamp, points[0].Timestamp).Scan(&rolledBack); err != nil || !rolledBack || readTuple(points[1].Timestamp).acked || readTuple(points[0].Timestamp) != original {
		t.Fatal("missing receipt escaped atomic rollback", err)
	}
	if _, err = p.Exec(ctx, `DROP TRIGGER suppress_test_ack ON stand_seed_ingress.measurement_ack;DROP FUNCTION dev_stand.suppress_test_ack()`); err != nil {
		t.Fatal(err)
	}
	// The failed transaction keeps its lease; retry the ordinary write with the same authority.
	log, err := r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: points})
	if err != nil || log.Accepted != 1 || log.Duplicates != 1 {
		t.Fatal("mixed old/new acknowledgement counts", log, err)
	}
	if readTuple(points[0].Timestamp) != original {
		t.Fatal("overlap duplicate physically updated an already acknowledged row")
	}
	second := readTuple(points[1].Timestamp)
	if !second.acked {
		t.Fatal("new row was not acknowledged")
	}
	if log := commit(points); log.Accepted != 0 || log.Duplicates != 2 {
		t.Fatal("ordinary replay counts", log)
	}
	if readTuple(points[0].Timestamp) != original || readTuple(points[1].Timestamp) != second {
		t.Fatal("ordinary replay physically updated acknowledged rows")
	}
}

func TestStandSeedCollectionRollbackAfterFirst512AndCurrentAuthority(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	values := map[string]*float64{}
	zero := 0.
	for _, k := range domain.StandSeedChannels() {
		values[k] = &zero
	}
	type upstream struct {
		Well   int64               `json:"well"`
		Values map[string]*float64 `json:"values"`
		Hash   string              `json:"hash"`
	}
	batch := []upstream{}
	points := []domain.Measurement{}
	for _, m := range b.Members[:600] {
		h, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, m.WellID, b.Epoch, values, "")
		if e != nil {
			t.Fatal(e)
		}
		batch = append(batch, upstream{m.WellID, values, h})
		points = append(points, domain.Measurement{WellID: service.PulseTelemetryID(m.WellID), Timestamp: b.Epoch, Values: values})
	}
	raw, _ := json.Marshal(batch)
	if _, e := p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256)SELECT $1,$2,p.well,$3,p.values,p.hash FROM jsonb_to_recordset($4::jsonb)p(well bigint,values jsonb,hash text)`, b.TargetID, b.RecipeSHA256, b.Epoch, raw); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2 WHERE target_id=$1`, b.TargetID, b.Epoch); e != nil {
		t.Fatal(e)
	}
	assertEmpty := func() {
		t.Helper()
		var okay bool
		if e := p.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM telemetry_measurement) AND NOT EXISTS(SELECT 1 FROM telemetry_collection_log) AND NOT EXISTS(SELECT 1 FROM stand_seed_ingress.measurement_ack) AND (SELECT last_measured=$2 FROM telemetry_source WHERE id=$1)`, b.SourceID, b.Epoch.Add(-time.Microsecond)).Scan(&okay); e != nil || !okay {
			t.Fatal("partial rows/acks/cursor escaped rollback", e)
		}
	}
	lease, e := r.ClaimSource(ctx, b.SourceID, false)
	if e != nil || lease == nil {
		t.Fatal(e)
	}
	changed := map[string]*float64{}
	for k, v := range values {
		changed[k] = v
	}
	one := 1.
	changed["Ia"] = &one
	points[599].Values = changed
	if _, e = r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: points}); e == nil {
		t.Fatal("late512 payload conflict accepted")
	}
	assertEmpty()
	points[599].Values = values
	// Missing a middle eligible well cannot advance the single source cursor past it.
	partial := append([]domain.Measurement(nil), points[:250]...)
	partial = append(partial, points[251:]...)
	if _, e = r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: partial}); e == nil {
		t.Fatal("partial timestamp group advanced source cursor")
	}
	assertEmpty()
	// An unused member's forged upstream PK must invalidate the source as a whole.
	if _, e = p.Exec(ctx, `UPDATE stand_seed_ingress.member SET well_id=80001 WHERE ordinal=999`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: points}); e == nil {
		t.Fatal("tampered registered member map accepted")
	}
	if _, e = p.Exec(ctx, `UPDATE stand_seed_ingress.member SET well_id=$1 WHERE ordinal=999`, b.Members[999].WellID); e != nil {
		t.Fatal(e)
	}
	assertEmpty()
	for _, tc := range []struct{ name, setup, reset string }{
		{"lost lease", `UPDATE telemetry_source SET writer_generation=writer_generation+1`, `UPDATE telemetry_source SET writer_generation=writer_generation-1`},
		{"profile drift", `UPDATE telemetry_source SET config=jsonb_set(config,'{profile_version}','9')`, `UPDATE telemetry_source SET config=jsonb_set(config,'{profile_version}','8')`},
		{"unpublished", `SELECT 1`, `SELECT 1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "unpublished" {
				future := points[0]
				future.Timestamp = future.Timestamp.Add(time.Hour)
				if _, e := r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: []domain.Measurement{future}}); e == nil {
					t.Fatal("unpublished point accepted")
				}
				assertEmpty()
				return
			}
			if _, e := p.Exec(ctx, tc.setup); e != nil {
				t.Fatal(e)
			}
			if _, e := r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: points[:1]}); e == nil {
				t.Fatal("stale authority accepted")
			}
			assertEmpty()
			if _, e := p.Exec(ctx, tc.reset); e != nil {
				t.Fatal(e)
			}
		})
	}
	// A later group alone must not skip the earlier eligible group.
	later := points[0]
	later.Timestamp = b.Epoch.Add(time.Hour)
	laterHash, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, b.Members[0].WellID, later.Timestamp, values, "")
	if e != nil {
		t.Fatal(e)
	}
	rowValues, _ := json.Marshal(values)
	if _, e = p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256)VALUES($1,$2,$3,$4,$5,$6)`, b.TargetID, b.RecipeSHA256, b.Members[0].WellID, later.Timestamp, rowValues, laterHash); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2 WHERE target_id=$1`, b.TargetID, later.Timestamp); e != nil {
		t.Fatal(e)
	}
	if _, e = r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: []domain.Measurement{later}}); e == nil {
		t.Fatal("missing earlier eligible group skipped")
	}
	assertEmpty()
	for _, cursor := range []*time.Time{nil, ptr(b.Epoch.Add(2 * time.Hour))} {
		if _, e = p.Exec(ctx, `UPDATE telemetry_source SET last_measured=$2 WHERE id=$1`, b.SourceID, cursor); e != nil {
			t.Fatal(e)
		}
		if _, e = r.CommitTelemetry(ctx, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: points}); e == nil {
			t.Fatal("tampered exact source cursor accepted")
		}
		if _, e = p.Exec(ctx, `UPDATE telemetry_source SET last_measured=$2 WHERE id=$1`, b.SourceID, b.Epoch.Add(-time.Microsecond)); e != nil {
			t.Fatal(e)
		}
		assertEmpty()
	}
	// Use a real persisted actor, then invalidate it after INSERT but before final authority check.
	if _, e = p.Exec(ctx, `UPDATE telemetry_source SET lease_until='-infinity'`); e != nil {
		t.Fatal(e)
	}
	user := rbacReadUser(t, p, "seed-collector", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "integrations.collect", "integrations.read", "telemetry.import", "telemetry.read", "wells.read")
	if _, e = p.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, user); e != nil {
		t.Fatal(e)
	}
	auth, e := r.Authorization(ctx, user)
	if e != nil {
		t.Fatal(e)
	}
	account, e := r.Account(ctx, user)
	if e != nil {
		t.Fatal(e)
	}
	principal := domain.AccountPrincipal(account)
	principal.Authorization = &auth
	actor := domain.WithRBACMode(domain.WithPrincipal(context.Background(), principal), domain.RBACEnforce)
	lease, e = r.ClaimSource(actor, b.SourceID, false)
	if e != nil || lease == nil {
		t.Fatal("local actor lease", e)
	}
	if _, e = p.Exec(ctx, `CREATE FUNCTION revoke_seed_collector()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN UPDATE auth_user SET active=false WHERE login='seed-collector';RETURN NEW;END$$;CREATE TRIGGER revoke_seed_collector BEFORE INSERT ON telemetry_measurement FOR EACH ROW EXECUTE FUNCTION revoke_seed_collector()`); e != nil {
		t.Fatal(e)
	}
	_, e = r.CommitTelemetry(actor, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: points})
	rbacReadErrorKind(t, e, domain.Forbidden)
	assertEmpty()
	var active bool
	if e = p.QueryRow(ctx, `SELECT active FROM auth_user WHERE id=$1`, user).Scan(&active); e != nil || !active {
		t.Fatal("failed transaction changed actor", e)
	}
	// Missing upstream members are real gaps, and inactive rows are not required.
	if _, e = p.Exec(ctx, `DROP TRIGGER revoke_seed_collector ON telemetry_measurement`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE well SET active=false WHERE id=$1`, b.Members[599].WellID); e != nil {
		t.Fatal(e)
	}
	accepted, e := r.CommitTelemetry(actor, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: points[:599]})
	if e != nil || accepted.Accepted != 599 {
		t.Fatal("inactive/gap exclusion rejected", accepted, e)
	}
	var inactiveUnacked bool
	if e = p.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM stand_seed_ingress.measurement_ack WHERE well_id=$1 AND measured_at=$2)`, b.Members[599].WellID, b.Epoch).Scan(&inactiveUnacked); e != nil || !inactiveUnacked {
		t.Fatal("inactive point fake-acked", e)
	}
}

func TestStandSeedCollectionHTTPConnectorAndExplicitHandoff(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	t.Cleanup(func() {
		var profile int
		var opTotal, opIndexes, upTotal, upIndexes int64
		e := p.QueryRow(ctx, `SELECT (SELECT (config->>'profile_version')::integer FROM telemetry_source WHERE id=$1),pg_total_relation_size('telemetry_measurement'),pg_indexes_size('telemetry_measurement'),pg_total_relation_size('stand_seed_ingress.live_measurement'),pg_indexes_size('stand_seed_ingress.live_measurement')`, b.SourceID).Scan(&profile, &opTotal, &opIndexes, &upTotal, &upIndexes)
		if e != nil {
			t.Error("functional fixture readback", e)
			return
		}
		t.Logf("functional fixture source_profile=%d expected=%d operational_total=%d indexes=%d upstream_total=%d indexes=%d", profile, b.SourceProfileVersion, opTotal, opIndexes, upTotal, upIndexes)
	})
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	type upstream struct {
		Well   int64               `json:"well"`
		At     time.Time           `json:"at"`
		Values map[string]*float64 `json:"values"`
		Hash   string              `json:"hash"`
	}
	rows := []upstream{}
	payload := []map[string]any{}
	values := map[string]*float64{}
	zero := 0.
	for _, k := range domain.StandSeedChannels() {
		values[k] = &zero
	}
	values["R_izol"] = nil
	for hour := 0; hour < 3; hour++ {
		at := b.Epoch.Add(time.Duration(hour) * time.Hour)
		for _, m := range b.Members {
			h, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, m.WellID, at, values, "")
			if e != nil {
				t.Fatal(e)
			}
			rows = append(rows, upstream{m.WellID, at, values, h})
			payload = append(payload, map[string]any{"well_id": jsonNumber(m.UnitekID), "timestamp": at.Format(time.RFC3339Nano), "values": values})
		}
	}
	raw, _ := json.Marshal(rows)
	if _, e := p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256)SELECT $1,$2,p.well,p.at,p.values,p.hash FROM jsonb_to_recordset($3::jsonb)p(well bigint,at timestamptz,values jsonb,hash text)`, b.TargetID, b.RecipeSHA256, raw); e != nil {
		t.Fatal(e)
	}
	for hour := 0; hour < 3; hour++ {
		if _, e := p.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2,status='running',last_tick_at=clock_timestamp() WHERE target_id=$1`, b.TargetID, b.Epoch.Add(time.Duration(hour)*time.Hour)); e != nil {
			t.Fatal(e)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/stream" || req.URL.Query().Get("since") == "" {
			http.Error(w, "invalid query", 400)
			return
		}
		since, e := time.Parse(time.RFC3339Nano, req.URL.Query().Get("since"))
		if e != nil {
			http.Error(w, "invalid since", 400)
			return
		}
		page := []map[string]any{}
		for _, point := range payload {
			at, _ := time.Parse(time.RFC3339Nano, point["timestamp"].(string))
			if at.After(since) {
				page = append(page, point)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"points": page, "has_more": false})
	}))
	defer server.Close()
	original := http.DefaultTransport
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "stand-data:8092" {
			return nil, fmt.Errorf("unexpected source address")
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original; transport.CloseIdleConnections() })
	codec := telemetry.Secrets{}
	scope, e := service.NewFundScope(ctx, r, b.ActiveCohortVersion)
	if e != nil {
		t.Fatal(e)
	}
	integrations := service.NewIntegrations(r, telemetry.Connector{AllowedHosts: []string{"stand-data"}}, codec).WithScope(scope)
	collector := service.NewStandSeedCollection(r, integrations)
	report, e := collector.CollectStandSeed(ctx, b.TargetID, 5, time.Minute)
	if e != nil || report.Accepted != 3000 || report.Cycles != 1 || report.Status != "waiting_upstream" {
		t.Fatal("real HTTP→Connector result", report, e)
	}
	var acked int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM stand_seed_ingress.measurement_ack`).Scan(&acked); e != nil || acked != 3000 {
		t.Fatal("whole HTTP page not acked", acked, e)
	}
	// Append two later whole groups: next request repeats the last group and advances two.
	rows = rows[:0]
	for hour := 3; hour < 5; hour++ {
		at := b.Epoch.Add(time.Duration(hour) * time.Hour)
		for _, m := range b.Members {
			h, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, m.WellID, at, values, "")
			if e != nil {
				t.Fatal(e)
			}
			rows = append(rows, upstream{m.WellID, at, values, h})
			payload = append(payload, map[string]any{"well_id": jsonNumber(m.UnitekID), "timestamp": at.Format(time.RFC3339Nano), "values": values})
		}
	}
	raw, _ = json.Marshal(rows)
	if _, e = p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256)SELECT $1,$2,p.well,p.at,p.values,p.hash FROM jsonb_to_recordset($3::jsonb)p(well bigint,at timestamptz,values jsonb,hash text)`, b.TargetID, b.RecipeSHA256, raw); e != nil {
		t.Fatal(e)
	}
	for hour := 3; hour < 5; hour++ {
		if _, e = p.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2 WHERE target_id=$1`, b.TargetID, b.Epoch.Add(time.Duration(hour)*time.Hour)); e != nil {
			t.Fatal(e)
		}
	}
	report, e = collector.CollectStandSeed(ctx, b.TargetID, 5, time.Minute)
	if e != nil || report.Accepted != 2000 || report.Duplicates != 1000 || report.Cycles != 1 {
		t.Fatal("one minute lookback lost progress", report, e)
	}
	pending, e := r.StandSeedCollectionProgress(ctx, b.TargetID)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.HandoffStandSeedCollection(ctx, b.TargetID, pending); e == nil {
		t.Fatal("handoff before published history completed")
	}
	// Trusted fixture advances empty gap slots exactly; it never skips the production grid guard.
	if _, e = p.Exec(ctx, `DO $$DECLARE s stand_seed_ingress.live_state;BEGIN LOOP SELECT * INTO s FROM stand_seed_ingress.live_state;EXIT WHEN s.committed_until>=s.seed_cutoff;UPDATE stand_seed_ingress.live_state SET committed_until=s.committed_until+CASE WHEN s.committed_until<s.seed_cutoff-interval '1 day' THEN interval '1 hour' ELSE interval '1 minute' END;END LOOP;END$$`); e != nil {
		t.Fatal(e)
	}
	ready, e := r.StandSeedCollectionProgress(ctx, b.TargetID)
	if e != nil {
		t.Fatal(e)
	}
	bad := ready
	bad.Accepted++
	if e = r.HandoffStandSeedCollection(ctx, b.TargetID, bad); e == nil {
		t.Fatal("stale CAS accepted")
	}
	for range 2 {
		if e = r.HandoffStandSeedCollection(ctx, b.TargetID, ready); e != nil {
			t.Fatal("exact handoff/replay", e)
		}
	}
	s, e := r.Source(ctx, b.SourceID)
	if e != nil {
		t.Fatal(e)
	}
	sha, e := domain.StandSeedSourceConfigSHA256(s)
	if e != nil || sha != b.SourceConfigSHA256 || s.ProfileVersion != b.SourceProfileVersion || s.Status != "running" {
		t.Fatal("handoff changed running source identity", e)
	}
	// Make only the ordinary due-clock prerequisite true; profile/config remain untouched.
	if _, e = p.Exec(ctx, `UPDATE telemetry_source SET next_poll=clock_timestamp()-interval '1 second' WHERE id=$1`, b.SourceID); e != nil {
		t.Fatal(e)
	}
	lease, e := r.ClaimSource(ctx, b.SourceID, true)
	if e != nil || lease == nil {
		t.Fatal("scheduler not admitted after explicit handoff", e)
	}
}
