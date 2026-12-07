package integration

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func receiptFields(t *testing.T, r capacityReceipt) map[string]json.RawMessage {
	t.Helper()
	raw, e := json.Marshal(r)
	if e != nil {
		t.Fatal(e)
	}
	var got map[string]json.RawMessage
	if e = json.Unmarshal(raw, &got); e != nil {
		t.Fatal(e)
	}
	return got
}

func TestStandSeedCapacityReceiptOmitsUncomputedStages(t *testing.T) {
	for _, tc := range []struct {
		name    string
		receipt capacityReceipt
		unknown []string
	}{
		{"counts completed but later readback failed", capacityReceipt{Status: "failed", ErrorCode: "final_readback", After: capacitySnapshot{CountsAvailable: true}}, []string{"new_accepted_rows", "collection_unique_per_second", "persisted_progress_accounted", "forecast"}},
		{"collection error before forecast", capacityReceipt{Status: "failed", ErrorCode: "ordinary_http_collection", After: capacitySnapshot{CountsAvailable: true, SizesAvailable: true}}, []string{"forecast"}},
		{"replay returns without forecast", capacityReceipt{Status: "replay_verified_external_evidence_pending", Mode: "replay", After: capacitySnapshot{CountsAvailable: true, SizesAvailable: true}}, []string{"forecast"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := receiptFields(t, tc.receipt)
			for _, key := range tc.unknown {
				if value, ok := got[key]; ok {
					t.Errorf("uncomputed %s leaked as %s", key, value)
				}
			}
		})
	}
}

func TestStandSeedCapacityReceiptKnownZeroAndFalseRemainVisible(t *testing.T) {
	r := capacityReceipt{NewRowsAvailable: true, ThroughputAvailable: true, ProgressAvailable: true, ForecastAvailable: true}
	got := receiptFields(t, r)
	for key, want := range map[string]string{"new_accepted_rows": "0", "collection_unique_per_second": "0", "persisted_progress_accounted": "false", "new_rows_available": "true", "throughput_available": "true", "progress_available": "true", "forecast_available": "true"} {
		if string(got[key]) != want {
			t.Fatal(key, string(got[key]), want)
		}
	}
	if _, ok := got["forecast"]; !ok {
		t.Fatal("computed failing forecast hidden")
	}
}

func TestStandSeedCapacityReadbackAvailabilityTransitions(t *testing.T) {
	at := time.Date(2026, 8, 10, 15, 45, 0, 0, time.UTC)
	before := capacitySnapshot{CountsAvailable: true, SizesAvailable: true, Cursor: &at, SourceProfile: 8, SourceConfigSHA256: "same", OperationalRows: 1000}
	after := before
	after.OperationalRows = 1500
	r := capacityReceipt{Before: before, CollectionSeconds: 2, Pages: []capacityPage{{Accepted: 500, CursorAfter: &at}}}
	// Actual pure accounting path used by native collect, without any PG/network.
	if err := r.recordReadback(after, nil); err != nil {
		t.Fatal(err)
	}
	got := receiptFields(t, r)
	if string(got["new_accepted_rows"]) != "500" || string(got["collection_unique_per_second"]) != "250" || string(got["persisted_progress_accounted"]) != "true" {
		t.Fatal("successful derived proof", got)
	}
	if _, ok := got["forecast"]; ok {
		t.Fatal("collection error/early return fabricated forecast")
	}
	// A later size/stat/read-only-commit failure invalidates derived fields, even with raw counts.
	partial := after
	partial.SizesAvailable = false
	sentinel := errors.New("snapshot size read failed")
	if err := r.recordReadback(partial, sentinel); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	got = receiptFields(t, r)
	for _, key := range []string{"new_accepted_rows", "collection_unique_per_second", "persisted_progress_accounted", "forecast"} {
		if _, ok := got[key]; ok {
			t.Fatal("failed snapshot retained stale derived field", key)
		}
	}
	var rawAfter map[string]json.RawMessage
	if err := json.Unmarshal(got["after"], &rawAfter); err != nil {
		t.Fatal(err)
	}
	if string(rawAfter["operational_rows"]) != "1500" {
		t.Fatal("known raw counts erased")
	}
	// Successful replay legitimately knows NEW=0/rate=0, but never calculates forecast.
	r.Before = after
	r.Pages = []capacityPage{{Accepted: 0, Duplicates: 500, CursorAfter: &at}}
	if err := r.recordReadback(after, nil); err != nil {
		t.Fatal(err)
	}
	got = receiptFields(t, r)
	if string(got["new_accepted_rows"]) != "0" || string(got["collection_unique_per_second"]) != "0" || string(got["persisted_progress_accounted"]) != "true" {
		t.Fatal("known replay zeros omitted")
	}
	if _, ok := got["forecast"]; ok {
		t.Fatal("replay fabricated forecast")
	}
	r.CollectionSeconds = 0
	if err := r.recordReadback(after, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := receiptFields(t, r)["collection_unique_per_second"]; ok {
		t.Fatal("uncomputed zero-duration throughput emitted")
	}
}

func TestStandSeedCapacityReadbackRejectsIncompleteSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after capacitySnapshot
	}{
		{"missing before counts", capacitySnapshot{}, capacitySnapshot{CountsAvailable: true, SizesAvailable: true}},
		{"missing after counts", capacitySnapshot{CountsAvailable: true}, capacitySnapshot{SizesAvailable: true}},
		{"missing after sizes", capacitySnapshot{CountsAvailable: true}, capacitySnapshot{CountsAvailable: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := capacityReceipt{Before: tc.before}
			if err := r.recordReadback(tc.after, nil); err == nil {
				t.Fatal("incomplete snapshot accepted")
			}
			got := receiptFields(t, r)
			for _, k := range []string{"new_accepted_rows", "collection_unique_per_second", "persisted_progress_accounted", "forecast"} {
				if _, ok := got[k]; ok {
					t.Fatal("incomplete proof emitted derived metric", k)
				}
			}
		})
	}
}
