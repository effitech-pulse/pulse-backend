package domain

import (
	"testing"
	"time"
)

func TestDeviationCompletionAlwaysNeedsNote(t *testing.T) {
	task := UATask{ID: 1, Revision: 2, Status: "in_progress", Visibility: "managed", AssigneeID: 7, DeviationContext: &DeviationContext{}}
	auth := UATaskAuthority{ActorID: 7, Self: true, AssigneeActive: true, AvailableResult: true}
	if _, err := TransitionUATask(task, UATaskCommand{Action: "complete"}, auth, time.Now()); err == nil {
		t.Fatal("linked result bypassed mandatory conclusion")
	}
	note := "Проверено, нагрузка восстановилась"
	out, err := TransitionUATask(task, UATaskCommand{Action: "complete", CompletionNote: &note}, auth, time.Now())
	if err != nil || out.Task.Status != "completed" {
		t.Fatal(out, err)
	}
}

func TestObservationValidation(t *testing.T) {
	now := time.Now().UTC()
	in := TelemetryObservationCreate{RequestID: "req", WellID: 1, SourceID: "irz", Channels: []string{"Ped_load"}, From: now, To: now.Add(time.Hour), Comment: "Проверить нагрузку"}
	if err := ValidateTelemetryObservation(in); err != nil {
		t.Fatal(err)
	}
	in.To = in.From
	if err := ValidateTelemetryObservation(in); err == nil {
		t.Fatal("empty interval accepted")
	}
	in.To = now.Add(time.Hour)
	in.Channels = []string{"Ped_load", "Ped_load"}
	if err := ValidateTelemetryObservation(in); err == nil {
		t.Fatal("duplicate channels accepted")
	}
}
