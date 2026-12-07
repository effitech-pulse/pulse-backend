package integration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStandSeedRetentionRequiresSeparatePolicyReceipt(t *testing.T) {
	t0 := time.Now().UTC().Truncate(time.Hour).Add(-12*time.Hour + 45*time.Minute)
	p, r, b := standUpstreamFixtureAt(t, t0)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	oldMinute := b.T0.Add(-24*time.Hour + time.Minute)
	values := map[string]*float64{}
	zero := 0.
	for _, k := range domain.StandSeedChannels() {
		values[k] = &zero
	}
	hash, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, b.Members[0].WellID, oldMinute, values, "")
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(values)
	if _, e = p.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,source_id,stand_seed_target_id,stand_seed_recipe_sha256,stand_seed_content_sha256)VALUES($1,$2,$3,$4,$5,$6,$7)`, service.PulseTelemetryID(b.Members[0].WellID), oldMinute, raw, b.SourceID, b.TargetID, b.RecipeSHA256, hash); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DO $$DECLARE s stand_seed_ingress.live_state;BEGIN LOOP SELECT * INTO s FROM stand_seed_ingress.live_state;EXIT WHEN s.committed_until>=s.seed_cutoff-interval '1 day'+interval '1 minute';UPDATE stand_seed_ingress.live_state SET committed_until=CASE WHEN s.committed_until=s.epoch-interval '1 microsecond' THEN s.epoch WHEN s.committed_until<s.seed_cutoff-interval '1 day' THEN s.committed_until+interval '1 hour' ELSE s.committed_until+interval '1 minute' END;END LOOP;END$$`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE telemetry_source SET last_measured=$2 WHERE id=$1`, b.SourceID, oldMinute); e != nil {
		t.Fatal(e)
	}
	report, e := r.RetainStandSeed(ctx, b.TargetID, 1000)
	if e != nil || report.Status != "disabled" || report.OperationalDeleted != 0 {
		t.Fatal("retention enabled without own approved receipt", report, e)
	}
	policy := domain.StandSeedRetentionPolicy{TargetID: b.TargetID, RecipeSHA256: b.RecipeSHA256, Policy: "stand-retention-v1"}
	body, _ := json.Marshal(policy)
	request := domain.StandSeedRequest{RequestID: uuid.NewString(), Body: body}
	commitment, _ := domain.StandSeedRequestCommitment(request)
	op, e := r.BeginStandSeedOperation(ctx, b.TargetID, "retention:stand-retention-v1", request, commitment)
	if e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e = r.ApproveStandSeedRetention(ctx, op, policy); e != nil {
			t.Fatal("policy approval/replay", e)
		}
	}
	report, e = r.RetainStandSeed(ctx, b.TargetID, 1)
	if e != nil || report.OperationalDeleted != 1 || report.UpstreamDeleted != 0 {
		t.Fatal("single-copy full ownership proof", report, e)
	}
	report, e = r.RetainStandSeed(ctx, b.TargetID, 1000)
	if e != nil || report.OperationalDeleted != 0 || report.UpstreamDeleted != 0 {
		t.Fatal("restart/replay delete", report, e)
	}
	for _, limit := range []int{0, 1001} {
		if _, e = r.RetainStandSeed(ctx, b.TargetID, limit); e == nil {
			t.Fatal("unbounded prune accepted")
		}
	}
}

func approveRetentionFixture(t *testing.T, r *postgres.Repository, b domain.StandSeedBinding) {
	t.Helper()
	ctx := legacyResearchFixtureContext()
	policy := domain.StandSeedRetentionPolicy{TargetID: b.TargetID, RecipeSHA256: b.RecipeSHA256, Policy: "stand-retention-v1"}
	body, _ := json.Marshal(policy)
	request := domain.StandSeedRequest{RequestID: uuid.NewString(), Body: body}
	h, _ := domain.StandSeedRequestCommitment(request)
	op, e := r.BeginStandSeedOperation(ctx, b.TargetID, "retention:stand-retention-v1", request, h)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.ApproveStandSeedRetention(ctx, op, policy); e != nil {
		t.Fatal(e)
	}
}
func retentionPointFixture(t *testing.T, p *pgxpool.Pool, b domain.StandSeedBinding, ordinal int, at time.Time, opKind, upKind string) {
	t.Helper()
	ctx := legacyResearchFixtureContext()
	v := map[string]*float64{}
	zero := 0.
	for _, k := range domain.StandSeedChannels() {
		v[k] = &zero
	}
	well := b.Members[ordinal].WellID
	h, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, well, at, v, "")
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(v)
	if upKind != "" {
		if _, e = p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256)VALUES($1,$2,$3,$4,$5,$6)`, b.TargetID, b.RecipeSHA256, well, at, raw, h); e != nil {
			t.Fatal(e)
		}
		if upKind == "acked" {
			if _, e = p.Exec(ctx, `INSERT INTO stand_seed_ingress.measurement_ack(target_id,well_id,measured_at,acknowledged_content_sha256)VALUES($1,$2,$3,decode($4,'hex'))`, b.TargetID, well, at, h); e != nil {
				t.Fatal(e)
			}
		}
	}
	if opKind != "" {
		var target, recipe, hash *string
		source := "manual"
		if opKind != "manual" {
			target = &b.TargetID
			recipe = &b.RecipeSHA256
			hash = &h
			source = b.SourceID
		}
		if opKind == "changed" {
			one := 1.
			v["Ia"] = &one
			raw, _ = json.Marshal(v)
		}
		if _, e = p.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,source_id,stand_seed_target_id,stand_seed_recipe_sha256,stand_seed_content_sha256)VALUES($1,$2,$3,$4,$5,$6,$7)`, service.PulseTelemetryID(well), at, raw, source, target, recipe, hash); e != nil {
			t.Fatal(e)
		}
	}
}
func retentionAdvanceFixture(t *testing.T, p *pgxpool.Pool, b domain.StandSeedBinding) {
	t.Helper()
	ctx := legacyResearchFixtureContext()
	if _, e := p.Exec(ctx, `DO $$DECLARE s stand_seed_ingress.live_state;BEGIN LOOP SELECT * INTO s FROM stand_seed_ingress.live_state;EXIT WHEN s.committed_until>=s.seed_cutoff-interval '1 minute';UPDATE stand_seed_ingress.live_state SET committed_until=CASE WHEN s.committed_until=s.epoch-interval '1 microsecond' THEN s.epoch WHEN s.committed_until<s.seed_cutoff-interval '24 hours' THEN s.committed_until+interval '1 hour' ELSE s.committed_until+interval '1 minute' END;END LOOP;END$$`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE telemetry_source SET last_measured=$2 WHERE id=$1`, b.SourceID, b.T0.Add(-time.Minute)); e != nil {
		t.Fatal(e)
	}
}
func TestStandSeedRetentionMixedOwnershipHoldAndAtomicRestart(t *testing.T) {
	t0 := time.Now().UTC().Truncate(time.Hour).Add(-12*time.Hour + 45*time.Minute)
	p, r, b := standUpstreamFixtureAt(t, t0)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	old := b.T0.Add(-24*time.Hour + time.Minute)
	retentionPointFixture(t, p, b, 0, old, "own", "acked")
	retentionPointFixture(t, p, b, 1, b.Epoch, "own", "acked")
	retentionPointFixture(t, p, b, 2, b.T0.Add(-24*time.Hour), "own", "acked")
	retentionPointFixture(t, p, b, 3, b.T0.Add(-time.Minute), "own", "acked")
	retentionPointFixture(t, p, b, 4, old, "changed", "acked")
	retentionPointFixture(t, p, b, 5, old, "own", "unacked")
	retentionPointFixture(t, p, b, 6, old, "manual", "acked")
	retentionPointFixture(t, p, b, 7, old, "own", "acked")
	retentionPointFixture(t, p, b, 7, old.Add(time.Minute), "own", "acked")
	retentionPointFixture(t, p, b, 8, b.T0.Add(-24*time.Hour+15*time.Minute), "own", "acked")
	retentionPointFixture(t, p, b, 9, old, "", "acked")
	retentionPointFixture(t, p, b, 10, old, "own", "")
	if _, e := p.Exec(ctx, `INSERT INTO stand_seed_ingress.input_hold(target_id,hold_id,well_id,start_at,end_at)VALUES($1,$2,$3,$4,$5)`, b.TargetID, uuid.NewString(), b.Members[7].WellID, old, old.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	retentionAdvanceFixture(t, p, b)
	// A syntactically valid SHA alone does not prove an immutable captured input.
	holdTx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = holdTx.Exec(ctx, `UPDATE stand_seed_ingress.input_hold SET capture_sha256=repeat('a',64),released_at=clock_timestamp() WHERE target_id=$1`, b.TargetID)
	holdTx.Rollback(ctx)
	if err == nil {
		t.Error("unproven hold release accepted")
	}
	approveRetentionFixture(t, r, b)
	// Failure after operational DELETE and before upstream DELETE must leave both copies intact.
	if _, e := p.Exec(ctx, `CREATE FUNCTION fail_retention_delete()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'test delete fault';END$$;CREATE TRIGGER fail_retention_delete BEFORE DELETE ON stand_seed_ingress.live_measurement FOR EACH ROW EXECUTE FUNCTION fail_retention_delete()`); e != nil {
		t.Fatal(e)
	}
	failed, e := r.RetainStandSeed(ctx, b.TargetID, 2)
	if e == nil || failed.OperationalDeleted != 0 || failed.UpstreamDeleted != 0 || failed.Status != "failed" {
		t.Fatal("rollback reported successful deletions", failed, e)
	}
	var op, up int
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*) FROM telemetry_measurement),(SELECT count(*) FROM stand_seed_ingress.live_measurement)`).Scan(&op, &up); e != nil || op != 11 || up != 11 {
		t.Fatal("one copy escaped failed prune", op, up, e)
	}
	if _, e = p.Exec(ctx, `DROP TRIGGER fail_retention_delete ON stand_seed_ingress.live_measurement`); e != nil {
		t.Fatal(e)
	}
	first, e := r.RetainStandSeed(ctx, b.TargetID, 2)
	if e != nil || first.OperationalDeleted != 2 || first.UpstreamDeleted != 2 {
		t.Fatal("key bound", first, e)
	}
	rest, e := r.RetainStandSeed(ctx, b.TargetID, 1000)
	if e != nil || rest.OperationalDeleted != 3 || rest.UpstreamDeleted != 3 || rest.Held != 1 || rest.Conflicts != 3 {
		t.Fatal("mixed proof/relativehour/hold boundaries", rest, e)
	}
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*) FROM telemetry_measurement),(SELECT count(*) FROM stand_seed_ingress.live_measurement)`).Scan(&op, &up); e != nil || op != 6 || up != 6 {
		t.Fatal("protected row changed", op, up, e)
	}
	replay, e := r.RetainStandSeed(ctx, b.TargetID, 1000)
	if e != nil || replay.OperationalDeleted != 0 || replay.UpstreamDeleted != 0 || replay.Held != 1 || replay.Conflicts != 3 {
		t.Fatal("restart changed protected rows", replay, e)
	}
	// Manual source config drift invalidates the policy's ability to delete anything further.
	if _, e = p.Exec(ctx, `UPDATE telemetry_source SET config=jsonb_set(config,'{profile_version}','9')`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.RetainStandSeed(ctx, b.TargetID, 1000); e == nil {
		t.Fatal("source drift pruned rows")
	}
}

