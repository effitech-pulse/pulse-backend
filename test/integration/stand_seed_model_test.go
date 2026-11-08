package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type standFixturePinnedScorer struct{ calls int }

func (s *standFixturePinnedScorer) UploadCohortPinned(_ context.Context, p domain.ExecutionPin, i domain.PinnedInputIdentity, _ io.Reader) (domain.UploadResult, error) {
	s.calls++
	end := "2026-11-08T15:45:00Z"
	return domain.UploadResult{Verdict: "alert", LatestRisk: .8, Timeline: []domain.TimelinePoint{{WindowEnd: end}}, ModelName: &p.ModelName, ModelVersion: &p.BundleSHA256, DecisionRule: p.DecisionRule, Provenance: &domain.Provenance{InputKind: "cohort_snapshot", InputSnapshotID: &i.InputSnapshotID, InputSHA256: &i.CanonicalSHA256, ContextVersion: &p.ContextVersion, FeatureRecipeSHA256: &p.FeatureRecipeSHA256, FeatureSchemaSHA256: &p.FeatureSchemaSHA256, SourceManifestSHA256: &p.SourceManifestSHA256, RuntimeManifestSHA256: &p.RuntimeManifestSHA256}}, nil
}
func TestStandSeedModelCaptureCheckpointPublish(t *testing.T) {
	pool, r, b := standUpstreamFixture(t)
	setup := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(setup, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	r = r.WithExecutionProfile("local", "cohort")
	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	access = access.WithRBACMode(domain.RBACEnforce)
	password := "trusted-task6-unit-fixture-password"
	account, e := access.Bootstrap(context.Background(), domain.AccountInput{Login: "model.operator", Name: "Synthetic operator", Scope: domain.AccessScope{Funds: []string{"operational", "presentation"}}, Password: &password})
	if e != nil {
		t.Fatal(e)
	}
	for _, permission := range domain.PermissionCatalog() {
		if _, e = pool.Exec(setup, `INSERT INTO auth_role_permission SELECT role_id,$2 FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, account.ID, string(permission.Key)); e != nil {
			t.Fatal(e)
		}
	}
	_, token, e := access.Login(context.Background(), account.Login, password, "fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer access.Logout(context.Background(), token)
	fresh := func(ctx context.Context) (context.Context, error) {
		actor, e := access.Identify(ctx, token)
		if e != nil {
			return nil, e
		}
		digest := sha256.Sum256([]byte(token))
		return domain.WithUASessionDigest(domain.WithRBACMode(domain.WithPrincipal(ctx, actor), domain.RBACEnforce), hex.EncodeToString(digest[:])), nil
	}
	started := time.Now()
	phase := func(name string) { t.Logf("phase=%s elapsed=%s", name, time.Since(started)) }
	ctx, e := fresh(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	// Honest fast fixture setup: only one active well is scored. All other current
	// wells are explicitly inactive, with no model result or synthetic risk.
	if _, e = pool.Exec(setup, `UPDATE well SET active=false WHERE id<>70001`); e != nil {
		t.Fatal(e)
	}
	scope, e := service.NewFundScope(ctx, r, "stand-fleet-v1")
	if e != nil {
		t.Fatal(e)
	}
	cohort, wells, e := scope.Members(ctx)
	if e != nil {
		t.Fatal(e)
	}
	h := "sha256:" + strings.Repeat("a", 64)
	pin := domain.ExecutionPin{Version: "upload_pin_v1", ModelName: "trusted-fixture", BundleSHA256: h, ContextVersion: "legacy_v1", DecisionRule: &domain.DecisionRule{ContextVersion: "legacy_v1", PolicyID: "fixture", RuleSHA256: h, Watch: &domain.ThresholdRule{Scale: "probability", Comparison: ">", Threshold: .5}}, FeatureRecipeSHA256: h, FeatureSchemaSHA256: h, SourceManifestSHA256: h, RuntimeManifestSHA256: h}
	m := domain.StandSeedCaptureManifest{Version: 1, TargetID: b.TargetID, PlanSHA256: b.PlanSHA256, CohortSHA256: cohort.ManifestSHA256, RecipeSHA256: b.RecipeSHA256, Pin: pin, Start: b.T0.Add(-60 * 24 * time.Hour), End: b.T0}
	archiveDirectory := filepath.Join(t.TempDir(), "inputs")
	archive, e := bootstrap.OpenStandCaptureArchive(archiveDirectory)
	if e != nil {
		t.Fatal(e)
	}
	var active domain.StandSeedModelMember
	for _, w := range wells {
		entry := domain.StandSeedModelMember{Well: w, Start: m.Start, End: m.End, RequestID: uuid.NewString(), Status: "inactive", Reason: "inactive"}
		if w.ID == 70001 {
			active = entry
		} else {
			cp := domain.StandSeedModelCheckpoint{RequestID: entry.RequestID, Outcome: domain.CohortOutcome{AppWellID: w.ID, Metadata: w, Status: "inactive", ReasonCode: "inactive"}}
			receipt, _ := json.Marshal(cp)
			hash, _ := domain.StandSeedRequestCommitment(domain.StandSeedRequest{RequestID: cp.RequestID, Body: receipt})
			if _, e = pool.Exec(setup, `INSERT INTO stand_seed_model_checkpoint(target_id,well_id,request_id,input_sha256,receipt) VALUES($1,$2,$3,$4,$5)`, b.TargetID, w.ID, cp.RequestID, hash, receipt); e != nil {
				t.Fatal(e)
			}
		}
		m.Members = append(m.Members, entry)
	}
	phase("canonical1100_inactive_fixture_setup")
	holdID := uuid.NewString()
	if e = r.BeginStandSeedInputHold(ctx, b.TargetID, holdID, active.Well.ID, m.Start, m.End); e != nil {
		t.Fatal(e)
	}
	if e = r.ReleaseStandSeedInputHold(ctx, b.TargetID, holdID, h); e == nil {
		t.Fatal("migration30 premature hold release allowed")
	}
	if e = r.InstallStandSeedCaptureGuard(ctx); e != nil {
		t.Fatal(e)
	}
	if e = r.ReleaseStandSeedInputHold(ctx, b.TargetID, holdID, h); e == nil {
		t.Fatal("installer allowed missing capture receipt")
	}
	values := map[string]*float64{}
	zero := 0.
	for _, key := range domain.StandSeedChannels() {
		values[key] = &zero
	}
	valuesJSON, _ := json.Marshal(values)
	actualHash, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, 70001, m.Start, values, "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(setup, `INSERT INTO telemetry_measurement(well_id,measured_at,values,source_id,stand_seed_target_id,stand_seed_recipe_sha256,stand_seed_content_sha256) VALUES('pulse:70001',$1,$2,$3,$4,$5,$6)`, m.Start, valuesJSON, b.SourceID, b.TargetID, b.RecipeSHA256, actualHash); e != nil {
		t.Fatal(e)
	}
	actual, e := r.StandSeedCapturedTelemetry(ctx, b.TargetID, 70001, m.Start, m.End)
	if e != nil || len(actual.Points) != 1 {
		t.Fatal("actual operational capture", e)
	}
	var raw bytes.Buffer
	if e = service.WriteStandSeedTelemetryCSV(&raw, actual); e != nil {
		t.Fatal(e)
	}
	active.RawSHA256 = strings.TrimPrefix(domain.FileSHA256(raw.Bytes()), "sha256:")
	active.Input = domain.PinnedInputIdentity{SourceKind: "cohort_snapshot", InputSnapshotID: strings.ReplaceAll(active.RequestID, "-", ""), CanonicalSHA256: domain.FileSHA256(raw.Bytes()), FingerprintSHA256: domain.FileSHA256(raw.Bytes()), CanonicalBytes: int64(raw.Len())}
	active.Bounds = domain.TelemetryBounds{Start: &m.Start, End: &m.Start}
	active.Watermark = &m.Start
	active.Rows = 1
	active.Resolution = "captured"
	active.Status = "captured"
	active.Reason = "operational_capture"
	active.GzipSHA256, e = archive.Store(raw.Bytes())
	if e != nil {
		t.Fatal(e)
	}
	active.RawGzipSHA256 = active.GzipSHA256
	original := active
	original.Input = domain.PinnedInputIdentity{}
	original.RawSHA256 = ""
	original.RawGzipSHA256 = ""
	original.GzipSHA256 = ""
	original.Status = ""
	original.Reason = ""
	original.Rows = 0
	original.Resolution = ""
	body, _ := json.Marshal(original)
	request := domain.StandSeedRequest{RequestID: holdID, Body: body}
	commitment, _ := domain.StandSeedRequestCommitment(request)
	op, e := r.BeginStandSeedOperation(ctx, b.TargetID, "model-capture/70001", request, commitment)
	if e != nil {
		t.Fatal(e)
	}
	receipt, _ := json.Marshal(active)
	if e = r.CompleteStandSeedOperation(ctx, op, domain.StandSeedReceipt{ReceiptID: holdID, Payload: receipt}); e != nil {
		t.Fatal(e)
	}
	if e = r.ReleaseStandSeedInputHold(ctx, b.TargetID, holdID, active.Input.CanonicalSHA256); e != nil {
		t.Fatal(e)
	}
	if e = r.ReleaseStandSeedInputHold(ctx, b.TargetID, holdID, active.Input.CanonicalSHA256); e != nil {
		t.Fatal("hold replay", e)
	}
	for i := range m.Members {
		if m.Members[i].Well.ID == active.Well.ID {
			m.Members[i] = active
		}
	}
	phase("actual_hold_capture_archive_release")
	scorer := &standFixturePinnedScorer{}
	checks := service.NewChecks(r, nil).WithScope(scope)
	report, e := service.ScoreStandSeedBatch(ctx, m, 25, r, archive, checks, scorer, fresh)
	if e != nil || report.Completed != 1100 || scorer.calls != 1 {
		t.Fatal("saved real checks pipeline", report, e, scorer.calls)
	}
	if _, e = service.ScoreStandSeedBatch(ctx, m, 25, r, archive, checks, scorer, fresh); e != nil || scorer.calls != 1 {
		t.Fatal("checkpoint replay called ML", e)
	}
	phase("actual_check_checkpoint_resume")
	snapshot, e := service.AssembleStandSeedSnapshot(ctx, m, r, archive, fresh)
	if e != nil {
		t.Fatal(e)
	}
	phase("assembled1100_saved_outcomes")
	plan := standDomainFixturePlan(t)
	snapshotID := strings.ReplaceAll(service.DevOperationID(domain.DevSeedPlan{Fingerprint: plan.Fingerprint}, "model-publication"), "-", "")
	snapshot.SnapshotID = &snapshotID
	desired, _ := json.Marshal(snapshot)
	desiredSHA := sha256.Sum256(desired)
	publication := domain.StandSeedPublicationAttempt{SnapshotSHA256: hex.EncodeToString(desiredSHA[:]), Attempt: 1}
	begin := func(key string, body any) domain.StandSeedOperation {
		raw, e := json.Marshal(body)
		if e != nil {
			t.Fatal(e)
		}
		request := domain.StandSeedRequest{RequestID: service.DevOperationID(domain.DevSeedPlan{Fingerprint: plan.Fingerprint}, key), Body: raw}
		commitment, e := domain.StandSeedRequestCommitment(request)
		if e != nil {
			t.Fatal(e)
		}
		op, e := r.BeginStandSeedOperation(ctx, b.TargetID, key, request, commitment)
		if e != nil {
			t.Fatal(e)
		}
		return op
	}
	parentAdmission := begin("model-publication/1", publication)
	childAdmission := begin("model-admission/1", domain.StandSeedRunAdmission{Publication: publication, PublicationRequestID: parentAdmission.Request.RequestID, ActorAccountID: account.ID})

	cfg := pool.Config()
	cfg.MaxConns = 3
	limited, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer limited.Close()
	bounded := postgres.New(limited).WithExecutionProfile("local", "cohort")
	publish, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	e = bounded.WithDevSeedLock(publish, func() error {
		held, ok, e := bounded.Reserve(publish)
		if e != nil || !ok {
			t.Fatal(e)
		}
		defer held.Close()
		admission := held.(service.RunAdmissionLease)
		owned := held.(service.StandSeedRunAdmission)
		if _, e = pool.Exec(setup, `CREATE FUNCTION fixture_reject_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF OLD.operation_key='model-admission/1' AND NEW.state='completed' THEN RAISE EXCEPTION 'fixture admission receipt failure';END IF;RETURN NEW;END $$; CREATE TRIGGER zz_fixture_reject_admission BEFORE UPDATE ON stand_seed_operation FOR EACH ROW EXECUTE FUNCTION fixture_reject_admission()`); e != nil {
			t.Fatal(e)
		}
		if _, e = owned.EnqueueStandSeed(publish, childAdmission, "stand-fleet-v1"); e == nil {
			t.Fatal("receipt write failure committed run")
		}
		var runs int
		if e = limited.QueryRow(publish, `SELECT count(*) FROM ml_run`).Scan(&runs); e != nil || runs != 0 {
			t.Fatal("Enqueue receipt rollback leaked run", runs, e)
		}
		pending, found, e := bounded.ReadStandSeedOperation(publish, b.TargetID, childAdmission.Key)
		if e != nil || !found || pending.State != "pending" || pending.Receipt != nil {
			t.Fatal("failed admission produced receipt", e)
		}
		if _, e = pool.Exec(setup, `DROP TRIGGER zz_fixture_reject_admission ON stand_seed_operation;DROP FUNCTION fixture_reject_admission()`); e != nil {
			t.Fatal(e)
		}
		run, e := owned.EnqueueStandSeed(publish, childAdmission, "stand-fleet-v1")
		if e != nil {
			t.Fatal(e)
		}
		repeated, e := owned.EnqueueStandSeed(publish, childAdmission, "stand-fleet-v1")
		if e != nil || repeated != run {
			t.Fatal("original atomic admission mapping not reused", e)
		}
		if e = admission.StartQueued(publish, run); e != nil {
			t.Fatal(e)
		}
		snapshot.RunID = &run
		incomplete := snapshot
		incomplete.Outcomes = incomplete.Outcomes[:1099]
		publisher := held.(service.CohortRunLease)
		if e = publisher.PersistCohort(publish, run, incomplete); e == nil {
			t.Fatal("partial publication accepted")
		}
		var alerts int
		_ = limited.QueryRow(publish, `SELECT count(*) FROM ml_alert WHERE run_id=$1`, run).Scan(&alerts)
		if alerts != 0 {
			t.Fatal("partial publication leaked alerts")
		}
		if e = held.Fail(publish, run, "fixture_partial_publication_rejected"); e != nil {
			t.Fatal(e)
		}

		return nil
	})
	if e != nil {
		t.Fatal("outer target lock + Reserve + saved readback", e)
	}
	// Exercise the REAL production operator constructor and outer target lock.
	// Reverting its model-only pool3 to2 makes this bounded publication time out.
	private := t.TempDir()
	writePrivate := func(name string, value any) string {
		raw, e := json.Marshal(value)
		if e != nil {
			t.Fatal(e)
		}
		path := filepath.Join(private, name)
		if e = os.WriteFile(path, raw, 0600); e != nil {
			t.Fatal(e)
		}
		return path
	}
	sourcePins := map[string]string{}
	for _, name := range []string{"stand_seed.py", "dev_live.py", "stand_seed_input.py", "stand_dataset.py", "stand_captured_input.py"} {
		sourcePins[name] = strings.Repeat("e", 64)
	}
	m.PreparationSources = sourcePins
	pinPath := writePrivate("pin.json", pin)
	pinBytes, e := os.ReadFile(pinPath)
	if e != nil {
		t.Fatal(e)
	}
	pinDigest := sha256.Sum256(pinBytes)
	sourcesPath := writePrivate("sources.json", sourcePins)
	credentials := writePrivate("operator.json", domain.DevCredential{Login: account.Login, Password: password})
	executable, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	binary, e := os.Open(executable)
	if e != nil {
		t.Fatal(e)
	}
	binarySHA := sha256.New()
	if _, e = io.Copy(binarySHA, binary); e != nil {
		t.Fatal(e)
	}
	_ = binary.Close()
	proof := bootstrap.StandSeedExternalEvidence{SchemaVersion: 1, TargetID: b.TargetID, ObservedAt: time.Now().UTC(), OperatorExecutableSHA256: hex.EncodeToString(binarySHA.Sum(nil)), RuntimeSHA256: strings.Repeat("e", 64), SourceSHA256: strings.Repeat("e", 64), CapabilitiesSHA256: strings.Repeat("e", 64), ModelSHA256: strings.Repeat("e", 64), CohortVersion: "stand-fleet-v1", RetainedActorIDs: []int64{account.ID}}
	proofPath := writePrivate("runtime.json", proof)
	body, e = json.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	request = domain.StandSeedRequest{RequestID: uuid.NewString(), Body: body}
	commitment, _ = domain.StandSeedRequestCommitment(request)
	manifestOp, e := r.BeginStandSeedOperation(ctx, b.TargetID, "model/manifest", request, commitment)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.CompleteStandSeedOperation(ctx, manifestOp, domain.StandSeedReceipt{ReceiptID: request.RequestID, Payload: body}); e != nil {
		t.Fatal(e)
	}
	operator, e := bootstrap.OpenStandSeedOperator(ctx, standDomainFixturePlan(t), bootstrap.StandSeedOperatorOptions{DatabaseURL: os.Getenv("TEST_DATABASE_URL"), TargetID: b.TargetID, RuntimeEvidencePath: proofPath, OperatorCredentialsPath: credentials, Application: config.Config{}, Model: bootstrap.StandSeedModelOptions{Stage: "publish", BatchSize: 25, ArchiveDirectory: archiveDirectory, ExecutionPinPath: pinPath, ExecutionPinSHA256: hex.EncodeToString(pinDigest[:]), PreparationSourcesPath: sourcesPath}})
	if e != nil {
		t.Fatal(e)
	}
	defer operator.Close()
	if _, e = operator.ObserveStandSeed(ctx); e != nil {
		t.Fatal(e)
	}
	for attempt := 0; attempt < 2; attempt++ {
		bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
		report, e := operator.ExecuteStandSeedPhase(bounded, "apply", "model", standDomainFixturePlan(t))
		cancel()
		if e != nil || !report.Completed || report.Status != "published_1100_actual_outcomes" {
			t.Fatal("real operator targetlock/Reserve/readback", report, e)
		}
	}
	boundedVerify, cancelVerify := context.WithTimeout(ctx, 15*time.Second)
	verified, verifyErr := operator.ExecuteStandSeedPhase(boundedVerify, "verify", "model", standDomainFixturePlan(t))
	cancelVerify()
	if verifyErr != nil || !verified.Completed || verified.Status != "phase_verified" {
		t.Fatal("current saved model verification", verified, verifyErr)
	}
	var successful, actualAlerts int
	if e = pool.QueryRow(ctx, `SELECT count(*) FROM ml_run WHERE status='done'`).Scan(&successful); e != nil {
		t.Fatal(e)
	}
	if e = pool.QueryRow(ctx, `SELECT count(*) FROM ml_alert`).Scan(&actualAlerts); e != nil {
		t.Fatal(e)
	}
	var failed int
	if e = pool.QueryRow(ctx, `SELECT count(*) FROM ml_run WHERE status='error'`).Scan(&failed); e != nil {
		t.Fatal(e)
	}
	if successful != 1 || actualAlerts != 1 || failed != 1 {
		t.Fatal("publication replay duplicated completed run/alert", successful, actualAlerts, failed)
	}
	if _, e = pool.Exec(setup, `DELETE FROM auth_role_permission WHERE permission_key='checks.run' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1)`, account.ID); e != nil {
		t.Fatal(e)
	}
	if _, _, e = r.StandSeedModelCheckpoint(ctx, b.TargetID, 70001); e == nil {
		t.Fatal("stale principal bypassed current revoked permissions")
	}
	phase("atomic_actual_alert_and_revoked_read")
	if scorer.calls != 1 {
		t.Fatal("publication computed again")
	}
}
