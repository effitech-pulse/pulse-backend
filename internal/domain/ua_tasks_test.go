package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestUATaskLifecycle(t *testing.T) {
	now := time.Date(2026, 11, 4, 21, 0, 0, 0, time.UTC)
	task := UATask{ID: 1, Revision: 1, Visibility: "personal", Status: "assigned", AssigneeID: 1, DueDate: "2026-11-04", Title: "Работа"}
	auth := UATaskAuthority{ActorID: 1, Self: true, AssigneeActive: true}
	if !UATaskOverdue(task, now) {
		t.Fatal("Moscow next day boundary")
	}
	if UATaskOverdue(task, now.Add(-time.Second)) {
		t.Fatal("premature overdue")
	}
	if _, e := TransitionUATask(task, UATaskCommand{Action: "complete", CompletionNote: uaString("готово")}, auth, now); e == nil {
		t.Fatal("complete from assigned")
	}
	change, e := TransitionUATask(task, UATaskCommand{Action: "start"}, auth, now)
	if e != nil {
		t.Fatal(e)
	}
	task = change.Task
	if _, e = TransitionUATask(task, UATaskCommand{Action: "complete"}, auth, now); e == nil {
		t.Fatal("missing note")
	}
	change, e = TransitionUATask(task, UATaskCommand{Action: "complete", CompletionNote: uaString("готово")}, auth, now)
	if e != nil || change.Task.Completion.Kind != "self_reported" {
		t.Fatal(change, e)
	}
	task = change.Task
	if _, e = TransitionUATask(task, UATaskCommand{Action: "reopen", DueDate: "2026-11-05"}, auth, now); e == nil {
		t.Fatal("missing reason")
	}
	for _, in := range []UATaskCommand{{Action: "edit", Title: strings.Repeat("я", 161), DueDate: "2026-11-04"}, {Action: "edit", Title: "t", Description: strings.Repeat("я", 2001), DueDate: "2026-11-04"}, {Action: "complete", CompletionNote: uaString(strings.Repeat("я", 1001))}} {
		if e := ValidateUATaskCommand(in); e == nil {
			t.Fatal("text budget bypass")
		}
	}
}
func uaString(s string) *string { return &s }

func TestUATaskInactiveAssigneeAndNoop(t *testing.T) {
	task := UATask{ID: 1, Revision: 1, Visibility: "personal", Status: "assigned", AssigneeID: 1, Title: "T", DueDate: "2026-11-04"}
	if _, e := TransitionUATask(task, UATaskCommand{Action: "start"}, UATaskAuthority{ActorID: 1, Self: true}, time.Now()); e == nil {
		t.Fatal("inactive assignee started")
	}
	change, e := TransitionUATask(task, UATaskCommand{Action: "edit", Title: "T", DueDate: "2026-11-04"}, UATaskAuthority{ActorID: 1, Self: true, AssigneeActive: true}, time.Now())
	if e != nil || change.Changed || change.Task.Revision != 1 {
		t.Fatal(change, e)
	}
}

func TestUATaskWellsSetTransition(t *testing.T) {
	task := UATask{ID: 1, Revision: 7, Visibility: "personal", Status: "assigned", AssigneeID: 1, Title: "T", DueDate: "2026-11-20"}
	// Read a complete wire fixture so the test fails behaviorally before new fields exist.
	if err := json.Unmarshal([]byte(`{"wells":[{"well_id":"2","number":null},{"well_id":"9007199254740993","number":null}]}`), &task); err != nil {
		t.Fatal(err)
	}
	in := UATaskCommand{Action: "edit", Title: "T", DueDate: "2026-11-20", WellIDs: []int64{9007199254740993, 2}, WellsInput: true}
	changed, err := TransitionUATask(task, in, UATaskAuthority{ActorID: 1, Self: true, AssigneeActive: true}, time.Now())
	if err != nil || changed.Changed || changed.Task.Revision != 7 {
		t.Fatalf("set reorder mutated task: %+v %v", changed, err)
	}
	snapshot, _ := json.Marshal(UATaskSnapshot(changed.Task))
	if !strings.Contains(string(snapshot), `9007199254740993`) {
		t.Fatal("snapshot lost membership")
	}
}

func TestUATaskWellsNormalizationBudget(t *testing.T) {
	ids := make([]int64, 100)
	for i := range ids {
		ids[i] = int64(100 - i)
	}
	sorted, e := NormalizeUATaskWellIDs(ids)
	if e != nil || len(sorted) != 100 || sorted[0] != 1 || sorted[99] != 100 || ids[0] != 100 {
		t.Fatal(sorted, e)
	}
	for _, bad := range [][]int64{append(ids, 101), {1, 1}, {0}, {-1}} {
		if _, e = NormalizeUATaskWellIDs(bad); e == nil {
			t.Fatal("invalid set accepted", bad)
		}
	}
}
