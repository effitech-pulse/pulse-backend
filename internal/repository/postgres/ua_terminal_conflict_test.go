package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestUATerminalConflictRequiresExactPersonalOriginAndStableIdentity(t *testing.T) {
	actor := int64(7)
	auth := domain.AuthorizationSnapshot{AccountID: actor, Active: true}
	principal := domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &auth}
	ctx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), principal), domain.RBACEnforce)
	origin := domain.UARequestOrigin{IntentID: "6e201904-7599-4b1c-a9a1-000000000001", SubjectID: actor, ActionID: "ua_tasks.start", AcceptedAt: time.Now().Add(-time.Minute), CohortID: "pilot", AppScope: "research", PolicyVersion: "p1"}
	valid := domain.WithUARequestOrigin(ctx, origin)
	first, second := uaTerminalConflictCapture(valid, "ua_tasks.start"), uaTerminalConflictCapture(valid, "ua_tasks.start")
	if first == nil || second == nil || first.SourceIdentity != second.SourceIdentity || first.SourceKind != "terminal_error" || first.Kind != domain.UAOutcomeError || first.Code == nil || *first.Code != "conflict" || first.Origin == nil || first.Origin.IntentID != origin.IntentID {
		t.Fatal("terminal rejection lacks stable accepted-intent error identity", first, second)
	}
	for _, c := range []context.Context{ctx, domain.WithUARequestOrigin(context.Background(), origin), domain.WithRBACMode(valid, domain.RBACCompat), domain.WithSystemPrincipal(valid)} {
		if got := uaTerminalConflictCapture(c, "ua_tasks.start"); got != nil {
			t.Fatal("non-personal/unvalidated request became attributed error", got)
		}
	}
	if uaTerminalConflictCapture(valid, "ua_tasks.complete") != nil {
		t.Fatal("different action origin accepted")
	}
	origin.SubjectID++
	if uaTerminalConflictCapture(domain.WithUARequestOrigin(ctx, origin), "ua_tasks.start") != nil {
		t.Fatal("different actor origin accepted")
	}
}

func TestUATaskConflictRequiresCurrentActionAuthority(t *testing.T) {
	task := domain.UATask{AssigneeID: 7, Visibility: "managed", Status: "assigned"}
	manager := domain.UATaskAuthority{ActorID: 8, Self: true, Manage: true, AssigneeActive: true}
	if uaTaskConflictActionAllowed(task, manager, "start") || uaTaskConflictActionAllowed(task, manager, "complete") {
		t.Fatal("manager attributed an assignee-only rejection")
	}
	if !uaTaskConflictActionAllowed(task, manager, "edit") {
		t.Fatal("current managed editor rejected")
	}
	self := domain.UATaskAuthority{ActorID: 7, Self: true, AssigneeActive: true}
	if !uaTaskConflictActionAllowed(task, self, "start") {
		t.Fatal("current assignee rejected")
	}
	self.Self = false
	if uaTaskConflictActionAllowed(task, self, "start") {
		t.Fatal("revoked taskself permission attributed an error")
	}
	self.Self = true
	self.AssigneeActive = false
	if uaTaskConflictActionAllowed(task, self, "start") {
		t.Fatal("inactive assignee attributed an error")
	}
}
