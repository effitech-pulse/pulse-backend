package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type StandSeedModelStore interface {
	StandSeedModelProgress(context.Context, string) ([]domain.StandSeedModelProgressEntry, error)
	StandSeedModelCheckpoints(context.Context, string) ([]domain.StandSeedModelCheckpoint, error)
	StandSeedModelCheckpoint(context.Context, string, int64) (domain.StandSeedModelCheckpoint, bool, error)
	SaveStandSeedModelCheckpoint(context.Context, string, domain.StandSeedModelCheckpoint) error
	ManualCheck(context.Context, int64, string) (domain.ManualCheck, error)
}
type StandSeedModelInput interface {
	LoadStandSeedModelInput(context.Context, domain.StandSeedModelMember) (domain.CohortFrozenInput, error)
}
type StandSeedCapturedChecks interface {
	CreateCaptured(context.Context, domain.Well, domain.CheckInput, domain.StandSeedCheckCapture, CohortPinnedScorer) (domain.ManualCheck, error)
}

// ScoreStandSeedBatch runs at most25 sequential members. Durable checkpoints and
// saved manual checks are read before RPC; unknown storage outcomes stop the batch.
func ScoreStandSeedBatch(ctx context.Context, m domain.StandSeedCaptureManifest, batchSize int, store StandSeedModelStore, inputs StandSeedModelInput, checks StandSeedCapturedChecks, scorer CohortPinnedScorer, current func(context.Context) (context.Context, error)) (domain.StandSeedModelReport, error) {
	report := domain.StandSeedModelReport{ScientificStatus: "original_criterion_failed_no_retraining"}
	if batchSize < 1 || batchSize > 25 || m.Version != 1 || len(m.Members) != 1100 || m.Pin.Validate() != nil || store == nil || inputs == nil || checks == nil || current == nil {
		return report, fmt.Errorf("invalid bounded stand model batch")
	}
	actor, e := current(ctx)
	if e != nil {
		return report, e
	}
	index, e := store.StandSeedModelProgress(actor, m.TargetID)
	if e != nil {
		return report, e
	}
	expected := make(map[int64]domain.StandSeedModelMember, len(m.Members))
	for _, entry := range m.Members {
		if entry.Well.ID <= 0 || expected[entry.Well.ID].Well.ID != 0 {
			return report, fmt.Errorf("ambiguous model member")
		}
		expected[entry.Well.ID] = entry
	}
	completed := make(map[int64]bool, len(index))
	for _, v := range index {
		entry, found := expected[v.WellID]
		if !found || completed[v.WellID] || v.RequestID != entry.RequestID || v.InputSHA256 != strings.TrimPrefix(entry.Input.CanonicalSHA256, "sha256:") {
			return report, fmt.Errorf("stand progress receipt identity conflict")
		}
		if entry.Status == "captured" {
			if v.Status != "scored" && v.Status != "insufficient" {
				return report, fmt.Errorf("invalid saved compute status")
			}
		} else if v.Status != entry.Status {
			return report, fmt.Errorf("invalid saved no-compute status")
		}
		completed[v.WellID] = true
		report.Completed++
		countStandOutcome(&report, domain.CohortOutcome{Status: v.Status})
	}
	executed := 0
	for _, entry := range m.Members {
		if completed[entry.Well.ID] {
			continue
		}
		if executed == batchSize {
			break
		}
		executed++
		actor, e = current(ctx)
		if e != nil {
			return report, e
		}
		cp := domain.StandSeedModelCheckpoint{RequestID: entry.RequestID, InputSHA256: strings.TrimPrefix(entry.Input.CanonicalSHA256, "sha256:"), Outcome: domain.CohortOutcome{AppWellID: entry.Well.ID, Metadata: entry.Well, Status: entry.Status, ReasonCode: entry.Reason}}
		if entry.Status == "captured" {
			input, e := inputs.LoadStandSeedModelInput(actor, entry)
			if e != nil {
				return report, e
			}
			capture := domain.StandSeedCheckCapture{WellID: entry.Well.ID, Start: m.Start, End: m.End, Input: input, Pin: m.Pin}
			check, e := checks.CreateCaptured(actor, entry.Well, domain.CheckInput{RequestID: entry.RequestID, Start: m.Start, End: m.End}, capture, scorer)
			if e != nil {
				return report, e
			}
			cp.ManualCheckID = check.ID
			cp.Outcome = standSavedCheckOutcome(entry, check)
		}
		if e = store.SaveStandSeedModelCheckpoint(actor, m.TargetID, cp); e != nil {
			return report, e
		}
		// Read back the durable receipt; a successful write response is not substitute proof.
		saved, found, e := store.StandSeedModelCheckpoint(actor, m.TargetID, entry.Well.ID)
		if e != nil {
			return report, e
		}
		if !found {
			return report, fmt.Errorf("stand checkpoint durability unknown")
		}
		if e = validateStandCheckpoint(actor, m, entry, saved, store); e != nil {
			return report, e
		}
		report.Completed++
		countStandOutcome(&report, saved.Outcome)
	}
	report.Remaining = len(m.Members) - report.Completed
	return report, nil
}
func standSavedCheckOutcome(entry domain.StandSeedModelMember, v domain.ManualCheck) domain.CohortOutcome {
	result := v.Result
	status, reason := "scored", "evaluated"
	if result.Verdict == "insufficient" {
		status, reason = "insufficient", "insufficient_running_windows"
	}
	return domain.CohortOutcome{AppWellID: entry.Well.ID, Metadata: entry.Well, Status: status, ReasonCode: reason, Result: &result, Provenance: result.Provenance, DecisionRule: result.DecisionRule, InputSHA256: v.InputSHA256, Resolution: v.Resolution, Bounds: &entry.Bounds, InputWatermark: entry.Watermark}
}
func validateStandCheckpoint(ctx context.Context, m domain.StandSeedCaptureManifest, entry domain.StandSeedModelMember, cp domain.StandSeedModelCheckpoint, store StandSeedModelStore) error {
	if cp.RequestID != entry.RequestID || cp.Outcome.AppWellID != entry.Well.ID || cp.InputSHA256 != strings.TrimPrefix(entry.Input.CanonicalSHA256, "sha256:") {
		return fmt.Errorf("stand checkpoint identity conflict")
	}
	if entry.Status != "captured" {
		expected := domain.CohortOutcome{AppWellID: entry.Well.ID, Metadata: entry.Well, Status: entry.Status, ReasonCode: entry.Reason}
		if cp.ManualCheckID != "" || !standModelEqual(cp.Outcome, expected) {
			return fmt.Errorf("invalid stand no-compute checkpoint")
		}
		return nil
	}
	v, e := store.ManualCheck(ctx, entry.Well.ID, cp.ManualCheckID)
	if e != nil {
		return e
	}
	if v.RequestID != entry.RequestID || v.InputSHA256 != cp.InputSHA256 || !v.Start.Equal(m.Start) || !v.End.Equal(m.End) {
		return fmt.Errorf("saved stand check identity conflict")
	}
	expected := standSavedCheckOutcome(entry, v)
	if !standModelEqual(cp.Outcome, expected) {
		return fmt.Errorf("saved stand check outcome changed")
	}
	return nil
}

