package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// Only explicit source guards may call this constructor after current authority.
// There is no HTTP status mapping and no successful business receipt is invented.
func uaTerminalConflictCapture(ctx context.Context, action domain.UAActionID) *domain.UASourceCapture {
	origin := uaOutcomeOrigin(ctx, action)
	kind, actor, at := uaSourceAttribution(ctx)
	if origin == nil || kind != "personal" || actor == nil {
		return nil
	}
	key := fmt.Sprintf("%d:%s:%s", *actor, origin.IntentID, action)
	code := "conflict"
	return &domain.UASourceCapture{SourceIdentity: "terminal_error:" + key, SourceKind: "terminal_error", SourceKey: key, Action: action, Kind: domain.UAOutcomeError, Code: &code, RecordedAt: at, ActorKind: kind, ActorAccountID: actor, Origin: origin}
}

// The caller has proven a definitive rejection before any mandatory source write.
// This commits only optional analytics; a capture/commit failure never changes409
// into success, and uncertain source failures never enter this seam.
func (r *Repository) uaCommitKnownConflictTx(ctx context.Context, tx pgx.Tx, action domain.UAActionID) {
	capture := uaTerminalConflictCapture(ctx, action)
	if capture == nil {
		return
	}
	_ = r.captureUAOutcomeTx(ctx, tx, *capture)
	if e := tx.Commit(ctx); e != nil {
		r.uaDegradeOrigin(capture.RecordedAt, capture.Origin, false, false)
	}
}

func uaTaskConflictActionAllowed(t domain.UATask, authority domain.UATaskAuthority, action string) bool {
	actions := domain.UATaskCurrentActions(t, authority)
	switch action {
	case "start", "complete":
		return authority.Self && authority.ActorID == t.AssigneeID && authority.AssigneeActive
	case "cancel":
		return actions.Cancel
	case "reopen":
		return actions.Reopen
	case "edit":
		return actions.Edit
	case "reassign":
		return actions.Reassign
	case "link":
		return actions.Link
	case "unlink":
		return actions.Unlink
	}
	return false
}