func TestStandSeedRetentionMaximum1000KeysBudget(t *testing.T) {
	t0 := time.Now().UTC().Truncate(time.Hour).Add(-12*time.Hour + 45*time.Minute)
	p, r, b := standUpstreamFixtureAt(t, t0)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	at := b.T0.Add(-24*time.Hour + time.Minute)
	for ordinal := 0; ordinal < 1000; ordinal++ {
		retentionPointFixture(t, p, b, ordinal, at, "own", "acked")
	}
	retentionAdvanceFixture(t, p, b)
	approveRetentionFixture(t, r, b)
	started := time.Now()
	out, e := r.RetainStandSeed(ctx, b.TargetID, 1000)
	elapsed := time.Since(started)
	t.Logf("maximum1000 keys elapsed=%s operational=%d upstream=%d", elapsed, out.OperationalDeleted, out.UpstreamDeleted)
	if e != nil || out.OperationalDeleted != 1000 || out.UpstreamDeleted != 1000 || elapsed >= 5*time.Second {
		t.Fatal("maximum bounded prune failed existing budget", out, e)
	}
}

func TestStandSeedRetentionRepeatsCurrentActorAuthority(t *testing.T) {
	t0 := time.Now().UTC().Truncate(time.Hour).Add(-12*time.Hour + 45*time.Minute)
	p, r, b := standUpstreamFixtureAt(t, t0)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	at := b.T0.Add(-24*time.Hour + time.Minute)
	retentionPointFixture(t, p, b, 0, at, "own", "acked")
	retentionAdvanceFixture(t, p, b)
	approveRetentionFixture(t, r, b)
	user := rbacReadUser(t, p, "seed-retainer", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "integrations.collect", "integrations.read", "telemetry.read", "wells.read")
	if _, e := p.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, user); e != nil {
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
	if _, e = p.Exec(ctx, `CREATE FUNCTION revoke_seed_retainer()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN UPDATE auth_user SET active=false WHERE login='seed-retainer';RETURN OLD;END$$;CREATE TRIGGER revoke_seed_retainer BEFORE DELETE ON telemetry_measurement FOR EACH ROW EXECUTE FUNCTION revoke_seed_retainer()`); e != nil {
		t.Fatal(e)
	}
	report, e := r.RetainStandSeed(actor, b.TargetID, 1000)
	rbacReadErrorKind(t, e, domain.Forbidden)
	if report.OperationalDeleted != 0 || report.UpstreamDeleted != 0 {
		t.Fatal("rolled back deletions reported", report)
	}
	var count int
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*) FROM telemetry_measurement)+(SELECT count(*) FROM stand_seed_ingress.live_measurement)`).Scan(&count); e != nil || count != 2 {
		t.Fatal("late revocation deleted rows", count, e)
	}
	var active bool
	if e = p.QueryRow(ctx, `SELECT active FROM auth_user WHERE id=$1`, user).Scan(&active); e != nil || !active {
		t.Fatal("failed prune changed actor", e)
	}
}
