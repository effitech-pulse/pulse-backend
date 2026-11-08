package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/grpcml"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StandSeedModelOptions supplies explicit private immutable runtime artifacts.
// Data preparation executes the installed official module, never a shell command.
type StandSeedModelOptions struct {
	Stage                  string
	BatchSize              int
	ArchiveDirectory       string
	ExecutionPinPath       string
	ExecutionPinSHA256     string
	PreparationPython      string
	PreparationSourcesPath string
	InstallCaptureGuard    bool
	OwnerDatabaseURL       string
}

func (s *StandSeedOperator) modelContext(ctx context.Context) (context.Context, error) {
	actor, e := s.actor(ctx)
	if e != nil {
		return nil, e
	}
	if s.evidence.CohortVersion != "stand-fleet-v1" {
		return nil, fmt.Errorf("stand-fleet-v1 current authority required")
	}
	return actor, nil
}
func (s *StandSeedOperator) modelPin() (domain.ExecutionPin, map[string]string, error) {
	var pin domain.ExecutionPin
	var sources map[string]string
	o := s.options.Model
	raw, e := readStandPrivate(o.ExecutionPinPath, 64<<10)
	if e != nil {
		return pin, nil, e
	}
	if !standDigest(o.ExecutionPinSHA256) || standBytesSHA(raw) != o.ExecutionPinSHA256 {
		return pin, nil, fmt.Errorf("exact private execution pin mismatch")
	}
	if e = decodeStandJSON(raw, &pin); e != nil || pin.Validate() != nil {
		return pin, nil, fmt.Errorf("invalid actual execution pin")
	}
	raw, e = readStandPrivate(o.PreparationSourcesPath, 64<<10)
	if e != nil {
		return pin, nil, e
	}
	if e = decodeStandJSON(raw, &sources); e != nil || len(sources) != 5 {
		return pin, nil, fmt.Errorf("five exact Data preparation source pins required")
	}
	for _, name := range []string{"stand_seed.py", "dev_live.py", "stand_seed_input.py", "stand_dataset.py", "stand_captured_input.py"} {
		if !standDigest(sources[name]) {
			return pin, nil, fmt.Errorf("Data preparation source pin missing")
		}
	}
	return pin, sources, nil
}
func (s *StandSeedOperator) modelOperation(ctx context.Context, key string, body any) (domain.StandSeedOperation, error) {
	raw, e := json.Marshal(body)
	if e != nil {
		return domain.StandSeedOperation{}, e
	}
	request := domain.StandSeedRequest{RequestID: service.DevOperationID(domain.DevSeedPlan{Fingerprint: s.plan.Fingerprint}, key), Body: raw}
	commitment, e := domain.StandSeedRequestCommitment(request)
	if e != nil {
		return domain.StandSeedOperation{}, e
	}
	return s.repository.BeginStandSeedOperation(ctx, s.options.TargetID, key, request, commitment)
}
func (s *StandSeedOperator) modelManifest(ctx context.Context) (domain.StandSeedCaptureManifest, error) {
	var m domain.StandSeedCaptureManifest
	op, found, e := s.repository.ReadStandSeedOperation(ctx, s.options.TargetID, "model/manifest")
	if e != nil {
		return m, e
	}
	if !found || op.State != "completed" || op.Receipt == nil {
		return m, fmt.Errorf("complete immutable capture manifest required")
	}
	if e = json.Unmarshal(op.Receipt.Payload, &m); e != nil {
		return m, e
	}
	pin, sources, e := s.modelPin()
	if e != nil {
		return m, e
	}
	if m.Version != 1 || m.TargetID != s.options.TargetID || m.PlanSHA256 != s.plan.Fingerprint || !reflect.DeepEqual(m.Pin, pin) || !reflect.DeepEqual(m.PreparationSources, sources) || !m.End.Equal(s.plan.Config.T0) || m.End.Sub(m.Start) != 60*24*time.Hour || len(m.Members) != 1100 {
		return m, fmt.Errorf("capture manifest identity changed")
	}
	scope, e := service.NewFundScope(ctx, s.repository, "stand-fleet-v1")
	if e != nil {
		return m, e
	}
	cohort, wells, e := scope.Members(ctx)
	if e != nil {
		return m, e
	}
	if cohort.ManifestSHA256 != m.CohortSHA256 || len(wells) != 1100 {
		return m, fmt.Errorf("current aggregate binding changed")
	}
	ids := map[int64]bool{}
	for _, w := range wells {
		ids[w.ID] = true
	}
	for _, entry := range m.Members {
		if !ids[entry.Well.ID] {
			return m, fmt.Errorf("captured member binding changed")
		}
		delete(ids, entry.Well.ID)
	}
	return m, nil
}

