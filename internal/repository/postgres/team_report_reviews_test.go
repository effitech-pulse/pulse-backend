package postgres

import "testing"

func TestTeamReportReviewQualityAvailability(t *testing.T) {
	for _, tc := range []struct {
		name               string
		accepted, returned int64
		coverage, reason   string
		percent            *string
	}{
		{name: "zero", reason: "no_reviewed_tasks"},
		{name: "incomplete precedes zero", coverage: "review_tracking_not_started", reason: "review_coverage_incomplete"},
		{name: "all returned", returned: 2, percent: reviewTestString("0.0")},
		{name: "rounded", accepted: 2, returned: 1, percent: reviewTestString("66.7")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := teamReportQuality(tc.accepted, tc.returned, 3, 4, "cutoff", tc.coverage)
			if q.Reason != tc.reason || q.Available != (tc.percent != nil) || q.Coverage.Complete != (tc.coverage == "") {
				t.Fatalf("%+v", q)
			}
			if tc.percent != nil && (q.FirstAcceptancePercent == nil || *q.FirstAcceptancePercent != *tc.percent) {
				t.Fatalf("%+v", q)
			}
			if tc.percent == nil && q.FirstAcceptancePercent != nil {
				t.Fatal("unexpected percentage")
			}
			if *q.ClosingPendingReviews.Value != "3" || *q.OtherReviewDecisions.Value != "4" {
				t.Fatal(q)
			}
		})
	}
}
func reviewTestString(s string) *string { return &s }
