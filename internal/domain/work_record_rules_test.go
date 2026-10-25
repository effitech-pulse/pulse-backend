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
