package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type capturedCheckStore struct {
	CheckStore
	saved   *domain.ManualCheck
	writes  int
	saveErr error
}

func (s *capturedCheckStore) ManualCheckRequest(context.Context, int64, string) (domain.ManualCheck, error) {
	if s.saved != nil {
		return *s.saved, nil
	}
	return domain.ManualCheck{}, domain.NewError(domain.Missing, "missing")
}
func (s *capturedCheckStore) SaveManualCheck(_ context.Context, v domain.ManualCheck) (domain.ManualCheck, error) {
	s.writes++
	s.saved = &v
	return v, s.saveErr
}

type capturedCheckScorer struct{ calls int }

func (s *capturedCheckScorer) UploadCohortPinned(_ context.Context, p domain.ExecutionPin, i domain.PinnedInputIdentity, _ io.Reader) (domain.UploadResult, error) {
	s.calls++
	return domain.UploadResult{Verdict: "norm", ModelName: &p.ModelName, ModelVersion: &p.BundleSHA256, DecisionRule: p.DecisionRule, Provenance: &domain.Provenance{InputKind: "cohort_snapshot", InputSnapshotID: &i.InputSnapshotID, InputSHA256: &i.CanonicalSHA256, ContextVersion: &p.ContextVersion, FeatureRecipeSHA256: &p.FeatureRecipeSHA256, FeatureSchemaSHA256: &p.FeatureSchemaSHA256, SourceManifestSHA256: &p.SourceManifestSHA256, RuntimeManifestSHA256: &p.RuntimeManifestSHA256}}, nil
}
func TestCreateCapturedReplayAndDigestConflict(t *testing.T) {
	store := &capturedCheckStore{}
	scorer := &capturedCheckScorer{}
	checks := NewChecks(store, nil)
	end := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	start := end.Add(-60 * 24 * time.Hour)
	raw := []byte("timestamp,F_out\n2026-11-07T00:00:00Z,0\n")
	input := domain.CohortFrozenInput{Canonical: raw, Identity: domain.PinnedInputIdentity{InputSnapshotID: strings.Repeat("a", 32), SourceKind: "cohort_snapshot", CanonicalSHA256: domain.FileSHA256(raw), CanonicalBytes: int64(len(raw)), FingerprintSHA256: domain.FileSHA256(raw)}, Rows: 1, Resolution: "captured"}
	capture := domain.StandSeedCheckCapture{WellID: 1, Start: start, End: end, Input: input, Pin: testFilePin()}
	in := domain.CheckInput{RequestID: "stand_capture_request_1", Start: start, End: end}
	first, e := checks.CreateCaptured(internalFixtureContext(), domain.Well{ID: 1}, in, capture, scorer)
	if e != nil {
		t.Fatal(e)
	}
	again, e := checks.CreateCaptured(internalFixtureContext(), domain.Well{ID: 1}, in, capture, scorer)
	if e != nil || again.ID != first.ID || scorer.calls != 1 || store.writes != 1 {
		t.Fatalf("replay recomputed: %v %+v", e, again)
	}
	capture.Input.Canonical = []byte("different")
	if _, e = checks.CreateCaptured(internalFixtureContext(), domain.Well{ID: 1}, in, capture, scorer); e == nil {
		t.Fatal("changed capture accepted")
	}
	if _, e = checks.CreateCaptured(context.Background(), domain.Well{ID: 1}, in, capture, scorer); e == nil {
		t.Fatal("missing authority accepted")
	}
	if scorer.calls != 1 {
		t.Fatal("invalid/revoked input reached RPC")
	}
}

type standBatchStore struct {
	checks map[string]domain.ManualCheck
	cps    map[int64]domain.StandSeedModelCheckpoint
}

func (s *standBatchStore) StandSeedModelCheckpoint(_ context.Context, _ string, id int64) (domain.StandSeedModelCheckpoint, bool, error) {
	v, ok := s.cps[id]
	return v, ok, nil
}
func (s *standBatchStore) SaveStandSeedModelCheckpoint(_ context.Context, _ string, v domain.StandSeedModelCheckpoint) error {
	s.cps[v.Outcome.AppWellID] = v
	return nil
}
func (s *standBatchStore) ManualCheck(_ context.Context, _ int64, id string) (domain.ManualCheck, error) {
	return s.checks[id], nil
}

type forbiddenModelInput struct{ calls int }

