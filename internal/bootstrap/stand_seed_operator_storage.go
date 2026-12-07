package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func (s *StandSeedOperator) openOwner(ctx context.Context) (*StandSeedOwner, error) {
	if s.options.OwnerProfileFile == "" {
		return nil, fmt.Errorf("explicit protected owner-profile required")
	}
	return OpenStandSeedOwner(ctx, s.repository, StandSeedOwnerOptions{ProfileFile: s.options.OwnerProfileFile})
}

// executeStorageStage keeps owner publication and ordinary app collection separate.
// Retention activation is explicit and follows all durable captures and released holds.
func (s *StandSeedOperator) executeStorageStage(ctx context.Context, mode, phase string) (string, bool, error) {
	if s.evidence.CohortVersion != "stand-fleet-v1" {
		return "", false, fmt.Errorf("fresh aggregate1100 admission required")
	}
	if mode == "verify" {
		progress, e := s.repository.StandSeedCollectionProgress(ctx, s.options.TargetID)
		if e != nil {
			return "", false, e
		}
		if progress.SourceID == "" {
			return "", false, fmt.Errorf("published source unavailable")
		}
		if phase == "retention" {
			ready, e := s.repository.StandSeedRetentionReady(ctx, s.options.TargetID)
			if e != nil {
				return "", false, e
			}
			if !ready {
				return "", false, fmt.Errorf("current retention handoff/approval unavailable")
			}
		}
		return "phase_verified", true, nil
	}
	if phase == "upstream" {
		owner, e := s.openOwner(ctx)
		if e != nil {
			return "", false, e
		}
		defer owner.Close()
		upstream, e := NewStandSeedUpstream(ctx, s.repository, owner, s.options.TargetID, s.plan, s.options.Upstream)
		if e != nil {
			return "", false, e
		}
		_, e = upstream.Publish(ctx)
		return "published_unverified", false, e
	}
	ports, e := standSeedUpstreamServices(ctx, s.repository, s.options.TargetID)
	if e != nil {
		return "", false, e
	}
	if phase == "collect" {
		report, e := ports.Collection.CollectStandSeed(ctx, s.options.TargetID, s.options.CollectionCycles, s.options.CollectionDeadline)
		return report.Status, report.Status == "caught_up", e
	}
	switch s.options.RetentionStage {
	case "handoff":
		if e = s.verifyCaptureReadiness(ctx); e != nil {
			return "", false, e
		}
		progress, e := ports.Handoff.StandSeedCollectionProgress(ctx, s.options.TargetID)
		if e != nil {
			return "", false, e
		}
		if progress.CollectionMode == "live" {
			if e = s.repository.VerifyStandSeedLiveHandoff(ctx, s.options.TargetID); e != nil {
				return "", false, e
			}
			return "live_handoff_verified", true, nil
		}
		e = ports.Handoff.HandoffStandSeedCollection(ctx, s.options.TargetID, progress)
		return "live_handoff_completed", e == nil, e
	case "approve":
		if e = s.verifyCaptureReadiness(ctx); e != nil {
			return "", false, e
		}
		progress, e := ports.Handoff.StandSeedCollectionProgress(ctx, s.options.TargetID)
		if e != nil {
			return "", false, e
		}
		if progress.CollectionMode != "live" {
			return "", false, fmt.Errorf("explicit completed live handoff required")
		}
		if e = s.repository.VerifyStandSeedLiveHandoff(ctx, s.options.TargetID); e != nil {
			return "", false, e
		}
		policy := domain.StandSeedRetentionPolicy{TargetID: s.options.TargetID, RecipeSHA256: s.options.Upstream.RecipeSHA256, Policy: "stand-retention-v1"}
		op, e := s.modelOperation(ctx, "retention:stand-retention-v1", policy)
		if e != nil {
			return "", false, e
		}
		e = ports.Retention.ApproveStandSeedRetention(ctx, op, policy)
		return "retention_approved", e == nil, e
	case "prune":
		ready, e := s.repository.StandSeedRetentionReady(ctx, s.options.TargetID)
		if e != nil {
			return "", false, e
		}
		if !ready {
			return "", false, fmt.Errorf("current retention handoff/approval required")
		}
		report, e := ports.Retention.RetainStandSeed(ctx, s.options.TargetID, s.options.RetentionBatch)
		return report.Status, false, e
	default:
		return "", false, fmt.Errorf("explicit retention-stage handoff|approve|prune required")
	}
}

