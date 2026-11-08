package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// Тестовые bindings принадлежат собственным временным схемам, не стендовому manifest.
func attachTestEquipment(t *testing.T, r *domain.UploadResult, kind, source string) {
	t.Helper()
	b, e := os.ReadFile("../../internal/domain/testdata/equipment_norm_alarm.json")
	if e != nil {
		t.Fatal(e)
	}
	var fixture domain.UploadResult
	if e = json.Unmarshal(b, &fixture); e != nil {
		t.Fatal(e)
	}
	d := fixture.EquipmentDiagnostics
	d.Identity.WindowEnd = "2026-01-02T00:00:00Z"
	d.Identity.AsOf = d.Identity.WindowEnd
	d.Identity.WindowStart = "2025-12-31T00:00:00Z"
	d.Identity.ComputedAt = "2026-01-02T01:00:00Z"
	start, end := d.Identity.WindowStart, "2026-01-01T23:59:00Z"
	d.Sampling.ObservedStart = &start
	d.Sampling.ObservedEnd = &end
	r.EquipmentDiagnostics = d
	d.Identity.InputKind = kind
	d.Identity.InputSHA256 = *r.Provenance.InputSHA256
	d.Identity.InputSnapshotID = r.Provenance.InputSnapshotID
	d.Identity.SourceManifestSHA256 = *r.Provenance.SourceManifestSHA256
	r.Provenance.InputKind = source
	r.Provenance.ComputedAt = d.Identity.ComputedAt
	r.Provenance.AsOf = nil
	r.Timeline = []domain.TimelinePoint{{WindowEnd: d.Identity.WindowEnd}}
	ok := true
	r.LastWindowDataOk = &ok
	if !domain.ValidEquipmentDiagnostics(*r) {
		t.Fatal("invalid isolated fixture")
	}
}

