package domain

import (
	"encoding/json"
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

func TestOperatingArchiveFilterNormalization(t *testing.T) {
	now := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, filters string
		want          int
		valid         bool
	}{
		{"yes", `[{"field":"archived","op":"in","values":[true]}]`, 1, true},
		{"no and state", `[{"field":"state","op":"in","values":["unknown"]},{"field":"archived","op":"in","values":[false]}]`, 2, true},
		{"all", `[{"field":"archived","op":"in","values":[true,false]}]`, 0, true},
		{"null", `[{"field":"archived","op":"in","values":[null]}]`, 0, false},
		{"string", `[{"field":"archived","op":"in","values":["true"]}]`, 0, false},
		{"number", `[{"field":"archived","op":"in","values":[1]}]`, 0, false},
		{"empty", `[{"field":"archived","op":"in","values":[]}]`, 0, false},
		{"duplicate value", `[{"field":"archived","op":"in","values":[true,true]}]`, 0, false},
		{"duplicate filter", `[{"field":"archived","op":"in","values":[true,false]},{"field":"archived","op":"in","values":[true]}]`, 0, false},
		{"duplicate state", `[{"field":"state","op":"in","values":["idle"]},{"field":"state","op":"in","values":["unknown"]}]`, 0, false},
		{"op", `[{"field":"archived","op":"eq","values":[true]}]`, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := OperatingQuery{Mode: "current"}
			if e := json.Unmarshal([]byte(tc.filters), &q.Query.Filters); e != nil {
				t.Fatal(e)
			}
			normalized, e := NormalizeOperatingQuery(q, now)
			if !tc.valid {
				if e == nil {
					t.Fatal("invalid archive filter accepted")
				}
				return
			}
			if e != nil || len(normalized.Query.Filters) != tc.want {
				t.Fatalf("normalization %+v %v", normalized, e)
			}
			again, e := NormalizeOperatingQuery(normalized, now)
			if e != nil || len(again.Query.Filters) != tc.want {
				t.Fatal("normalized query not reusable", e)
			}
			if tc.name == "no and state" {
				report, e := CalculateOperatingReport(normalized, OperatingSnapshot{Wells: []OperatingWell{{WellID: 1}}})
				if e != nil || report.Totals.WellCount != 1 {
					t.Fatalf("boolean filter misread as state: %+v %v", report, e)
				}
			}
		})
	}
}

func TestOperatingSignedReferenceSelectionWire(t *testing.T) {
	for _, selection := range []string{
		`{"ngdu_ids":["-900","0","-900"],"department_ids":["0","-900"]}`,
		`{"ngdu_ids":["-9223372036854775808"],"department_ids":["9223372036854775807"]}`,
	} {
		var q OperatingQuery
		if err := json.Unmarshal([]byte(`{"mode":"current","selection":`+selection+`}`), &q); err != nil {
			t.Fatal(err)
		}
		normalized, err := NormalizeOperatingQuery(q, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(normalized)
		if err != nil {
			t.Fatal(err)
		}
		var again OperatingQuery
		if err = json.Unmarshal(raw, &again); err != nil {
			t.Fatal(err)
		}
	}
	for _, selection := range []string{
		`{"well_ids":["0"]}`, `{"well_ids":["-900"]}`,
		`{"ngdu_ids":["-0"]}`, `{"department_ids":["01"]}`,
		`{"ngdu_ids":["9223372036854775808"]}`, `{"ngdu_ids":[-900]}`,
	} {
		var q OperatingQuery
		if err := json.Unmarshal([]byte(`{"mode":"current","selection":`+selection+`}`), &q); err == nil {
			t.Fatalf("invalid IDs accepted: %s", selection)
		}
	}
}

func TestOperatingGroupsKeepMissingAndZeroReferencesDistinct(t *testing.T) {
	now := time.Now()
	q, err := NormalizeOperatingQuery(OperatingQuery{Mode: "current"}, now)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := OperatingSnapshot{Wells: []OperatingWell{
		{WellID: 1},
		{WellID: 2, NGDU: &OperatingReference{ID: 0, Name: "Zero"}},
		{WellID: 3, NGDU: &OperatingReference{ID: 0, Name: "Zero"}, Department: &OperatingReference{ID: 0, Name: "Zero department"}},
		{WellID: 4, NGDU: &OperatingReference{ID: -900, Name: "Signed"}, Department: &OperatingReference{ID: -900, Name: "Signed department"}},
	}}
	report, err := CalculateOperatingReport(q, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Groups) != 3 || report.Groups[0].NGDU.ID != -900 || report.Groups[1].NGDU.ID != 0 || report.Groups[2].NGDU != nil {
		t.Fatalf("missing and zero NGDU mixed: %+v", report.Groups)
	}
	zero := report.Groups[1]
	if zero.Summary.WellCount != 2 || len(zero.Departments) != 2 || zero.Departments[0].Department == nil || zero.Departments[0].Department.ID != 0 || zero.Departments[1].Department != nil || zero.Departments[0].Summary.WellCount != 1 || zero.Departments[1].Summary.WellCount != 1 {
		t.Fatalf("missing and zero department mixed: %+v", zero)
	}
}
