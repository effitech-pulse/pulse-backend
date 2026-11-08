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
