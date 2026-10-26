package domain

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func workTestRow() WorkMutation {
	return WorkMutation{RowKey: "r", Action: "create", WellID: 1, ExpectedWellRevision: 1, SourceNamespace: "archive", SourceRecordKey: "doc-1", Kind: Field[string]{Present: true, Value: "repair"}, Description: Field[string]{Present: true, Value: "Ремонт"}}
}
func TestWorkCreateBusinessDedupBeforePassportBasis(t *testing.T) {
	m := workTestRow()
	m.Intent = "apply_replacement"
	fp, err := WorkCreateFingerprint(m)
	if err != nil {
		t.Fatal(err)
	}
	old := WorkRecord{ID: 1, WellID: 1, Revision: 4, State: "voided", SourceNamespace: "archive", SourceRecordKey: "doc-1", CreateFingerprint: fp}
	m.ExpectedWellRevision = 99
	p, err := PrepareWorkChanges(WorkChangeSet{SchemaVersion: WorkSchemaVersion, Rows: []WorkMutation{m}}, WorkBasis{Records: []WorkRecord{old}}, "2026-10-26")
	if err != nil || p.UnchangedCount != 1 || len(p.Passport.Diff) != 0 {
		t.Fatalf("business repeat must bypass current basis: %+v %v", p, err)
	}
	m.Description.Value = "Иное"
	_, err = PrepareWorkChanges(WorkChangeSet{SchemaVersion: WorkSchemaVersion, Rows: []WorkMutation{m}}, WorkBasis{Records: []WorkRecord{old}}, "2026-10-26")
	if err == nil {
		t.Fatal("altered identity accepted")
	}
}
func TestWorkReservedPassportNamespace(t *testing.T) {
	m := workTestRow()
	m.SourceNamespace = "passport:1"
	_, err := PrepareWorkChanges(WorkChangeSet{SchemaVersion: WorkSchemaVersion, Rows: []WorkMutation{m}}, WorkBasis{}, "2026-10-26")
	if err == nil {
		t.Fatal("reserved CREATE accepted")
	}
}

func TestWorkAppliedEffectSurvivesDocumentCorrection(t *testing.T) {
	oldID := PassportID(11)
	newID := PassportID(12)
	component := PassportID(21)
	initial := workTestRow()
	initial.Intent = "apply_replacement"
	initial.Kind.Value = "replacement"
	initial.Equipment = &WorkEquipmentPatch{Slot: "pump", TargetInstallationID: &oldID}
	initial.Replacement = &PassportMutation{WellID: 1, ExpectedWellRevision: 1, ExpectedPassportRevision: 1, Slot: "pump", Action: "replace", ComponentID: &component, InstallationID: &oldID}
	fingerprint, e := WorkCreateFingerprint(initial)
	if e != nil {
		t.Fatal(e)
	}
	old := WorkRecord{ID: 7, WellID: 1, Revision: 1, State: "recorded", SourceNamespace: "archive", SourceRecordKey: "doc-1", Origin: "work_record", Effect: "applied_replacement", WorkContent: WorkContent{Kind: "replacement", Description: "Замена"}, Equipment: &WorkEquipment{Slot: "pump", TargetInstallationID: &oldID, OldInstallationID: &oldID, NewInstallationID: &newID}, CreateFingerprint: fingerprint}
	basis := WorkBasis{Records: []WorkRecord{old}, Passports: []PassportBasis{{Well: Well{ID: 1, Revision: 1}, Revision: 2, Installations: []PassportInstallation{{ID: &oldID, Slot: "pump", Status: "closed"}, {ID: &newID, Slot: "pump", Status: "current", PredecessorID: &oldID}}}}}
	correction := WorkMutation{RowKey: "correct", Action: "correct", WorkID: &old.ID, ExpectedRevision: 1, WellID: 1, ExpectedWellRevision: 1, SourceNamespace: old.SourceNamespace, SourceRecordKey: old.SourceRecordKey, Description: Field[string]{Present: true, Value: "Уточнённое описание"}, Reason: "Уточнение"}
	p, e := PrepareWorkChanges(WorkChangeSet{SchemaVersion: WorkSchemaVersion, Rows: []WorkMutation{correction}}, basis, "2026-10-26")
	if e != nil || len(p.Diff) != 1 {
		t.Fatal(p, e)
	}
	if p.Diff[0].After.Effect != "applied_replacement" {
		t.Fatalf("documentary correction changed physical effect: %s", p.Diff[0].After.Effect)
	}
	basis.Records = []WorkRecord{p.Diff[0].After}
	correction.ExpectedRevision = 2
	correction.Kind = Field[string]{Present: true, Value: "repair"}
	p, e = PrepareWorkChanges(WorkChangeSet{SchemaVersion: WorkSchemaVersion, Rows: []WorkMutation{correction}}, basis, "2026-10-26")
	if e != nil {
		t.Fatal(e)
	}
	blocked := false
	for _, issue := range p.Issues {
		if issue.Code == "applied_fields_immutable" {
			blocked = true
		}
	}
	if !blocked {
		t.Fatal("physical correction bypassed immutable applied guard")
	}
	correction.Kind = Field[string]{}
	correction.Action = "void"
	p, e = PrepareWorkChanges(WorkChangeSet{SchemaVersion: WorkSchemaVersion, Rows: []WorkMutation{correction}}, basis, "2026-10-26")
	if e != nil {
		t.Fatal(e)
	}
	warned := false
	for _, issue := range p.Issues {
		if issue.Code == "passport_preserved" {
			warned = true
		}
	}
	if !warned || p.Diff[0].After.Effect != "applied_replacement" {
		t.Fatal("void lost physical preservation warning", p)
	}
}

