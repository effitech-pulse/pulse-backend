package integration

import (
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func TestUAEligibilityHistoricalSummaryAndUTC(t *testing.T) {
	p, r, ctx, usage, _ := uaCaptureFixture(t)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	// Current authorization isn't a source for historical eligibility.
	if e := r.CaptureUAEligibility(ctx, today.AddDate(0, 0, -1)); e == nil {
		t.Fatal("backfilled a past day from current role")
	}
	if e := r.CaptureUAEligibility(ctx, today); e != nil {
		t.Fatal(e)
	}
	var n int
	if e := p.QueryRow(ctx, `SELECT count(*)FROM ua_eligibility_day WHERE subject_id=1 AND feature='equipment_passport'`).Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	// One subject over two days/sessions: each accepted use is counted once, not daily unique sums.
	for _, day := range []time.Time{today.AddDate(0, 0, -2), today.AddDate(0, 0, -1)} {
		if _, e := p.Exec(ctx, `INSERT INTO ua_eligibility_day(day,subject_id,feature,cohort_id,reason,policy_version,catalog_version,epoch,fingerprint)VALUES($1,1,'wells','pilot','available','p1','ua-catalog-v1',1,decode(repeat('aa',32),'hex'))`, day); e != nil {
			t.Fatal(e)
		}
	}
	out, e := usage.Summary(ctx, domain.UAUsageQuery{WindowDays: 7})
	if e != nil {
		t.Fatal(e)
	}
	if out.Window.From != domain.UATimestamp(today.AddDate(0, 0, -7)) || out.Window.To != domain.UATimestamp(today) || len(out.Features) != 8 {
		t.Fatal(out.Window)
	}
	if !out.Features[0].Eligible || out.Features[0].Uses != "0" {
		t.Fatal(out.Features[0])
	}
}

func TestUAEligibilityHeartbeatRestartAndGap(t *testing.T) {
	p, r, ctx, _, _ := uaCaptureFixture(t)
	if e := r.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_coverage_day SET quota_gap=true WHERE cohort_id='pilot'`); e != nil {
		t.Fatal(e)
	}
	fresh := postgres.New(p)
	if e := fresh.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	var quotaGap bool
	if e := p.QueryRow(ctx, `SELECT quota_gap FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&quotaGap); e != nil || !quotaGap {
		t.Fatal("quota gap healed", quotaGap, e)
	}
	var readGap, eligibilityGap, complete bool
	if e := p.QueryRow(ctx, `SELECT read_gap,eligibility_gap,collector_complete FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&readGap, &eligibilityGap, &complete); e != nil || !readGap || !eligibilityGap || complete {
		t.Fatal(readGap, eligibilityGap, complete, e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_collector_state SET heartbeat_at=clock_timestamp()-interval '121 seconds'`); e != nil {
		t.Fatal(e)
	}
	if e := fresh.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	if e := fresh.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	if e := p.QueryRow(ctx, `SELECT collector_complete FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&complete); e != nil || complete {
		t.Fatal("heartbeat healed an unobservable gap", complete, e)
	}
}

func TestUAEligibilityNinetyDaysRevocationNoBackfillAndNoNotice(t *testing.T) {
	p, r, ctx, usage, _ := uaCaptureFixture(t)
	pair := rbacReadUser(t, p, "ua-readonly-pair", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read", "equipment_passports.read")
	if _, e := p.Exec(ctx, `INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES($1,'pair','research','','2000-01-01')`, pair); e != nil {
		t.Fatal(e)
	}

	today := time.Now().UTC().Truncate(24 * time.Hour)
	at := today.AddDate(0, 0, -89).Add(time.Hour)
	r.WithUAClock(func() time.Time { return at })
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['telemetry.read','checks.read'])k WHERE user_id=1 ON CONFLICT DO NOTHING;DELETE FROM ua_policy_notice WHERE subject_id=1`); e != nil {
		t.Fatal(e)
	}
	for d := 0; d < 90; d++ {
		at = today.AddDate(0, 0, -89+d).Add(time.Hour)
		if d == 1 {
			if _, e := p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='telemetry.read' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=1)`); e != nil {
				t.Fatal(e)
			}
		}
		if e := r.CaptureUAEligibility(ctx, at); e != nil {
			t.Fatalf("day %d: %v", d, e)
		}
	}
	var telemetry, checks, passport, days int
	if e := p.QueryRow(ctx, `SELECT count(*)FILTER(WHERE feature='telemetry'),count(*)FILTER(WHERE feature='checks'),count(*)FILTER(WHERE feature='equipment_passport'),count(DISTINCT day) FROM ua_eligibility_day WHERE subject_id=1`).Scan(&telemetry, &checks, &passport, &days); e != nil || telemetry != 1 || checks != 90 || passport != 90 || days != 90 {
		t.Fatal(telemetry, checks, passport, days, e)
	}
	var pairDays int
	if e := p.QueryRow(ctx, `SELECT count(*)FROM ua_eligibility_day WHERE subject_id=$1 AND feature='equipment_passport'`, pair).Scan(&pairDays); e != nil || pairDays != 90 {
		t.Fatal("readonly zero-use subject excluded", pairDays, e)
	}
	var complete bool
	if e := p.QueryRow(ctx, `SELECT bool_and(gate_complete)FROM ua_coverage_day WHERE cohort_id='pilot'`).Scan(&complete); e != nil || complete {
		t.Fatal("missing notice hidden", complete, e)
	}
	out, e := usage.Summary(ctx, domain.UAUsageQuery{WindowDays: 90})
	if e != nil {
		t.Fatal(e)
	}
	if !out.Features[2].Eligible || out.Features[2].Uses != "0" || out.Coverage.Complete {
		t.Fatal("historical eligibility lost or capture gap hidden")
	}
	// The Q1 source is off, while the independent period-check path stayed eligible.
	if !out.Features[4].Eligible {
		t.Fatal("Q1 disabled period checks")
	}
}

func TestUAEligibilityFiveGatesAndScopeDoNotBackfill(t *testing.T) {
	p, r, ctx, _, _ := uaCaptureFixture(t)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	at := today.AddDate(0, 0, -6)
	r.WithUAClock(func() time.Time { return at })
	caps := domain.UASourceCapabilities{Wells: true, EquipmentPassport: true, PeriodChecks: true, Tasks: true}
	for d := 0; d < 6; d++ {
		at = today.AddDate(0, 0, -6+d)
		r.WithUASources(d != 3, caps)
		if _, e := p.Exec(ctx, `UPDATE ua_activation SET collection=$1,policy_approved=$2,tasks=$2,self_history=$2`, d != 1 && d != 2, d != 2); e != nil {
			t.Fatal(e)
		}
		if _, e := p.Exec(ctx, `UPDATE auth_user SET organization_scope='{"kind":"organization","ngdu_id":null,"department_id":null}' WHERE id=1`); e != nil {
			t.Fatal(e)
		}
		if d == 4 {
			if _, e := p.Exec(ctx, `UPDATE auth_user SET organization_scope='{"kind":"none","ngdu_id":null,"department_id":null}' WHERE id=1`); e != nil {
				t.Fatal(e)
			}
		}
		if d == 5 {
			r.WithUASources(true, domain.UASourceCapabilities{})
		}
		if e := r.CaptureUAEligibility(ctx, at); e != nil {
			t.Fatal(e)
		}
	}
	var n int
	if e := p.QueryRow(ctx, `SELECT count(*) FROM ua_eligibility_day WHERE subject_id=1 AND feature='equipment_passport'`).Scan(&n); e != nil || n != 1 {
		t.Fatal("unavailable days reconstructed", n, e)
	}
}

func TestUAEligibilityUsageIndependentWindowsAndManagerCurrentAuthority(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	uaWellCapture(t, r, ctx, usage, token, 36001, "current result")
	uaWellCapture(t, r, ctx, usage, token, 36002, "old use new result")
	for i, day := range []time.Time{today.AddDate(0, 0, -1), today.AddDate(0, 0, -8)} {
		if _, e := p.Exec(ctx, `UPDATE ua_intent SET accepted_at=$1,accepted_day=($1::timestamptz AT TIME ZONE 'UTC')::date WHERE intent_id=$2`, day, uaReq(36001+i)); e != nil {
			t.Fatal(e)
		}
		if _, e := p.Exec(ctx, `INSERT INTO ua_eligibility_day(day,subject_id,feature,cohort_id,reason,policy_version,catalog_version,epoch,fingerprint)SELECT accepted_day,subject_id,feature,cohort_id,'available',policy_version,catalog_version,authz_epoch,fingerprint FROM ua_intent WHERE intent_id=$1 ON CONFLICT DO NOTHING`, uaReq(36001+i)); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := p.Exec(ctx, `UPDATE ua_capture_outbox SET recorded_at=$1 WHERE intent_id=$2`, today.AddDate(0, 0, -1), uaReq(36002)); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	out, e := usage.Summary(ctx, domain.UAUsageQuery{WindowDays: 7})
	if e != nil {
		t.Fatal(e)
	}
	if out.Features[1].Uses != "1" || out.Features[1].Outcomes.Committed != "1" || out.Features[1].Outcomes.Unknown != "1" {
		t.Fatal("accepted/recorded/as_of lanes mixed", out.Features[1])
	}
	manager := rbacReadUser(t, p, "ua-summary-manager", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.usage.employee.read")
	a, e := r.Authorization(ctx, manager)
	if e != nil {
		t.Fatal(e)
	}
	managerCtx := domain.WithPrincipal(ctx, domain.Principal{AccountID: &manager, Authorization: &a, Authenticated: true, Mechanism: "session"})
	managerCtx = domain.WithUASessionDigest(managerCtx, "")
	subject := int64(1)
	q := domain.UAUsageQuery{WindowDays: 7, EmployeeID: &subject}
	if _, e = usage.Summary(managerCtx, q); e == nil {
		t.Fatal("manager without gate/grant")
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET manager_usage=true`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,1,'ua.usage.employee.read','research','','organization')`, manager); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Summary(managerCtx, q); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET active=false WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Summary(managerCtx, q); e == nil {
		t.Fatal("inactive target leaked")
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET active=true WHERE id=1;UPDATE ua_employee_grant SET revoked_at=now()`); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Summary(managerCtx, q); e == nil {
		t.Fatal("revoked grant leaked")
	}
}

