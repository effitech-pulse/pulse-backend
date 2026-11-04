package domain

import (
	"testing"
	"time"
)

func opTime(s string) OperatingTime {
	v, e := ParseOperatingTime(s)
	if e != nil {
		panic(e)
	}
	return v
}
func TestOperatingReportFourWells(t *testing.T) {
	from := opTime("2026-11-01T00:00:00+03:00")
	to := OperatingTime{from.Add(24 * time.Hour)}
	q, e := NormalizeOperatingQuery(OperatingQuery{Mode: "period", From: &from, To: &to}, to.Time)
	if e != nil {
		t.Fatal(e)
	}
	snap := OperatingSnapshot{Wells: []OperatingWell{{WellID: 1}, {WellID: 2}, {WellID: 3}, {WellID: 4}}}
	six := OperatingTime{from.Add(6 * time.Hour)}
	twelve := OperatingTime{from.Add(12 * time.Hour)}
	snap.Intervals = []OperatingInterval{{ID: 1, WellID: 1, State: "operating", EffectiveFrom: from, EffectiveTo: &to, Validity: "recorded"}, {ID: 2, WellID: 2, State: "repair", EffectiveFrom: from, EffectiveTo: &six, Validity: "recorded"}, {ID: 3, WellID: 2, State: "operating", EffectiveFrom: six, EffectiveTo: &to, Validity: "recorded"}, {ID: 4, WellID: 3, State: "idle", EffectiveFrom: from, EffectiveTo: &twelve, Validity: "recorded"}}
	r, e := CalculateOperatingReport(q, snap)
	if e != nil {
		t.Fatal(e)
	}
	if r.Totals.WellCount != 4 || r.Totals.Period.DenominatorUS != 345600000000 || r.Totals.Period.Hours["operating"] != "42.00" || *r.Totals.Period.Percent["repair"] != "6.25" || *r.Totals.Period.CoveragePercent != "62.50" || r.Totals.StateCounts["operating"] != 2 || r.Totals.StateCounts["unknown"] != 2 {
		t.Fatalf("wrong totals: %+v %+v", r.Totals, r.Totals.Period)
	}
	for state, want := range map[OperatingState]string{"operating": "42.00", "repair": "6.00", "idle": "12.00", "unknown": "36.00"} {
		if r.Totals.Period.Hours[state] != want {
			t.Fatalf("%s hours %s", state, r.Totals.Period.Hours[state])
		}
	}
	for state, want := range map[OperatingState]string{"operating": "43.75", "repair": "6.25", "idle": "12.50", "unknown": "37.50"} {
		if *r.Totals.Period.Percent[state] != want {
			t.Fatalf("%s percent", state)
		}
	}
	snap.Wells = append(snap.Wells[:1], snap.Wells[2:]...)
	r, e = CalculateOperatingReport(q, snap)
	if e != nil {
		t.Fatal(e)
	}
	if r.Totals.Period.DenominatorUS != 259200000000 || r.Totals.Period.Hours["operating"] != "24.00" || r.Totals.Period.Hours["repair"] != "0.00" {
		t.Fatalf("scope leaks: %+v", r.Totals.Period)
	}
}
func TestOperatingUnknownAndOverlap(t *testing.T) {
	from := opTime("2026-11-01T00:00:00Z")
	to := OperatingTime{from.Add(time.Hour)}
	q, _ := NormalizeOperatingQuery(OperatingQuery{Mode: "period", From: &from, To: &to}, to.Time)
	r, e := CalculateOperatingReport(q, OperatingSnapshot{})
	if e != nil || r.Totals.Period.Percent["unknown"] != nil {
		t.Fatal("empty denominator", e)
	}
	snap := OperatingSnapshot{Wells: []OperatingWell{{WellID: 1}}}
	r, e = CalculateOperatingReport(q, snap)
	if e != nil || *r.Totals.Period.CoveragePercent != "0.00" || r.Items[0].StateBasis.Kind != "gap" {
		t.Fatal("unknown coverage", e)
	}
	snap.Intervals = []OperatingInterval{{ID: 1, WellID: 1, State: "unknown", Validity: "recorded", EffectiveFrom: from}}
	r, e = CalculateOperatingReport(q, snap)
	if e != nil || r.Items[0].StateBasis.Kind != "interval" {
		t.Fatal("explicit unknown", e)
	}
	snap.Intervals = append(snap.Intervals, OperatingInterval{ID: 2, WellID: 1, State: "repair", Validity: "recorded", EffectiveFrom: from})
	if _, e = CalculateOperatingReport(q, snap); e == nil {
		t.Fatal("corrupt overlapping inputs accepted")
	}
}
func TestOperatingMaxFundPercentDoesNotOverflow(t *testing.T) {
	from := opTime("2025-01-01T00:00:00Z")
	to := OperatingTime{from.Add(366 * 24 * time.Hour)}
	q, e := NormalizeOperatingQuery(OperatingQuery{Mode: "period", From: &from, To: &to}, to.Time)
	if e != nil {
		t.Fatal(e)
	}
	snapshot := OperatingSnapshot{}
	for id := PassportID(1); id <= 10000; id++ {
		snapshot.Wells = append(snapshot.Wells, OperatingWell{WellID: id})
		snapshot.Intervals = append(snapshot.Intervals, OperatingInterval{ID: id, WellID: id, State: "operating", Validity: "recorded", EffectiveFrom: from})
	}
	report, e := CalculateOperatingReport(q, snapshot)
	if e != nil {
		t.Fatal(e)
	}
	if report.Totals.Period.DenominatorUS != 316224000000000000 || *report.Totals.Period.Percent["operating"] != "100.00" || *report.Totals.Period.CoveragePercent != "100.00" {
		t.Fatalf("fund ratio overflow: %+v", report.Totals.Period)
	}
}

func TestOperatingMaxUnknownPercentDoesNotOverflow(t *testing.T) {
	from := opTime("2025-01-01T00:00:00Z")
	to := OperatingTime{from.Add(366 * 24 * time.Hour)}
	q, e := NormalizeOperatingQuery(OperatingQuery{Mode: "period", From: &from, To: &to}, to.Time)
	if e != nil {
		t.Fatal(e)
	}
	snapshot := OperatingSnapshot{}
	for id := PassportID(1); id <= 10000; id++ {
		snapshot.Wells = append(snapshot.Wells, OperatingWell{WellID: id})
	}
	r, e := CalculateOperatingReport(q, snapshot)
	if e != nil || *r.Totals.Period.Percent["unknown"] != "100.00" || *r.Totals.Period.CoveragePercent != "0.00" {
		t.Fatal("all-unknown overflow", e)
	}
}