// CaptureStandSeedInputs freezes one actual operational well at a time. A
// completed member operation is read before source access on every resume.
func (s *StandSeedOperator) CaptureStandSeedInputs(ctx context.Context) (domain.StandSeedCaptureManifest, error) {
	var m domain.StandSeedCaptureManifest
	actor, e := s.modelContext(ctx)
	if e != nil {
		return m, e
	}
	pin, sources, e := s.modelPin()
	if e != nil {
		return m, e
	}
	archive, e := OpenStandCaptureArchive(s.options.Model.ArchiveDirectory)
	if e != nil {
		return m, e
	}
	existing, found, e := s.repository.ReadStandSeedOperation(actor, s.options.TargetID, "model/manifest")
	if e != nil {
		return m, e
	}
	if found && existing.State == "completed" {
		return s.modelManifest(actor)
	}
	if found {
		if e = json.Unmarshal(existing.Request.Body, &m); e != nil {
			return m, e
		}
		if m.PlanSHA256 != s.plan.Fingerprint || !reflect.DeepEqual(m.Pin, pin) || !reflect.DeepEqual(m.PreparationSources, sources) {
			return m, fmt.Errorf("pending capture identity conflict")
		}
	} else {
		scope, e := service.NewFundScope(actor, s.repository, "stand-fleet-v1")
		if e != nil {
			return m, e
		}
		cohort, wells, e := scope.Members(actor)
		if e != nil {
			return m, e
		}
		if len(wells) != 1100 {
			return m, fmt.Errorf("exact1100 required")
		}
		recipe, e := OpenStandRecipeExport(s.options.RecipeDirectory, s.options.RecipeManifestSHA256, s.plan)
		if e != nil {
			return m, e
		}
		m = domain.StandSeedCaptureManifest{Version: 1, TargetID: s.options.TargetID, PlanSHA256: s.plan.Fingerprint, CohortSHA256: cohort.ManifestSHA256, RecipeSHA256: recipe.manifest.RecipeSHA256, PreparationSources: sources, Pin: pin, Start: s.plan.Config.T0.Add(-60 * 24 * time.Hour), End: s.plan.Config.T0}
		for _, w := range wells {
			key := "model-check/" + strconv.FormatInt(w.ID, 10)
			m.Members = append(m.Members, domain.StandSeedModelMember{Well: w, Start: m.Start, End: m.End, RequestID: service.DevOperationID(domain.DevSeedPlan{Fingerprint: s.plan.Fingerprint}, key)})
		}
		existing, e = s.modelOperation(actor, "model/manifest", m)
		if e != nil {
			return m, e
		}
	}
	if s.options.Model.InstallCaptureGuard {
		if e = s.installModelCaptureGuard(actor); e != nil {
			return m, e
		}
	}
	for i, entry := range m.Members {
		actor, e = s.modelContext(ctx)
		if e != nil {
			return m, e
		}
		key := "model-capture/" + strconv.FormatInt(entry.Well.ID, 10)
		op, e := s.modelOperation(actor, key, entry)
		if e != nil {
			return m, e
		}
		if op.State == "completed" {
			if op.Receipt == nil || json.Unmarshal(op.Receipt.Payload, &m.Members[i]) != nil {
				return m, fmt.Errorf("invalid completed capture receipt")
			}
			if m.Members[i].Status == "captured" {
				if _, e = archive.LoadStandSeedModelInput(actor, m.Members[i]); e != nil {
					return m, e
				}
				if m.Members[i].RawSHA256 != "" {
					if _, digest, readErr := archive.read("sha256:"+m.Members[i].RawSHA256, 0); readErr != nil || digest != m.Members[i].RawGzipSHA256 {
						e = fmt.Errorf("raw archive digest mismatch")
						return m, e
					}
				}
				if s.isNewModelWell(entry.Well) {
					if e = s.repository.ReleaseStandSeedInputHold(actor, s.options.TargetID, op.Request.RequestID, m.Members[i].Input.CanonicalSHA256); e != nil {
						return m, e
					}
				}
			}
			continue
		}
		entry, e = s.captureModelWell(actor, archive, op, entry, m)
		if e != nil {
			return m, e
		}
		raw, e := json.Marshal(entry)
		if e != nil {
			return m, e
		}
		receipt := domain.StandSeedReceipt{ReceiptID: op.Request.RequestID, Payload: raw}
		if e = s.repository.CompleteStandSeedOperation(actor, op, receipt); e != nil {
			return m, e
		}
		if entry.Status == "captured" && s.isNewModelWell(entry.Well) {
			if e = s.repository.ReleaseStandSeedInputHold(actor, s.options.TargetID, op.Request.RequestID, entry.Input.CanonicalSHA256); e != nil {
				return m, e
			}
		}
		m.Members[i] = entry
	}
	raw, e := json.Marshal(m)
	if e != nil {
		return m, e
	}
	if e = s.repository.CompleteStandSeedOperation(actor, existing, domain.StandSeedReceipt{ReceiptID: existing.Request.RequestID, Payload: raw}); e != nil {
		return m, e
	}
	return s.modelManifest(actor)
}
func (s *StandSeedOperator) isNewModelWell(w domain.Well) bool {
	return w.UnitekID != nil && *w.UnitekID <= -920000 && *w.UnitekID > -921000
}
func (s *StandSeedOperator) captureModelWell(ctx context.Context, archive *StandCaptureArchive, op domain.StandSeedOperation, entry domain.StandSeedModelMember, m domain.StandSeedCaptureManifest) (domain.StandSeedModelMember, error) {
	if entry.Well.ArchivedAt != nil {
		entry.Status = "archived"
		entry.Reason = "archived"
		return entry, nil
	}
	if !entry.Well.Active {
		entry.Status = "inactive"
		entry.Reason = "inactive"
		return entry, nil
	}
	scope, e := service.NewFundScope(ctx, s.repository, "stand-fleet-v1")
	if e != nil {
		return entry, e
	}
	var data domain.TelemetryResult
	if s.isNewModelWell(entry.Well) {
		number := fmt.Sprintf("SKW-%04d", int(-920000-*entry.Well.UnitekID)+1)
		own, e := s.repository.StandSeedOwnedObject(ctx, s.options.TargetID, "well", number)
		if e != nil || own.ObjectID != entry.Well.ID {
			return entry, fmt.Errorf("actual new-well ownership conflict")
		}
		if e = s.repository.BeginStandSeedInputHold(ctx, s.options.TargetID, op.Request.RequestID, entry.Well.ID, m.Start, m.End); e != nil {
			return entry, e
		}
		data, e = s.repository.StandSeedCapturedTelemetry(ctx, s.options.TargetID, entry.Well.ID, m.Start, m.End)
	} else {
		integrations := service.NewIntegrations(s.repository, nil, nil).WithScope(scope)
		data, e = integrations.ReadApp(ctx, entry.Well, m.Start, m.End)
	}
	if e != nil {
		return entry, e
	}
	if data.Truncated {
		return entry, fmt.Errorf("truncated operational capture")
	}
	if len(data.Points) == 0 {
		entry.Status = "insufficient"
		entry.Reason = "insufficient_telemetry"
		return entry, nil
	}
	var buffer bytes.Buffer
	if e = service.WriteStandSeedTelemetryCSV(&standModelLimitedWriter{writer: &buffer, remaining: standCaptureMaxBytes}, data); e != nil {
		return entry, e
	}
	raw := buffer.Bytes()
	entry.RawSHA256 = standBytesSHA(raw)
	entry.RawGzipSHA256, e = archive.Store(raw)
	if e != nil {
		return entry, e
	}
	prepared := raw
	if s.isNewModelWell(entry.Well) {
		ordinal := int(-920000 - *entry.Well.UnitekID)
		var preparation string
		prepared, preparation, e = s.prepareActualModelCSV(ctx, ordinal, raw, m)
		if e != nil {
			return entry, e
		}
		entry.PreparationSHA256 = preparation
	}
	entry.Input = domain.PinnedInputIdentity{InputSnapshotID: strings.ReplaceAll(entry.RequestID, "-", ""), SourceKind: "cohort_snapshot", CanonicalSHA256: domain.FileSHA256(prepared), CanonicalBytes: int64(len(prepared)), FingerprintSHA256: domain.FileSHA256(raw)}
	entry.GzipSHA256, e = archive.Store(prepared)
	if e != nil {
		return entry, e
	}
	entry.Rows = len(data.Points)
	first, last := data.Points[0].Timestamp.UTC(), data.Points[len(data.Points)-1].Timestamp.UTC()
	entry.Bounds = domain.TelemetryBounds{Start: &first, End: &last}
	entry.Watermark = &last
	entry.Resolution = data.Resolution
	if entry.Resolution == "" {
		entry.Resolution = "captured"
	}
	if _, e = archive.LoadStandSeedModelInput(ctx, entry); e != nil {
		return entry, e
	}
	entry.Status = "captured"
	entry.Reason = "operational_capture"
	return entry, nil
}