func TestUAEligibilityOptionalHookFailureKeepsDomainCommitAndGap(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	origin, e := usage.ValidateRequestOrigin(ctx, token, uaReq(37001), "well_card.save_metadata")
	if e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `CREATE FUNCTION ua_elig_fail() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic eligibility failure';END$$;CREATE TRIGGER ua_elig_fail BEFORE INSERT ON ua_eligibility_day FOR EACH ROW EXECUTE FUNCTION ua_elig_fail()`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.PatchWell(domain.WithUARequestOrigin(ctx, origin), 1, domain.WellPatch{Responsible: domain.Field[string]{Present: true, Value: "hook source survived"}}); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `DROP TRIGGER ua_elig_fail ON ua_eligibility_day`); e != nil {
		t.Fatal(e)
	}
	if e := r.CaptureUAEligibility(ctx, time.Now()); e != nil {
		t.Fatal(e)
	}
	var complete bool
	var responsible string
	if e := p.QueryRow(ctx, `SELECT eligibility_complete FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&complete); e != nil || complete {
		t.Fatal("hook failure hidden", complete, e)
	}
	if e := p.QueryRow(ctx, `SELECT responsible FROM well WHERE id=1`).Scan(&responsible); e != nil || responsible != "hook source survived" {
		t.Fatal(responsible, e)
	}
}

func TestUAEligibilityQ1OffIgnoresWorkerHeartbeat(t *testing.T) {
	p, r, ctx, _, _ := uaCaptureFixture(t)
	if e := r.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_coverage_day SET gate_complete=true,collector_complete=true,eligibility_complete=true,degraded=false,read_gap=false,eligibility_gap=false;INSERT INTO ua_collector_state(app_scope,cohort_version,producer_role,process_id,heartbeat_at)VALUES('research','','file_worker','old-worker',clock_timestamp()-interval '121 seconds')`); e != nil {
		t.Fatal(e)
	}
	if e := r.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	var complete bool
	if e := p.QueryRow(ctx, `SELECT collector_complete FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&complete); e != nil || !complete {
		t.Fatal("Q1 off disabled period collection", complete, e)
	}
	r.WithUASources(true, domain.UASourceCapabilities{Wells: true, PeriodChecks: true, FileChecks: true, Tasks: true, EquipmentPassport: true})
	if e := r.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	if e := p.QueryRow(ctx, `SELECT collector_complete FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&complete); e != nil || complete {
		t.Fatal("required worker gap hidden", complete, e)
	}
}
