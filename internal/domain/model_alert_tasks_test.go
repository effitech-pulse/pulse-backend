package domain

import (
	"testing"
	"time"
)

func TestModelTaskCompletionRequiresConclusionAndNote(t *testing.T) {
	task := UATask{SourceKind: TaskSourceModelAlert, Status: "in_progress", AssigneeID: 3}
	auth := UATaskAuthority{ActorID: 3, Self: true, AssigneeActive: true, AvailableResult: true}
	note, conclusion := "Проверено", "confirmed"
	for _, command := range []UATaskCommand{{Action: "complete"}, {Action: "complete", CompletionNote: &note}, {Action: "complete", CompletionConclusion: &conclusion}} {
		if _, err := TransitionUATask(task, command, auth, time.Now()); err == nil {
			t.Fatal("model completion accepted without conclusion and note")
		}
	}
	next, err := TransitionUATask(task, UATaskCommand{Action: "complete", CompletionNote: &note, CompletionConclusion: &conclusion}, auth, time.Now())
	if err != nil || next.Task.Completion.Conclusion == nil || *next.Task.Completion.Conclusion != TaskConclusionConfirmed {
		t.Fatalf("completion: %+v %v", next, err)
	}
}
func TestModelTaskQueueCannotStart(t *testing.T) {
	task := UATask{SourceKind: TaskSourceModelAlert, Status: "assigned", AssigneeID: 3, AssignmentRequired: true}
	if UATaskCurrentActions(task, UATaskAuthority{ActorID: 3, Self: true, AssigneeActive: true}).Start {
		t.Fatal("queue permits start")
	}
}
func TestManualTaskCompletionCompatibility(t *testing.T) {
	_, err := TransitionUATask(UATask{Status: "in_progress", AssigneeID: 3}, UATaskCommand{Action: "complete"}, UATaskAuthority{ActorID: 3, Self: true, AssigneeActive: true, AvailableResult: true}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
}
func TestModelTaskPriorityNeverDowngrades(t *testing.T) {
	priority, due := ModelTaskEscalation(TaskPriorityHigh, "2026-11-12", "watch", time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC))
	if priority != TaskPriorityHigh || due != "2026-11-12" {
		t.Fatalf("downgraded %s %s", priority, due)
	}
}