func (s *StandSeedOperator) verifyCaptureReadiness(ctx context.Context) error {
	m, e := s.modelManifest(ctx)
	if e != nil {
		return e
	}
	if s.options.Upstream.RecipeSHA256 != m.RecipeSHA256 {
		return fmt.Errorf("exact captured recipe required before retention handoff/approval")
	}
	if _, e = os.Stat(s.options.Model.ArchiveDirectory); e != nil {
		return fmt.Errorf("original capture archive required")
	}
	archive, e := OpenStandCaptureArchive(s.options.Model.ArchiveDirectory)
	if e != nil {
		return e
	}
	for _, entry := range m.Members {
		switch entry.Status {
		case "captured":
			if _, e = archive.LoadStandSeedModelInput(ctx, entry); e != nil {
				return e
			}
		case "archived", "inactive", "insufficient":
		default:
			return fmt.Errorf("complete actual capture outcomes required")
		}
	}
	return s.repository.VerifyStandSeedReleasedInputHolds(ctx, s.options.TargetID)
}

// verifyModelPublication reads saved current checks and the original completed run;
// it never reserves/enqueues a run, completes a receipt or invokes ML.
func (s *StandSeedOperator) verifyModelPublication(ctx context.Context) error {
	actor, e := s.modelContext(ctx)
	if e != nil {
		return e
	}
	m, e := s.modelManifest(actor)
	if e != nil {
		return e
	}
	if _, e = os.Stat(s.options.Model.ArchiveDirectory); e != nil {
		return fmt.Errorf("original capture archive required")
	}
	archive, e := OpenStandCaptureArchive(s.options.Model.ArchiveDirectory)
	if e != nil {
		return e
	}
	snapshot, e := service.AssembleStandSeedSnapshot(actor, m, s.repository, archive, s.modelContext)
	if e != nil {
		return e
	}
	snapshotID := strings.ReplaceAll(service.DevOperationID(domain.DevSeedPlan{Fingerprint: s.plan.Fingerprint}, "model-publication"), "-", "")
	snapshot.SnapshotID = &snapshotID
	raw, e := json.Marshal(snapshot)
	if e != nil {
		return e
	}
	commitment := standBytesSHA(raw)
	for attempt := 1; attempt <= 10; attempt++ {
		op, found, e := s.repository.ReadStandSeedOperation(actor, s.options.TargetID, fmt.Sprintf("model-publication/%d", attempt))
		if e != nil {
			return e
		}
		if !found {
			return fmt.Errorf("actual completed publication required")
		}
		var body domain.StandSeedPublicationAttempt
		if json.Unmarshal(op.Request.Body, &body) != nil || body.Attempt != attempt || body.SnapshotSHA256 != commitment {
			return fmt.Errorf("publication commitment changed")
		}
		if op.State != "completed" || op.Receipt == nil {
			return fmt.Errorf("publication incomplete")
		}
		var receipt struct {
			RunID  int64  `json:"run_id"`
			Status string `json:"status"`
		}
		if json.Unmarshal(op.Receipt.Payload, &receipt) != nil || receipt.RunID <= 0 {
			return fmt.Errorf("invalid original publication receipt")
		}
		status, e := s.repository.StandSeedPublicationRunState(actor, receipt.RunID)
		if e != nil {
			return e
		}
		if receipt.Status == "error" && status == "error" {
			continue
		}
		if receipt.Status != "done" || status != "done" {
			return fmt.Errorf("current publication not done")
		}
		saved, e := s.repository.StandSeedPublicationSnapshot(actor, receipt.RunID)
		if e != nil {
			return e
		}
		if saved.RunID == nil || *saved.RunID != receipt.RunID || saved.SnapshotID == nil || *saved.SnapshotID != snapshotID || !reflect.DeepEqual(saved.Outcomes, snapshot.Outcomes) {
			return fmt.Errorf("current saved publication changed")
		}
		return nil
	}
	return fmt.Errorf("completed publication unavailable")
}
