package domain

import "testing"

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