func standModelEqual(a, b any) bool {
	x, e := json.Marshal(a)
	if e != nil {
		return false
	}
	y, e := json.Marshal(b)
	return e == nil && bytes.Equal(x, y)
}

func countStandOutcome(r *domain.StandSeedModelReport, o domain.CohortOutcome) {
	switch o.Status {
	case "scored":
		r.Scored++
	case "error":
		r.Errors++
	case "insufficient":
		r.Insufficient++
	}
}

// AssembleStandSeedSnapshot reads all1100 durable outcomes and actual saved checks.
// It performs no Upload and returns no partial snapshot.
func AssembleStandSeedSnapshot(ctx context.Context, m domain.StandSeedCaptureManifest, store StandSeedModelStore, inputs StandSeedModelInput, current func(context.Context) (context.Context, error)) (domain.CohortSnapshot, error) {
	s := domain.CohortSnapshot{Profile: "cohort", CohortVersion: "stand-fleet-v1", AsOf: &m.End, ProvenanceStatus: "complete", OutcomeCompleteness: "complete", ManifestSHA256: m.CohortSHA256}
	if len(m.Members) != 1100 {
		return s, fmt.Errorf("complete stand1100 capture required")
	}
	actor, e := current(ctx)
	if e != nil {
		return s, e
	}
	receipts, e := store.StandSeedModelCheckpoints(actor, m.TargetID)
	if e != nil {
		return s, e
	}
	if len(receipts) != 1100 {
		return s, fmt.Errorf("complete stand checkpoints required")
	}
	index := map[int64]domain.StandSeedModelCheckpoint{}
	for _, cp := range receipts {
		if cp.Outcome.AppWellID <= 0 || index[cp.Outcome.AppWellID].Outcome.AppWellID != 0 {
			return s, fmt.Errorf("ambiguous checkpoint identity")
		}
		index[cp.Outcome.AppWellID] = cp
	}
	for _, entry := range m.Members {
		cp, found := index[entry.Well.ID]
		if !found {
			return s, fmt.Errorf("stand model checkpoint missing")
		}
		if e = validateStandCheckpoint(actor, m, entry, cp, store); e != nil {
			return s, e
		}
		if entry.Status == "captured" {
			input, e := inputs.LoadStandSeedModelInput(actor, entry)
			if e != nil {
				return s, e
			}
			if cp.Outcome.Result == nil {
				return s, fmt.Errorf("saved result missing")
			}
			if e = domain.ValidateCohortPinnedResult(input, m.Pin, *cp.Outcome.Result); e != nil {
				return s, e
			}
		}
		s.Outcomes = append(s.Outcomes, cp.Outcome)
	}
	s.Recount()
	return s, nil
}

// WriteStandSeedTelemetryCSV uses the existing operational serialization path.
func WriteStandSeedTelemetryCSV(output io.Writer, data domain.TelemetryResult) error {
	return writeTelemetryCSV(output, data)
}

// StandSeedRunAdmission is the internal typed extension; legacy enqueue stays unchanged.
type StandSeedRunAdmission interface {
	EnqueueStandSeed(context.Context, domain.StandSeedOperation, string) (int64, error)
}