func (s *forbiddenModelInput) LoadStandSeedModelInput(context.Context, domain.StandSeedModelMember) (domain.CohortFrozenInput, error) {
	s.calls++
	return domain.CohortFrozenInput{}, domain.NewError(domain.Unavailable, "unexpected compute")
}
func TestStandSeedBatchBoundedNoComputeResumeAndRevoked(t *testing.T) {
	m := domain.StandSeedCaptureManifest{Version: 1, TargetID: "target", Pin: testFilePin()}
	for i := 1; i <= 1100; i++ {
		m.Members = append(m.Members, domain.StandSeedModelMember{Well: domain.Well{ID: int64(i)}, RequestID: fmt.Sprintf("request_%020d", i), Status: "error", Reason: "source_unavailable"})
	}
	store := &standBatchStore{checks: map[string]domain.ManualCheck{}, cps: map[int64]domain.StandSeedModelCheckpoint{}}
	inputs := &forbiddenModelInput{}
	freshCalls := 0
	fresh := func(ctx context.Context) (context.Context, error) { freshCalls++; return ctx, nil }
	report, e := ScoreStandSeedBatch(context.Background(), m, 25, store, inputs, NewChecks(nil, nil), nil, fresh)
	if freshCalls > 26 {
		t.Fatalf("batch reauthenticates already saved/read-only members: %d", freshCalls)
	}
	if e != nil || report.Completed != 25 || report.Remaining != 1075 || report.Errors != 25 || inputs.calls != 0 {
		t.Fatalf("bounded actual errors lost: %+v %v", report, e)
	}
	report, e = ScoreStandSeedBatch(context.Background(), m, 25, store, inputs, NewChecks(nil, nil), nil, fresh)
	if e != nil || report.Completed != 50 || len(store.cps) != 50 {
		t.Fatalf("resume did not skip saved checkpoints: %+v %v", report, e)
	}
	_, e = ScoreStandSeedBatch(context.Background(), m, 25, store, inputs, NewChecks(nil, nil), nil, func(context.Context) (context.Context, error) {
		return nil, domain.NewError(domain.Forbidden, "revoked")
	})
	if e == nil || len(store.cps) != 50 {
		t.Fatal("revoked authority wrote checkpoint")
	}
}

func (s *standBatchStore) StandSeedModelProgress(context.Context, string) ([]domain.StandSeedModelProgressEntry, error) {
	var out []domain.StandSeedModelProgressEntry
	for id, cp := range s.cps {
		out = append(out, domain.StandSeedModelProgressEntry{WellID: id, RequestID: cp.RequestID, InputSHA256: cp.InputSHA256, Status: cp.Outcome.Status})
	}
	return out, nil
}

func (s *standBatchStore) StandSeedModelCheckpoints(context.Context, string) ([]domain.StandSeedModelCheckpoint, error) {
	var out []domain.StandSeedModelCheckpoint
	for _, cp := range s.cps {
		out = append(out, cp)
	}
	return out, nil
}
func TestStandSeedAssemblyUsesSingleCurrentReadAndRequiresAllOutcomes(t *testing.T) {
	m := domain.StandSeedCaptureManifest{Version: 1, TargetID: "target", Pin: testFilePin()}
	store := &standBatchStore{checks: map[string]domain.ManualCheck{}, cps: map[int64]domain.StandSeedModelCheckpoint{}}
	for i := 1; i <= 1100; i++ {
		w := domain.Well{ID: int64(i)}
		request := fmt.Sprintf("request_%020d", i)
		m.Members = append(m.Members, domain.StandSeedModelMember{Well: w, RequestID: request, Status: "inactive", Reason: "inactive"})
		store.cps[w.ID] = domain.StandSeedModelCheckpoint{RequestID: request, Outcome: domain.CohortOutcome{AppWellID: w.ID, Metadata: w, Status: "inactive", ReasonCode: "inactive"}}
	}
	calls := 0
	fresh := func(ctx context.Context) (context.Context, error) { calls++; return ctx, nil }
	snapshot, e := AssembleStandSeedSnapshot(context.Background(), m, store, &forbiddenModelInput{}, fresh)
	if e != nil || calls != 1 || snapshot.Coverage.InactiveCount != 1100 || snapshot.Coverage.ScoredCount != 0 {
		t.Fatalf("saved snapshot assembly: %v %+v currentcalls%d", e, snapshot.Coverage, calls)
	}
	delete(store.cps, 1)
	if _, e = AssembleStandSeedSnapshot(context.Background(), m, store, &forbiddenModelInput{}, fresh); e == nil {
		t.Fatal("partial saved snapshot accepted")
	}
}

func TestCreateCapturedUnknownSaveUsesOriginalReadbackWithoutSecondRPC(t *testing.T) {
	store := &capturedCheckStore{saveErr: errors.New("fixture_commit_unknown")}
	scorer := &capturedCheckScorer{}
	checks := NewChecks(store, nil)
	end := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	start := end.Add(-60 * 24 * time.Hour)
	raw := []byte("timestamp,F_out\n2026-11-07T00:00:00Z,0\n")
	input := domain.CohortFrozenInput{Canonical: raw, Identity: domain.PinnedInputIdentity{InputSnapshotID: strings.Repeat("a", 32), SourceKind: "cohort_snapshot", CanonicalSHA256: domain.FileSHA256(raw), CanonicalBytes: int64(len(raw)), FingerprintSHA256: domain.FileSHA256(raw)}, Rows: 1, Resolution: "captured"}
	capture := domain.StandSeedCheckCapture{WellID: 1, Start: start, End: end, Input: input, Pin: testFilePin()}
	in := domain.CheckInput{RequestID: "stand_capture_unknown_1", Start: start, End: end}
	if _, e := checks.CreateCaptured(internalFixtureContext(), domain.Well{ID: 1}, in, capture, scorer); e == nil {
		t.Fatal("unknown save incorrectly succeeded")
	}
	saved, e := checks.CreateCaptured(internalFixtureContext(), domain.Well{ID: 1}, in, capture, scorer)
	if e != nil || saved.ID == "" || scorer.calls != 1 || store.writes != 1 {
		t.Fatalf("unknown commit re-executed: %v calls%d writes%d", e, scorer.calls, store.writes)
	}
}
