package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUAExactTargetClosedUnion(t *testing.T) {
	for _, v := range []UAOpenTarget{{Kind: "file_check", WellID: 1, CheckID: "q1_" + strings.Repeat("a", 32), JobID: strings.Repeat("a", 32)}, {Kind: "work_event", WellID: 1, WorkID: 1, EventID: "01", Revision: 1}, {Kind: "passport_receipt", ReceiptID: 1, WellID: 1}} {
		if ValidateUAOpenTarget(v) == nil {
			t.Fatal("ambiguous target", v)
		}
	}
	target := UAOpenTarget{Kind: "file_check_review", WellID: 9007199254740993, JobID: strings.Repeat("a", 32), ReviewRevision: 1}
	raw, e := json.Marshal(target)
	if e != nil || !strings.Contains(string(raw), `"well_id":"9007199254740993"`) || strings.Contains(string(raw), "check_id") {
		t.Fatal(string(raw), e)
	}
}