func TestWorkReplacementReasonUnicodeBoundary(t *testing.T) {
	for _, n := range []int{500, 501, 512, 513} {
		t.Run(stringID(PassportID(n)), func(t *testing.T) {
			m := workTestRow()
			m.ExpectedWellRevision = 2
			m.Intent = "apply_replacement"
			m.Kind.Value = "replacement"
			m.Description.Value = strings.Repeat("Я", 499) + strings.Repeat("🔧", n-499)
			m.CompletedOn = Field[PassportDate]{Present: true, Value: "2026-10-24"}
			m.Equipment = &WorkEquipmentPatch{Slot: "pump"}
			replacement := passportCommand("replace")
			replacement.Model = Field[string]{Present: true, Value: "Новый"}
			m.Replacement = &replacement
			p, e := PrepareWorkChanges(WorkChangeSet{SchemaVersion: WorkSchemaVersion, Rows: []WorkMutation{m}}, WorkBasis{Passports: []PassportBasis{passportBasis()}}, "2026-10-26")
			if e != nil {
				t.Fatal(e)
			}
			errors := false
			for _, issue := range p.Issues {
				if issue.Severity == "error" {
					errors = true
				}
			}
			if n == 513 {
				if !errors {
					t.Fatal("description513 accepted")
				}
				return
			}
			if errors {
				t.Fatal(p.Issues)
			}
			want := m.Description.Value
			if n > 500 {
				want = strings.Repeat("Я", 499) + "…"
			}
			if p.ChangeSet.Rows[0].Replacement.ChangeReason != want || p.Passport.ChangeSet.Rows[0].ChangeReason != want || p.Diff[0].After.Description != m.Description.Value || utf8.RuneCountInString(want) != 500 {
				t.Fatal("preview or fact mismatch", p)
			}
			if m.Replacement.ChangeReason != "Уточнение" {
				t.Fatal("input mutated")
			}
		})
	}
	direct := passportCommand("replace")
	direct.ChangeReason = strings.Repeat("🔧", 501)
	direct.Model = Field[string]{Present: true, Value: "Новый"}
	if !passportHasIssue(passportPrepare(t, direct, passportBasis()), "field_not_allowed") {
		t.Fatal("direct passport limit bypassed")
	}
}
