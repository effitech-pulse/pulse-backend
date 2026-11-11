package postgres

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestUATaskWellsLegacyFingerprint(t *testing.T) {
	in := domain.UATaskCreate{RequestID: "6e201904-7599-4b1c-a9a1-000000000701", Visibility: "personal", Title: "T", DueDate: "2026-11-20"}
	old := sha256.Sum256([]byte(`{"Kind":"create","ID":0,"Input":{"RequestID":"6e201904-7599-4b1c-a9a1-000000000701","Visibility":"personal","AssigneeID":null,"Title":"T","Description":"","DueDate":"2026-11-20","WellID":null}}`))
	if !bytes.Equal(uaTaskFingerprint("create", 0, in), old[:]) {
		t.Fatal("legacy create fingerprint changed")
	}
	in.WellsInput = true
	in.WellIDs = []int64{3, 2}
	first := uaTaskFingerprint("create", 0, in)
	in.WellIDs = []int64{2, 3}
	if !bytes.Equal(first, uaTaskFingerprint("create", 0, in)) || bytes.Equal(first, old[:]) {
		t.Fatal("new canonical projection collision/order")
	}
}

func TestUATaskWellsOldErasedHistory(t *testing.T) {
	var state domain.UATaskHistoryState
	if e := uaReadTaskHistoryState([]byte(`{"status":"assigned","well_id":null,"erased":true}`), &state); e != nil || !state.WellsUnavailable {
		t.Fatal(state, e)
	}
}
func TestModelTaskLegacyHistoryDefaults(t *testing.T) {
	var state domain.UATaskHistoryState
	if e := uaReadTaskHistoryState([]byte(`{"status":"assigned","erased":true}`), &state); e != nil {
		t.Fatal(e)
	}
	if state.SourceKind != domain.TaskSourceManual || state.Priority != domain.TaskPriorityNormal {
		t.Fatal("legacy history emitted invalid empty enums", state)
	}
}

func TestModelTaskManualCommandFingerprintCompatibility(t *testing.T) {
	in := domain.UATaskCommand{RequestID: "r", ExpectedRevision: 1, Action: "start"}
	previous := sha256.Sum256([]byte(`{"Kind":"command","ID":42,"Input":{"RequestID":"r","ExpectedRevision":1,"Action":"start","Title":"","Description":"","DueDate":"","WellID":null,"AssigneeID":null,"CompletionNote":null,"Reason":"","ResultToken":"","LinkID":0}}`))
	if !bytes.Equal(previous[:], uaTaskFingerprint("command", 42, in)) {
		t.Fatal("nil conclusion changed manual command fingerprint")
	}
	conclusion := "confirmed"
	in.CompletionConclusion = &conclusion
	if bytes.Equal(previous[:], uaTaskFingerprint("command", 42, in)) {
		t.Fatal("conclusion excluded from fingerprint")
	}
}
