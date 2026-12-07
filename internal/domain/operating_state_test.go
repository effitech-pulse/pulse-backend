package domain

import (
	"encoding/json"
	"testing"
	"time"
)

func TestOperatingBounds(t *testing.T) {
	for _, s := range []string{"2026-11-01", "2026-11-01T00:00:00", "2026-11-01T00:00:00.1234567Z", "2026-11-01T00:00:60Z"} {
		if _, e := ParseOperatingTime(s); e == nil {
			t.Fatalf("accepted %s", s)
		}
	}
	v := opTime("2026-11-01T03:00:00.123456+03:00")
	b, _ := json.Marshal(v)
	if string(b) != `"2026-11-01T00:00:00.123456Z"` {
		t.Fatal(string(b))
	}
	end := OperatingTime{v.Add(366 * 24 * time.Hour)}
	if _, e := NormalizeOperatingQuery(OperatingQuery{Mode: "period", From: &v, To: &end}, end.Time); e != nil {
		t.Fatal(e)
	}
	end = OperatingTime{end.Add(time.Microsecond)}
	if _, e := NormalizeOperatingQuery(OperatingQuery{Mode: "period", From: &v, To: &end}, end.Time); e == nil {
		t.Fatal("accepted >366d")
	}
	boundary := OperatingTime{v.Add(time.Microsecond)}
	q, _ := NormalizeOperatingQuery(OperatingQuery{Mode: "period", From: &v, To: &boundary}, boundary.Time)
	input := OperatingSnapshot{Wells: []OperatingWell{{WellID: 1}}, Intervals: []OperatingInterval{{ID: 1, WellID: 1, State: "repair", EffectiveFrom: v, EffectiveTo: &boundary, Validity: "recorded"}, {ID: 2, WellID: 1, State: "operating", EffectiveFrom: boundary, Validity: "recorded"}}}
	r, e := CalculateOperatingReport(q, input)
	if e != nil || r.Items[0].State != "repair" || r.Items[0].Period.DurationUS["repair"] != 1 {
		t.Fatalf("left limit: %+v %v", r, e)
	}
	q, _ = NormalizeOperatingQuery(OperatingQuery{Mode: "current", AsOf: &boundary}, boundary.Time)
	r, e = CalculateOperatingReport(q, input)
	if e != nil || r.Items[0].State != "operating" {
		t.Fatalf("current boundary: %+v %v", r, e)
	}
}
func TestOperatingMutationRules(t *testing.T) {
	now := opTime("2026-11-04T00:00:00Z")
	from := OperatingTime{now.Add(-time.Hour)}
	cmd := OperatingCommand{Action: "create", RequestID: "de4708c4-54e0-4c2d-b1ed-4601ea80fe07", Reason: "Подтверждено", Data: OperatingCommandData{State: Field[OperatingState]{Present: true, Value: "repair"}, EffectiveFrom: Field[OperatingTime]{Present: true, Value: from}, EffectiveTo: Field[OperatingTime]{Present: true, Null: true}}}
	if _, e := PrepareOperatingCommand(1, cmd, nil, now); e == nil {
		t.Fatal("open without explicit confirmation")
	}
	cmd.Data.ConfirmContinuing = Field[bool]{Present: true, Value: true}
	changes, e := PrepareOperatingCommand(1, cmd, nil, now)
	if e != nil || len(changes) != 1 || changes[0].After.State != "repair" {
		t.Fatalf("create: %+v %v", changes, e)
	}
	old := changes[0].After
	old.ID = 1
	old.Revision = 1
	ref := PassportID(9223372036854775807)
	ptr := &ref
	old.WorkRef = &ptr
	cmd.Action = "correct"
	cmd.IntervalID = &old.ID
	rev := PassportRevision(1)
	cmd.ExpectedIntervalRevision = &rev
	cmd.Data = OperatingCommandData{State: Field[OperatingState]{Present: true, Value: "idle"}, ConfirmContinuing: Field[bool]{Present: true, Value: true}}
	changes, e = PrepareOperatingCommand(1, cmd, []OperatingInterval{old}, now)
	if e != nil || changes[0].After.WorkRef == nil || **changes[0].After.WorkRef != ref {
		t.Fatalf("omission lost ref: %+v %v", changes, e)
	}
	cmd.Action = "close"
	cmd.Data = OperatingCommandData{EffectiveAt: Field[OperatingTime]{Present: true, Value: now}}
	changes, e = PrepareOperatingCommand(1, cmd, []OperatingInterval{old}, now)
	if e != nil || changes[0].After.EffectiveTo == nil {
		t.Fatalf("close: %v", e)
	}
	cmd.Action = "void"
	cmd.Data = OperatingCommandData{}
	changes, e = PrepareOperatingCommand(1, cmd, []OperatingInterval{old}, now)
	if e != nil || changes[0].After.Validity != "voided" || changes[0].Before == nil {
		t.Fatalf("void: %v", e)
	}
	cmd.Action = "transition"
	cmd.IntervalID = nil
	cmd.ExpectedIntervalRevision = nil
	cmd.Data = OperatingCommandData{State: Field[OperatingState]{Present: true, Value: "operating"}, EffectiveAt: Field[OperatingTime]{Present: true, Value: now}, ConfirmContinuing: Field[bool]{Present: true, Value: true}}
	changes, e = PrepareOperatingCommand(1, cmd, []OperatingInterval{old}, now)
	if e != nil || len(changes) != 2 || changes[0].After.EffectiveTo == nil {
		t.Fatalf("transition: %v", e)
	}
}
func TestOperatingPermissionClosure(t *testing.T) {
	a := AuthorizationSnapshot{Active: true, Permissions: []Permission{"wells.read", "operating_reports.read", "operating_states.update", "operating_reports.export"}, Organization: &OrganizationScope{Kind: "organization"}, LegacyScope: AccessScope{Funds: []string{"operational"}}}
	if e := a.Require("operating_states.update", "operating_reports.export"); e != nil {
		t.Fatal(e)
	}
	a.Permissions = []Permission{"operating_states.update"}
	if e := a.Require("operating_states.update"); e == nil {
		t.Fatal("missing closure accepted")
	}
	for _, role := range []string{"admin", "viewer", "technologist"} {
		for _, key := range BuiltinAccessPermissions(role) {
			if key == "operating_reports.read" || key == "operating_states.update" || key == "operating_reports.export" {
				t.Fatal("automatic grant")
			}
		}
	}
}
func TestOperatingOffsetAndSortRoundtrip(t *testing.T) {
	for _, s := range []string{"2026-11-01T00:00:00+24:00", "2026-11-01T00:00:00+00:60"} {
		if _, e := ParseOperatingTime(s); e == nil {
			t.Fatalf("invalid offset accepted %s", s)
		}
	}
	now := time.Now().UTC()
	q := OperatingQuery{Mode: "current", Query: TableQuery{Version: 1, Sort: []TableSort{{Field: "state", Direction: "asc"}, {Field: "well_number", Direction: "desc"}}}}
	q, e := NormalizeOperatingQuery(q, now)
	if e != nil || len(q.Query.Sort) != 3 {
		t.Fatal(e)
	}
	if _, e = NormalizeOperatingQuery(q, now); e != nil {
		t.Fatal("normalized query cannot roundtrip", e)
	}
	q.Query.Sort = []TableSort{{Field: "state", Direction: "asc"}, {Field: "well_number", Direction: "asc"}, {Field: "ngdu_name", Direction: "asc"}}
	if _, e = NormalizeOperatingQuery(q, now); e == nil {
		t.Fatal("three non-ID sorts accepted")
	}
}
func TestOperatingCurrentAssertionRejectsOverlap(t *testing.T) {
	from := opTime("2026-11-01T00:00:00Z")
	intervals := []OperatingInterval{{ID: 1, WellID: 1, State: "operating", Validity: "recorded", EffectiveFrom: from}, {ID: 2, WellID: 1, State: "repair", Validity: "recorded", EffectiveFrom: from}}
	if _, e := OperatingCurrentAssertion(intervals, false); e == nil {
		t.Fatal("multiple current assertions accepted")
	}
	current, e := OperatingCurrentAssertion(intervals[:1], false)
	if e != nil || current.ID != 1 || !current.WorkRefRedacted {
		t.Fatal("single current assertion", e)
	}
	current, e = OperatingCurrentAssertion(nil, false)
	if e != nil || current != nil {
		t.Fatal("gap fabricated an assertion")
	}
}
