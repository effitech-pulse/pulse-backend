package workevents

import (
	"strings"
	"testing"
	"time"
)

func TestDecodeReplayMappingAndStrictInput(t *testing.T) {
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	row := `{"source":"demo-work-journal","event_id":"e1","occurred_at":"2026-12-07T12:00:00+03:00","employee_key":"b","action":"complete","object_id":"v1"}`
	events, err := Decode(strings.NewReader(row+"\n"+row), map[string]int64{"b": 2}, now)
	if err != nil || len(events) != 2 || events[0].ActorAccountID != 2 || events[0].PayloadHash != events[1].PayloadHash {
		t.Fatal(events, err)
	}
	for _, raw := range []string{strings.Replace(row, `"b"`, `"unknown"`, 1), strings.Replace(row, `"complete"`, `"click"`, 1), strings.Replace(row, `"v1"`, `"v1","extra":1`, 1), row + " garbage"} {
		if _, err := Decode(strings.NewReader(raw), map[string]int64{"b": 2}, now); err == nil {
			t.Fatalf("accepted invalid input %s", raw)
		}
	}
}
