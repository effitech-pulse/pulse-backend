package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestStandSeedCapacityProofWithoutStatistics(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `ALTER TABLE telemetry_measurement SET(autovacuum_enabled=false);ALTER TABLE stand_seed_ingress.live_measurement SET(autovacuum_enabled=false);ALTER TABLE stand_seed_ingress.measurement_ack SET(autovacuum_enabled=false)`); e != nil {
		t.Fatal(e)
	}
	values := map[string]*float64{}
	zero := 0.
	for _, k := range domain.StandSeedChannels() {
		values[k] = &zero
	}
	raw, _ := json.Marshal(values)
	if _, e := p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256) SELECT $1,$2,70001+n%1000,$3::timestamptz+(n/1000)*interval '1 hour',$4::jsonb,repeat('a',64) FROM generate_series(0,34931)n`, b.TargetID, b.RecipeSHA256, b.Epoch, raw); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,source_id,stand_seed_target_id,stand_seed_recipe_sha256,stand_seed_content_sha256) SELECT 'pulse:'||well_id::text,measured_at,values,$3,target_id,recipe_hash,content_sha256 FROM stand_seed_ingress.live_measurement WHERE target_id=$1 AND recipe_hash=$2`, b.TargetID, b.RecipeSHA256, b.SourceID); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO stand_seed_ingress.measurement_ack(target_id,well_id,measured_at,acknowledged_content_sha256) SELECT target_id,well_id,measured_at,decode(content_sha256,'hex') FROM stand_seed_ingress.live_measurement`); e != nil {
		t.Fatal(e)
	}
	var statless bool
	if e := p.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pg_statistic WHERE starelid IN ('telemetry_measurement'::regclass,'stand_seed_ingress.live_measurement'::regclass,'stand_seed_ingress.measurement_ack'::regclass))`).Scan(&statless); e != nil || !statless {
		t.Fatal("fixture must have no planner statistics", e)
	}
	proofCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	start := time.Now()
	s, e := capacitySnapshotRead(proofCtx, p, b)
	cancel()
	if e != nil || !s.CountsAvailable || !s.SizesAvailable || s.UpstreamRows != 34932 || s.OperationalRows != 34932 || s.AcknowledgedRows != 34932 || s.LedgerRows != 34932 || s.ProvenRows != 34932 || s.AcknowledgementSHA256 == "" {
		t.Fatal("full no-stat proof", s, e)
	}
	t.Logf("full34932 no-stat proof elapsed=%s payload=%d ledger=%d aggregate=%d", time.Since(start), s.Payload.Total, s.ACKLedger.Total, s.Upstream.Total)
	if s.Upstream.Total != s.Payload.Total+s.ACKLedger.Total || s.Upstream.Indexes != s.Payload.Indexes+s.ACKLedger.Indexes {
		t.Fatal("ledger omitted from logical upstream copy")
	}
	planCtx, cancelPlan := context.WithTimeout(ctx, 5*time.Second)
	defer cancelPlan()
	var plan []byte
	if e = p.QueryRow(planCtx, "EXPLAIN (ANALYZE,BUFFERS,SETTINGS,FORMAT JSON) "+capacityProofPageSQL, b.TargetID, b.RecipeSHA256, b.SourceID, b.Epoch.Add(-time.Microsecond), int64(0)).Scan(&plan); e != nil {
		t.Fatal(e)
	}
	t.Logf("no-stat bounded PK lookup EXPLAIN %s", plan)
	var nodes []struct{ Plan map[string]any }
	if e = json.Unmarshal(plan, &nodes); e != nil {
		t.Fatal(e)
	}
	found := map[string]bool{}
	var visit func(map[string]any)
	visit = func(n map[string]any) {
		if rel, ok := n["Relation Name"].(string); ok && (rel == "telemetry_measurement" || rel == "measurement_ack") {
			kind, _ := n["Node Type"].(string)
			cond, _ := n["Index Cond"].(string)
			if kind == "Bitmap Heap Scan" {
				cond, _ = n["Recheck Cond"].(string)
				kind = "Bitmap Index Lookup"
			}
			if !strings.Contains(kind, "Index") || !strings.Contains(cond, "well_id") || !strings.Contains(cond, "measured_at") {
				t.Fatalf("unbounded lookup %v", n)
			}
			found[rel] = true
		}
		if children, ok := n["Plans"].([]any); ok {
			for _, child := range children {
				visit(child.(map[string]any))
			}
		}
	}
	visit(nodes[0].Plan)
	if !found["telemetry_measurement"] || !found["measurement_ack"] {
		t.Fatal("PK lookups not proven", found)
	}
	// Exact JSON comparison, rather than stored-hash equality, must detect tampering.
	if _, e = p.Exec(ctx, `UPDATE telemetry_measurement SET values=jsonb_set(values,'{Ia}','1') WHERE well_id='pulse:70001' AND measured_at=$1`, b.Epoch); e != nil {
		t.Fatal(e)
	}
	changed, e := capacitySnapshotRead(ctx, p, b)
	if e != nil || changed.ProvenRows != 34931 {
		t.Fatal("changed JSON passed exact proof", changed.ProvenRows, e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM telemetry_measurement WHERE well_id='pulse:70002' AND measured_at=$1`, b.Epoch); e != nil {
		t.Fatal(e)
	}
	missing, e := capacitySnapshotRead(ctx, p, b)
	if e != nil || missing.OperationalRows != 34931 || missing.ProvenRows != 34930 || missing.UpstreamRows != 34932 {
		t.Fatal("missing operational key lost from proof", missing, e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,source_id,stand_seed_target_id,stand_seed_recipe_sha256,stand_seed_content_sha256)VALUES('pulse:70001',$1,$2,$3,$4,$5,repeat('a',64))`, b.Epoch.Add(40*time.Hour), raw, b.SourceID, b.TargetID, b.RecipeSHA256); e != nil {
		t.Fatal(e)
	}
	extra, e := capacitySnapshotRead(ctx, p, b)
	if e != nil || extra.OperationalRows != 34932 || extra.ProvenRows != 34930 {
		t.Fatal("extra operational key not independently counted", extra, e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM stand_seed_ingress.live_measurement WHERE target_id=$1 AND well_id=70003 AND measured_at=$2`, b.TargetID, b.Epoch); e != nil {
		t.Fatal(e)
	}
	cascade, e := capacitySnapshotRead(ctx, p, b)
	if e != nil || cascade.UpstreamRows != 34931 || cascade.LedgerRows != 34931 || cascade.AcknowledgedRows != 34931 || cascade.OperationalRows != 34932 {
		t.Fatal("cascade/extra owned keys not counted", cascade, e)
	}
	expired, cancelExpired := context.WithCancel(ctx)
	cancelExpired()
	unknown, e := capacitySnapshotRead(expired, p, b)
	if e == nil {
		t.Fatal("expired proof accepted")
	}
	encoded, _ := json.Marshal(unknown)
	if strings.Contains(string(encoded), `"upstream_rows"`) {
		t.Fatal("unknown count serialized as zero")
	}
}

func TestStandSeedFreshReaderWithoutStatistics(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `ALTER TABLE dev_stand.well SET(autovacuum_enabled=false);ALTER TABLE dev_stand.app_cohort SET(autovacuum_enabled=false);ALTER TABLE dev_stand.app_cohort_member SET(autovacuum_enabled=false);ALTER TABLE dev_stand.stand_seed_upstream_binding SET(autovacuum_enabled=false);ALTER TABLE stand_seed_ingress.member SET(autovacuum_enabled=false);ALTER TABLE stand_seed_ingress.live_state SET(autovacuum_enabled=false);ALTER TABLE stand_seed_ingress.live_measurement SET(autovacuum_enabled=false)`); e != nil {
		t.Fatal(e)
	}
	values := map[string]*float64{}
	zero := 0.
	for _, k := range domain.StandSeedChannels() {
		values[k] = &zero
	}
	raw, _ := json.Marshal(values)
	if _, e := p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256) SELECT $1,$2,70001+n%1000,$3::timestamptz+(n/1000)*interval '1 hour',$4::jsonb,repeat('a',64) FROM generate_series(0,5999)n`, b.TargetID, b.RecipeSHA256, b.Epoch, raw); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 6; i++ {
		if _, e := p.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2 WHERE target_id=$1`, b.TargetID, b.Epoch.Add(time.Duration(i)*time.Hour)); e != nil {
			t.Fatal(e)
		}
	}
	var noStats bool
	if e := p.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pg_statistic WHERE starelid IN ('dev_stand.well'::regclass,'stand_seed_ingress.member'::regclass,'stand_seed_ingress.live_measurement'::regclass))`).Scan(&noStats); e != nil || !noStats {
		t.Fatal("fresh reader fixture has statistics", e)
	}
	const query = `SELECT t.well_id,t.unitek_id,t.measured_at,t.values,t.quality,t.content_sha256 FROM stand_seed_dataset.telemetry t JOIN stand_seed_dataset.registry r ON r.well_id=t.well_id WHERE r.active AND r.archived_at IS NULL AND t.measured_at>$1 AND t.measured_at<=$2 ORDER BY t.measured_at,t.well_id LIMIT 3001`
	var plan []byte
	if e := p.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+query, b.Epoch.Add(-time.Microsecond), b.Epoch.Add(5*time.Hour)).Scan(&plan); e != nil {
		t.Fatal(e)
	}
	t.Logf("fresh reader original query plan %s", plan)
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start := time.Now()
	rows, e := p.Query(bounded, query, b.Epoch.Add(-time.Microsecond), b.Epoch.Add(5*time.Hour))
	if e != nil {
		t.Fatal("fresh reader10s", e)
	}
	n := 0
	for rows.Next() {
		n++
	}
	rows.Close()
	if e = rows.Err(); e != nil || n != 3001 {
		t.Fatal("fresh reader10s exact page", n, e)
	}
	t.Logf("fresh reader no-stat3001row page elapsed=%s", time.Since(start))
}