type standPreparedManifest struct {
	SchemaVersion     int               `json:"schema_version"`
	Ordinal           int               `json:"ordinal"`
	Number            string            `json:"number"`
	Start             time.Time         `json:"start"`
	End               time.Time         `json:"end"`
	RecipeSHA256      string            `json:"recipe_sha256"`
	Raw19SHA256       string            `json:"raw19_sha256"`
	PreparedSHA256    string            `json:"prepared_sha256"`
	PreparedBytes     int64             `json:"prepared_bytes"`
	PointsCount       int               `json:"points_count"`
	Preparation       string            `json:"preparation"`
	PreparationSHA256 string            `json:"preparation_sha256"`
	SourceFiles       map[string]string `json:"source_files"`
}

func (s *StandSeedOperator) prepareActualModelCSV(ctx context.Context, ordinal int, raw []byte, m domain.StandSeedCaptureManifest) ([]byte, string, error) {
	o := s.options.Model
	if !filepath.IsAbs(o.PreparationPython) {
		return nil, "", fmt.Errorf("absolute trusted Data Python required")
	}
	temp, e := os.MkdirTemp(filepath.Dir(o.ArchiveDirectory), ".stand-prepare-")
	if e != nil {
		return nil, "", e
	}
	defer os.RemoveAll(temp)
	config, e := json.Marshal(s.plan.Config)
	if e != nil {
		return nil, "", e
	}
	for name, content := range map[string][]byte{"config.json": config, "raw19.csv": raw} {
		file, e := os.OpenFile(filepath.Join(temp, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return nil, "", e
		}
		_, e = file.Write(content)
		if e == nil {
			e = file.Sync()
		}
		closeErr := file.Close()
		if e != nil {
			return nil, "", e
		}
		if closeErr != nil {
			return nil, "", closeErr
		}
	}
	cmd := exec.CommandContext(ctx, o.PreparationPython, "-m", "scripts.prepare_stand_captured_input", "--config", filepath.Join(temp, "config.json"), "--ordinal", strconv.Itoa(ordinal), "--raw19", filepath.Join(temp, "raw19.csv"), "--output", filepath.Join(temp, "output"))
	// A fixed safe code is returned; raw Python exceptions/inputs never reach logs.
	if e = cmd.Run(); e != nil {
		return nil, "", fmt.Errorf("actual captured input preparation failed")
	}
	metadata, e := readStandPrivate(filepath.Join(temp, "output", "manifest.json"), 64<<10)
	if e != nil {
		return nil, "", e
	}
	var manifest standPreparedManifest
	if e = decodeStandJSON(metadata, &manifest); e != nil {
		return nil, "", e
	}
	if manifest.SchemaVersion != 1 || manifest.Ordinal != ordinal || manifest.Number != s.plan.Members[ordinal].Number || manifest.RecipeSHA256 != m.RecipeSHA256 || !manifest.Start.Equal(m.Start) || !manifest.End.Equal(m.End) || manifest.Raw19SHA256 != standBytesSHA(raw) || !reflect.DeepEqual(manifest.SourceFiles, m.PreparationSources) || manifest.Preparation != "stand-derived-power-v1" || !standDigest(manifest.PreparationSHA256) || manifest.PreparedBytes <= 0 || manifest.PreparedBytes > standCaptureMaxBytes {
		return nil, "", fmt.Errorf("actual preparation identity conflict")
	}
	prepared, e := readStandPrivate(filepath.Join(temp, "output", "prepared.csv"), standCaptureMaxBytes)
	if e != nil {
		return nil, "", e
	}
	if manifest.PreparedSHA256 != standBytesSHA(prepared) || manifest.PreparedBytes != int64(len(prepared)) {
		return nil, "", fmt.Errorf("prepared artifact mismatch")
	}
	return prepared, manifest.PreparationSHA256, nil
}

func (s *StandSeedOperator) ScoreStandSeedBatch(ctx context.Context) (domain.StandSeedModelReport, error) {
	actor, e := s.modelContext(ctx)
	if e != nil {
		return domain.StandSeedModelReport{}, e
	}
	m, e := s.modelManifest(actor)
	if e != nil {
		return domain.StandSeedModelReport{}, e
	}
	archive, e := OpenStandCaptureArchive(s.options.Model.ArchiveDirectory)
	if e != nil {
		return domain.StandSeedModelReport{}, e
	}
	scope, e := service.NewFundScope(actor, s.repository, "stand-fleet-v1")
	if e != nil {
		return domain.StandSeedModelReport{}, e
	}
	client, e := grpcml.New(s.options.Application)
	if e != nil {
		return domain.StandSeedModelReport{}, e
	}
	defer client.Close()
	checks := service.NewChecks(s.repository, nil).WithScope(scope)
	return service.ScoreStandSeedBatch(actor, m, s.options.Model.BatchSize, s.repository, archive, checks, client, s.modelContext)
}

// PublishStandSeedSnapshot assembles only saved actual checks and uses the normal
// Reserve/Enqueue/StartQueued/PersistCohort transaction. No model call is made.
func (s *StandSeedOperator) PublishStandSeedSnapshot(ctx context.Context) (domain.CohortSnapshot, error) {
	actor, e := s.modelContext(ctx)
	if e != nil {
		return domain.CohortSnapshot{}, e
	}
	m, e := s.modelManifest(actor)
	if e != nil {
		return domain.CohortSnapshot{}, e
	}
	archive, e := OpenStandCaptureArchive(s.options.Model.ArchiveDirectory)
	if e != nil {
		return domain.CohortSnapshot{}, e
	}
	snapshot, e := service.AssembleStandSeedSnapshot(actor, m, s.repository, archive, s.modelContext)
	if e != nil {
		return snapshot, e
	}
	held, acquired, e := s.repository.Reserve(actor)
	if e != nil {
		return snapshot, e
	}
	if !acquired {
		return snapshot, fmt.Errorf("model publication busy")
	}
	defer held.Close()
	admission, ok := held.(service.RunAdmissionLease)
	if !ok {
		return snapshot, fmt.Errorf("run admission unavailable")
	}
	ownedAdmission, ok := held.(service.StandSeedRunAdmission)
	if !ok {
		return snapshot, fmt.Errorf("atomic stand admission unavailable")
	}
	publisher, ok := held.(service.CohortRunLease)
	if !ok {
		return snapshot, fmt.Errorf("cohort publisher unavailable")
	}
	snapshotID := strings.ReplaceAll(service.DevOperationID(domain.DevSeedPlan{Fingerprint: s.plan.Fingerprint}, "model-publication"), "-", "")
	snapshot.SnapshotID = &snapshotID
	commitmentRaw, e := json.Marshal(snapshot)
	if e != nil {
		return snapshot, e
	}
	commitment := standBytesSHA(commitmentRaw)
	var id int64
	var status string
	var attemptOp domain.StandSeedOperation
	previousFailed := int64(0)
	for attempt := 1; attempt <= 10; attempt++ {
		actor, e = s.modelContext(ctx)
		if e != nil {
			return snapshot, e
		}
		body := domain.StandSeedPublicationAttempt{SnapshotSHA256: commitment, Attempt: attempt, PreviousFailedRunID: previousFailed}
		attemptOp, e = s.modelOperation(actor, fmt.Sprintf("model-publication/%d", attempt), body)
		if e != nil {
			return snapshot, e
		}
		principal, ok := domain.CurrentPrincipal(actor)
		if !ok || principal.AccountID == nil {
			return snapshot, fmt.Errorf("personal publication actor required")
		}
		child := domain.StandSeedRunAdmission{Publication: body, PublicationRequestID: attemptOp.Request.RequestID, ActorAccountID: *principal.AccountID}
		childOp, e := s.modelOperation(actor, fmt.Sprintf("model-admission/%d", attempt), child)
		if e != nil {
			return snapshot, e
		}
		id, e = ownedAdmission.EnqueueStandSeed(actor, childOp, "stand-fleet-v1")
		if e != nil {
			return snapshot, e
		}
		status, e = s.repository.StandSeedPublicationRunState(actor, id)
		if e != nil {
			return snapshot, e
		}
		if status == "error" {
			failed, _ := json.Marshal(struct {
				RunID  int64  `json:"run_id"`
				Status string `json:"status"`
			}{id, "error"})
			if e = s.repository.CompleteStandSeedOperation(actor, attemptOp, domain.StandSeedReceipt{ReceiptID: attemptOp.Request.RequestID, Payload: failed}); e != nil {
				return snapshot, e
			}
			previousFailed = id
			continue
		}
		if status == "done" {
			saved, e := s.repository.StandSeedPublicationSnapshot(actor, id)
			if e != nil {
				return snapshot, e
			}
			snapshot.RunID = &id
			if !reflect.DeepEqual(saved.Outcomes, snapshot.Outcomes) || saved.SnapshotID == nil || *saved.SnapshotID != snapshotID {
				return snapshot, fmt.Errorf("completed publication identity conflict")
			}
			done, _ := json.Marshal(struct {
				RunID  int64  `json:"run_id"`
				Status string `json:"status"`
			}{id, "done"})
			if e = s.repository.CompleteStandSeedOperation(actor, attemptOp, domain.StandSeedReceipt{ReceiptID: attemptOp.Request.RequestID, Payload: done}); e != nil {
				return saved, e
			}
			return saved, nil
		}
		break
	}
	if id == 0 || status == "error" {
		return snapshot, fmt.Errorf("stand publication attempt bound exceeded")
	}

	if status == "queued" {
		if e = admission.StartQueued(actor, id); e != nil {
			return snapshot, e
		}
	} else if status != "running" {
		return snapshot, fmt.Errorf("invalid original publication state")
	}
	snapshot.RunID = &id
	if e = publisher.PersistCohort(actor, id, snapshot); e != nil {
		return snapshot, e
	}
	saved, e := s.repository.StandSeedPublicationSnapshot(actor, id)
	if e != nil {
		return snapshot, e
	}
	done, _ := json.Marshal(struct {
		RunID  int64  `json:"run_id"`
		Status string `json:"status"`
	}{id, "done"})
	if e = s.repository.CompleteStandSeedOperation(actor, attemptOp, domain.StandSeedReceipt{ReceiptID: attemptOp.Request.RequestID, Payload: done}); e != nil {
		return saved, e
	}
	return saved, nil
}
func (s *StandSeedOperator) executeModelStage(ctx context.Context) (string, error) {
	switch s.options.Model.Stage {
	case "capture":
		m, e := s.CaptureStandSeedInputs(ctx)
		return fmt.Sprintf("captured_%d_members", len(m.Members)), e
	case "batch":
		r, e := s.ScoreStandSeedBatch(ctx)
		return fmt.Sprintf("model_checkpoints_%d_remaining_%d", r.Completed, r.Remaining), e
	case "publish":
		snapshot, e := s.PublishStandSeedSnapshot(ctx)
		return fmt.Sprintf("published_%d_actual_outcomes", len(snapshot.Outcomes)), e
	default:
		return "", fmt.Errorf("explicit model-stage capture|batch|publish required")
	}
}

func (s *StandSeedOperator) installModelCaptureGuard(ctx context.Context) error {
	if s.options.Model.OwnerDatabaseURL == "" {
		return fmt.Errorf("separate explicit STAND_SEED_OWNER_DATABASE_URL required for guard installation")
	}
	cfg, e := pgxpool.ParseConfig(s.options.Model.OwnerDatabaseURL)
	if e != nil {
		return fmt.Errorf("invalid owner provision DSN")
	}
	app := s.pool.Config().ConnConfig
	if cfg.ConnConfig.Host != app.Host || cfg.ConnConfig.Port != app.Port || cfg.ConnConfig.Database != app.Database || cfg.ConnConfig.User == app.User {
		return fmt.Errorf("distinct owner role on same isolated database required")
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	owner, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return fmt.Errorf("owner guard provision unavailable")
	}
	defer owner.Close()
	return postgres.New(owner).InstallStandSeedCaptureGuard(ctx)
}

type standModelLimitedWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *standModelLimitedWriter) Write(raw []byte) (int, error) {
	if int64(len(raw)) > w.remaining {
		return 0, fmt.Errorf("stand capture exceeds8MiB")
	}
	n, e := w.writer.Write(raw)
	w.remaining -= int64(n)
	return n, e
}
