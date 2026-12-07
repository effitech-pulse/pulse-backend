package domain

import (
	"testing"
	"time"
)

func TestTeamReportCalendarWindow(t *testing.T) {
	now := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	q, e := NormalizeTeamReportQuery(TeamReportQuery{From: "2026-12-01", To: "2026-12-08"}, now, false)
	if e != nil || q.FromTime.Format(time.RFC3339) != "2026-11-30T21:00:00Z" || q.ToTime.Format(time.RFC3339) != "2026-12-07T21:00:00Z" {
		t.Fatalf("%+v %v", q, e)
	}
	for _, bad := range []TeamReportQuery{{From: "2026-12-08", To: "2026-12-08"}, {From: "2026-12-01", To: "2026-12-09"}, {From: "2026-01-01", To: "2026-12-08"}} {
		if _, e := NormalizeTeamReportQuery(bad, now, false); e == nil {
			t.Fatal("accepted invalid range")
		}
	}
}

func TestTeamReportDetailsAndMoscowMidnight(t *testing.T) {
	q := TeamReportQuery{From: "2026-12-01", To: "2026-12-08"}
	if _, e := NormalizeTeamReportQuery(q, time.Date(2026, 12, 7, 20, 59, 59, 0, time.UTC), false); e == nil {
		t.Fatal("accepted unfinished Moscow day")
	}
	now := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	employee := int64(1)
	q.EmployeeID = &employee
	q.Metric = "actions"
	q.Limit = 25
	q.ExpectedViewID = "team-v1:example"
	if _, e := NormalizeTeamReportQuery(q, now, true); e != nil {
		t.Fatal(e)
	}
	bad := q
	bad.Metric = "all-private-history"
	if _, e := NormalizeTeamReportQuery(bad, now, true); e == nil {
		t.Fatal("accepted unsupported metric")
	}
	bad = q
	bad.EmployeeID = nil
	if _, e := NormalizeTeamReportQuery(bad, now, true); e == nil {
		t.Fatal("accepted missing employee")
	}
	bad = q
	bad.ExpectedViewID = ""
	if _, e := NormalizeTeamReportQuery(bad, now, true); e == nil {
		t.Fatal("accepted unpinned detail")
	}
}