func TestEquipmentPGPrivateFileInsufficientPersistenceAndCurrentAuthority(t *testing.T) {
	pool, ctx, store, checks, v := fileJobSetup(t)
	if _, e := store.AcceptFileJob(ctx, v); e != nil {
		t.Fatal(e)
	}
	lease, e := store.ClaimFileJob(context.Background(), fileJobMessage(t, pool, v.Input.ID), strings.Repeat("c", 32))
	if e != nil {
		t.Fatal(e)
	}
	result, e := checks.ComputeStoredInput(ctx, v.Input.ID)
	if e != nil {
		t.Fatal(e)
	}
	result.Result.Verdict = "insufficient"
	attachTestEquipment(t, &result.Result, "canonical_csv", "uploaded_file")
	if _, e = store.FinishFileJob(context.Background(), *lease, &result, nil); e != nil {
		t.Fatal(e)
	}
	// Admission fixture использует legacy session; чтение проверяем actual local graph.
	if _, e = pool.Exec(ctx, `INSERT INTO auth_role(name) VALUES('diagnostic-owner-read'); INSERT INTO auth_role_permission SELECT id,'filechecks.read' FROM auth_role WHERE name='diagnostic-owner-read'; INSERT INTO auth_role_permission SELECT id,'wells.read' FROM auth_role WHERE name='diagnostic-owner-read'; INSERT INTO auth_user_role SELECT 1,id FROM auth_role WHERE name='diagnostic-owner-read'; UPDATE auth_user SET organization_scope='{"kind":"organization","ngdu_id":null,"department_id":null}' WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	own := exportPrincipal(t, store, 1)
	if e = domain.RequirePermissions(own, "filechecks.read"); e != nil {
		t.Fatal("positive actor fixture missing prerequisites", e)
	}
	saved, e := store.FileJobResult(own, 1, v.Input.ID)
	if e != nil || saved.Result.Verdict != "insufficient" || domain.EquipmentDiagnosticsState(&saved.Result) != "attention" {
		t.Fatal("actual typed insufficient not persisted", e)
	}
	sibling := rbacReadUser(t, pool, "diagnostic-sibling", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "filechecks.read", "wells.read")
	if _, e = store.FileJobResult(exportPrincipal(t, store, sibling), 1, v.Input.ID); e == nil {
		t.Fatal("diagnostics bypassed private ownership")
	}
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET active=false WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	if _, e = store.FileJobResult(own, 1, v.Input.ID); e == nil {
		t.Fatal("stale actor read diagnostics")
	}
}

func TestEquipmentPGManualStoredResultAndScope(t *testing.T) {
	pool, ctx, _, _ := savedSetup(t)
	r := postgres.New(pool)
	b, e := os.ReadFile("../../internal/domain/testdata/equipment_norm_alarm.json")
	if e != nil {
		t.Fatal(e)
	}
	var result domain.UploadResult
	if e = json.Unmarshal(b, &result); e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	v := domain.ManualCheck{ID: "diagnostic-manual-check", RequestID: "diagnostic-manual-request", WellID: 1, Start: now.Add(-time.Hour), End: now, CreatedAt: now, InputSHA256: strings.TrimPrefix(*result.Provenance.InputSHA256, "sha256:"), PointsCount: 2, Resolution: "hour", Result: result}
	saved, e := r.SaveManualCheck(ctx, v)
	if e != nil || domain.EquipmentDiagnosticsState(&saved.Result) != "attention" || saved.Result.Verdict != "norm" {
		t.Fatal("manual JSON lost diagnostics", e)
	}
	actor := rbacReadUser(t, pool, "diagnostic-manual-reader", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "checks.read", "wells.read")
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational"]}' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	checks := service.NewChecks(r, nil)
	if _, e = checks.Get(exportPrincipal(t, r, actor), 1, v.ID); e != nil {
		t.Fatal("authorized result lost", e)
	}
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e = checks.Get(exportPrincipal(t, r, actor), 1, v.ID); e == nil {
		t.Fatal("current scope bypass through diagnostics")
	}
}

func TestEquipmentPGPinnedCohortInsufficientPublicationAndExport(t *testing.T) {
	pool, ctx, r, v := cohortInputJobSetup(t)
	// Existing protocol fixture deliberately uses a fake manifest. Export/FundScope
	// additionally require the actual immutable member-map commitment before admission.
	type binding struct {
		ID       int64
		UnitekID *int64
		ArmitsID *int64
		Revision int64
	}
	bindings := make([]binding, 0, len(v.Members))
	for _, m := range v.Members {
		bindings = append(bindings, binding{m.Well.ID, m.Well.UnitekID, m.Well.ArmitsID, m.Well.Revision})
	}
	raw, e := json.Marshal(bindings)
	if e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(raw)
	v.Fixture.CohortManifestSHA256 = hex.EncodeToString(sum[:])
	oldVersion := v.Fixture.CohortVersion
	v.Fixture.CohortVersion = "q2-diagnostics"
	if _, e = pool.Exec(ctx, `INSERT INTO app_cohort(version,manifest_sha256) VALUES($1,$2)`, v.Fixture.CohortVersion, v.Fixture.CohortManifestSHA256); e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `INSERT INTO app_cohort_member(version,well_id,unitek_id,armits_id,revision) SELECT $1,well_id,unitek_id,armits_id,revision FROM app_cohort_member WHERE version=$2`, v.Fixture.CohortVersion, oldVersion); e != nil {
		t.Fatal(e)
	}
	v.FixtureJSON, e = domain.CanonicalCohortFixture(v.Fixture)
	if e != nil {
		t.Fatal(e)
	}
	v.FixtureSHA256 = domain.FileSHA256(v.FixtureJSON)
	v.RequestCommitmentSHA256, e = domain.CohortRequestCommitment(1, v.Fixture.FixtureID, v.FixtureSHA256)
	if e != nil {
		t.Fatal(e)
	}
	r, e = r.WithCohortJobPolicy(domain.CohortJobPolicy{RunID: "q2-storage", TestSchema: pool.Config().ConnConfig.RuntimeParams["search_path"], ManifestSHA256: domain.FileSHA256([]byte("descriptor")), CohortVersion: v.Fixture.CohortVersion, CohortManifestSHA256: v.Fixture.CohortManifestSHA256, AllowedAccountIDs: []int64{1}, Fixtures: []domain.CohortFixturePermit{{FixtureID: v.Fixture.FixtureID, FixtureSHA256: v.FixtureSHA256}}})
	if e != nil {
		t.Fatal(e)
	}
	j, e := r.AcceptCohortJob(ctx, v)
	if e != nil {
		t.Fatal(e)
	}
	claim, e := r.ClaimCohortJob(ctx, cohortMessage(t, pool, j.ID), strings.Repeat("1", 32))
	if e != nil || claim == nil {
		t.Fatal(e)
	}
	defer claim.Close()
	for i := 0; i < 100; i++ {
		renewCohortFixture(t, ctx, r, claim.Lease(), i)
		x, e := r.NextCohortMember(ctx, claim.Lease())
		if e != nil || x == nil {
			t.Fatal(e)
		}
		var cp domain.CohortCheckpoint
		if x.Member.Input != nil {
			cp = cohortScoredCheckpoint(t, *x)
			result := cp.Outcome.Result
			result.Verdict = "insufficient"
			attachTestEquipment(t, result, "canonical_csv", "cohort_snapshot")
			cp.Outcome.Status = "insufficient"
			cp.Outcome.ReasonCode = "insufficient_running_windows"
			cp.Outcome.Diagnostics = &domain.CohortDiagnostics{Verdict: "insufficient"}
			cp.DigestSHA256, e = domain.CohortCheckpointDigest(cp)
			if e != nil {
				t.Fatal(e)
			}
		} else {
			cp = cohortMarkerCheckpoint(t, *x)
		}
		if e = r.CheckpointCohortMember(ctx, claim.Lease(), cp); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = r.FinishCohortJob(ctx, claim.Lease(), nil); e != nil {
		t.Fatal(e)
	}
	snapshot, e := r.CohortSnapshot(ctx, v.Fixture.CohortVersion, &j.RunID)
	if e != nil || len(snapshot.Outcomes) != 100 {
		t.Fatal(e)
	}
	first := snapshot.Outcomes[0]
	if first.Status != "insufficient" || first.Result == nil || domain.EquipmentDiagnosticsState(first.Result) != "attention" || snapshot.Coverage.ScoredCount != 0 || snapshot.Coverage.InsufficientCount != 100 {
		t.Fatal("publication lost typed insufficient or changed binary counts", first)
	}
	alerts, e := r.CohortAlerts(ctx, j.RunID)
	if e != nil || len(alerts) != 0 {
		t.Fatal("independent rule created binary alert", alerts, e)
	}
	actor := rbacReadUser(t, pool, "diagnostic-exporter", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "risks.read", "risks.export", "wells.read", "cohort.runs.read", "runs.read")
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	scope, e := service.NewFundScope(ctx, r, v.Fixture.CohortVersion)
	if e != nil {
		t.Fatal(e)
	}
	ml := service.NewML(r, r, nil, service.RunOptions{Profile: "cohort", CohortVersion: v.Fixture.CohortVersion}).WithCohort(scope, nil, r)
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r).WithScope(scope), ML: ml}, spreadsheet.TableExportEncoder{})
	query, e := service.NormalizeTableQuery("alerts", `{"version":1,"filters":[{"field":"diagnostics","op":"in","values":["attention"]}],"sort":[]}`)
	if e != nil {
		t.Fatal(e)
	}
	request := domain.TableExportRequest{ReportKey: "alerts", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"well", "diagnostics", "model", "reason"}, Context: domain.TableExportContext{RunID: &j.RunID}, Query: query}
	file, e := exports.Export(exportPrincipal(t, r, actor), request)
	if e != nil {
		t.Fatal(e)
	}
	rows := exportCSVRows(t, file)
	if len(rows) != 2 || rows[1][1] != "attention" || rows[1][2] != "Недостаточно данных · без оценки" || !strings.Contains(rows[1][3], "Граница окна не передана") {
		t.Fatal("export predicate diverged or fabricated ML window", rows)
	}
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational"]}' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	file, e = exports.Export(exportPrincipal(t, r, actor), request)
	if e == nil && !file.Empty && len(file.Body) > 0 {
		t.Fatal("current scope leaked diagnostic export")
	}
}
