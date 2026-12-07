package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func workFixture(t *testing.T) (*pgxpool.Pool, *postgres.Repository, context.Context) {
	t.Helper()
	p, r, ctx := equipmentFixture(t)
	_, e := p.Exec(ctx, `INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['work_records.read','work_records.update','work_records.import','work_records.export','work_records.history.read'])k WHERE name='equipment-test'`)
	if e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	id := int64(1)
	ctx = domain.WithRBACMode(domain.WithPrincipal(ctx, domain.Principal{Authenticated: true, Mechanism: "session", AccountID: &id, Authorization: &a}), domain.RBACEnforce)
	if _, e = r.SetWorkActivation(ctx, uuid.NewString(), "active"); e != nil {
		t.Fatal(e)
	}
	return p, r, ctx
}
func workFact() domain.WorkMutation {
	return domain.WorkMutation{RowKey: "r", Action: "create", Intent: "historical_fact", WellID: 1, ExpectedWellRevision: 1, SourceNamespace: "archive", SourceRecordKey: "doc-1", Kind: domain.Field[string]{Present: true, Value: "repair"}, Description: domain.Field[string]{Present: true, Value: "Ремонт"}}
}
func workPrepare(t *testing.T, r *postgres.Repository, ctx context.Context, m domain.WorkMutation) domain.WorkPreview {
	t.Helper()
	v, e := r.PrepareWork(ctx, equipmentPolicy, domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{m}}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func workCommit(t *testing.T, r *postgres.Repository, ctx context.Context, v domain.WorkPreview) domain.WorkReceipt {
	t.Helper()
	out, e := r.CommitWork(ctx, equipmentPolicy, domain.WorkCommitRequest{PreviewID: v.ID, Digest: v.Digest, AcknowledgeWarnings: true, IdempotencyKey: uuid.NewString()}, "2026-10-26")
	if e != nil {
		t.Fatal(e)
	}
	return out
}
func workApply(t *testing.T, r *postgres.Repository, ctx context.Context) domain.WorkMutation {
	t.Helper()
	m := equipmentRegister(1)
	m.InstalledOn = domain.Field[domain.PassportDate]{Present: true, Value: "2026-10-20"}
	equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(m)))
	v, e := r.ReadPassport(ctx, equipmentPolicy, 1)
	if e != nil {
		t.Fatal(e)
	}
	row := workFact()
	row.Intent = "apply_replacement"
	row.Kind.Value = "replacement"
	row.CompletedOn = domain.Field[domain.PassportDate]{Present: true, Value: "2026-10-24"}
	row.Equipment = &domain.WorkEquipmentPatch{Slot: "pump"}
	row.Replacement = &domain.PassportMutation{WellID: 1, ExpectedWellRevision: 1, ExpectedPassportRevision: v.Revision, Slot: "pump", Action: "replace", ComponentID: v.Slots[0].ComponentID, InstallationID: v.Slots[0].ID}
	row.Replacement.Model = domain.Field[string]{Present: true, Value: "Новый"}
	return row
}
func TestWorkCreateBusinessDedupBeforePassportBasis(t *testing.T) {
	p, r, ctx := workFixture(t)
	m := workApply(t, r, ctx)
	first := workCommit(t, r, ctx, workPrepare(t, r, ctx, m))
	m.ExpectedWellRevision = 999
	m.Replacement.ExpectedPassportRevision = 999
	v := workPrepare(t, r, ctx, m)
	if v.UnchangedCount != 1 || v.ChangedCount != 0 || len(v.PassportDiff) != 0 {
		t.Fatalf("dedup %+v", v)
	}
	again := workCommit(t, r, ctx, v)
	if again.Rows[0].Work.ID != first.Rows[0].Work.ID || equipmentCount(t, p, "work_record") != 1 || equipmentCount(t, p, "equipment_passport_event") != 2 {
		t.Fatal("duplicate effects")
	}
	m.Description.Value = "Иная работа"
	_, e := r.PrepareWork(ctx, equipmentPolicy, domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{m}}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
	equipmentKind(t, e, domain.Duplicate)
}
func TestWorkReplacementVoidPreservesPassport(t *testing.T) {
	p, r, ctx := workFixture(t)
	receipt := workCommit(t, r, ctx, workPrepare(t, r, ctx, workApply(t, r, ctx)))
	w := receipt.Rows[0].Work
	m := workFact()
	m.Action = "void"
	m.WorkID = &w.ID
	m.ExpectedRevision = w.Revision
	m.Reason = "Ошибка документа"
	v := workPrepare(t, r, ctx, m)
	if !strings.Contains(fmt.Sprint(v.Issues), "passport_preserved") {
		t.Fatal("missing warning")
	}
	out := workCommit(t, r, ctx, v)
	view, e := r.ReadPassport(ctx, equipmentPolicy, 1)
	if e != nil || view.Revision != 2 || view.Slots[0].Status != "current" || !out.Rows[0].PassportPreserved || equipmentCount(t, p, "equipment_passport_event") != 2 {
		t.Fatalf("void changed passport %+v %v", view, e)
	}
}
func TestWorkSameDayReplacementRejected(t *testing.T) {
	p, r, ctx := workFixture(t)
	m := workApply(t, r, ctx)
	m.CompletedOn.Value = "2026-10-20"
	v := workPrepare(t, r, ctx, m)
	_, e := r.CommitWork(ctx, equipmentPolicy, domain.WorkCommitRequest{PreviewID: v.ID, Digest: v.Digest, IdempotencyKey: uuid.NewString(), AcknowledgeWarnings: true}, "2026-10-26")
	if e == nil || equipmentCount(t, p, "work_record") != 0 || equipmentCount(t, p, "equipment_passport_event") != 1 {
		t.Fatal("same day applied")
	}
}
func TestWorkReceiptRetryAfterPayloadRetirement(t *testing.T) {
	p, r, ctx := workFixture(t)
	v := workPrepare(t, r, ctx, workFact())
	in := domain.WorkCommitRequest{PreviewID: v.ID, Digest: v.Digest, AcknowledgeWarnings: true, IdempotencyKey: uuid.NewString()}
	first, e := r.CommitWork(ctx, equipmentPolicy, in, "2026-10-26")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE work_preview SET expires_at=clock_timestamp()-interval '1 day'`); e != nil {
		t.Fatal(e)
	}
	again, e := r.CommitWork(ctx, equipmentPolicy, in, "2026-10-26")
	if e != nil || again.ID != first.ID {
		t.Fatalf("durable retry %v", e)
	}
	in.IdempotencyKey = uuid.NewString()
	_, e = r.CommitWork(ctx, equipmentPolicy, in, "2026-10-26")
	equipmentKind(t, e, domain.Duplicate)
	if equipmentCount(t, p, "work_record") != 1 {
		t.Fatal("duplicate")
	}
}
func TestWorkCompoundRollbackAtEveryWrite(t *testing.T) {
	for _, table := range []string{"equipment_passport_component", "equipment_passport_installation", "equipment_passport_event", "work_record", "work_record_equipment_link", "work_receipt", "work_record_event"} {
		t.Run(table, func(t *testing.T) {
			p, r, ctx := workFixture(t)
			m := workApply(t, r, ctx)
			v := workPrepare(t, r, ctx, m)
			if _, e := p.Exec(ctx, `CREATE FUNCTION fail_work_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected'; END $$; CREATE TRIGGER fail_write BEFORE INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION fail_work_write()`); e != nil {
				t.Fatal(e)
			}
			_, e := r.CommitWork(ctx, equipmentPolicy, domain.WorkCommitRequest{PreviewID: v.ID, Digest: v.Digest, IdempotencyKey: uuid.NewString(), AcknowledgeWarnings: true}, "2026-10-26")
			if e == nil {
				t.Fatal("fault succeeded")
			}
			for name, want := range map[string]int{"work_record": 0, "work_receipt": 0, "work_record_event": 0, "work_record_equipment_link": 0, "equipment_passport_event": 1, "equipment_passport_component": 1, "equipment_passport_installation": 1, "equipment_passport_receipt": 1} {
				if got := equipmentCount(t, p, name); got != want {
					t.Fatalf("%s got%d want%d", name, got, want)
				}
			}
			view, e := r.ReadPassport(ctx, equipmentPolicy, 1)
			if e != nil || view.Revision != 1 {
				t.Fatalf("revision %+v %v", view, e)
			}
			if _, e = r.ReadWorkPreview(ctx, equipmentPolicy, v.ID); e != nil {
				t.Fatal("preview consumed on rollback", e)
			}
		})
	}
}
func TestWorkReservedPassportNamespace(t *testing.T) {
	p, r, ctx := workFixture(t)
	m := workFact()
	m.SourceNamespace = "passport:1"
	_, e := r.PrepareWork(ctx, equipmentPolicy, domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{m}}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
	equipmentKind(t, e, domain.Invalid)
	if equipmentCount(t, p, "work_record") != 0 {
		t.Fatal("reserved created")
	}
	apply := workApply(t, r, ctx)
	pv := equipmentPreview(t, r, ctx, equipmentRows(*apply.Replacement)) // add date/reason on the public passport path
	_ = r.CancelPassportPreview(ctx, equipmentPolicy, pv.ID)
	pm := *apply.Replacement
	pm.RowKey = "replace"
	pm.ReplacementOn = apply.CompletedOn
	pm.ChangeReason = "Замена"
	pr := equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(pm)))
	if equipmentCount(t, p, "work_record") != 1 {
		t.Fatal("derived fact missing")
	}
	var raw []byte
	if e = p.QueryRow(ctx, `SELECT payload FROM work_record`).Scan(&raw); e != nil {
		t.Fatal(e)
	}
	var w domain.WorkRecord
	if e = json.Unmarshal(raw, &w); e != nil {
		t.Fatal(e)
	}
	if w.Origin != "passport_replace" || w.Equipment.PassportEventID == nil || pr.ChangedCount != 1 {
		t.Fatalf("derived %+v", w)
	}
	m = workFact()
	m.Action = "correct"
	m.WorkID = &w.ID
	m.ExpectedRevision = w.Revision
	m.SourceNamespace = w.SourceNamespace
	m.SourceRecordKey = w.SourceRecordKey
	m.Kind = domain.Field[string]{}
	m.Description = domain.Field[string]{}
	m.Reason = "Проверка"
	v := workPrepare(t, r, ctx, m)
	if v.UnchangedCount != 1 {
		t.Fatalf("derived roundtrip %+v", v)
	}
	m.SourceRecordKey = "other"
	_, e = r.PrepareWork(ctx, equipmentPolicy, domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{m}}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
	equipmentKind(t, e, domain.Duplicate)
}
func TestWorkActivationGenerationAndDeferredGuard(t *testing.T) {
	p, r, ctx := workFixture(t)
	v := workPrepare(t, r, ctx, workFact())
	if _, e := r.SetWorkActivation(ctx, uuid.NewString(), "writes_paused"); e != nil {
		t.Fatal(e)
	}
	_, e := r.CommitWork(ctx, equipmentPolicy, domain.WorkCommitRequest{PreviewID: v.ID, Digest: v.Digest, IdempotencyKey: uuid.NewString(), AcknowledgeWarnings: true}, "2026-10-26")
	equipmentKind(t, e, domain.Unavailable)
	if _, e = r.SetWorkActivation(ctx, uuid.NewString(), "active"); e != nil {
		t.Fatal(e)
	}
	_, e = r.CommitWork(ctx, equipmentPolicy, domain.WorkCommitRequest{PreviewID: v.ID, Digest: v.Digest, IdempotencyKey: uuid.NewString(), AcknowledgeWarnings: true}, "2026-10-26")
	equipmentKind(t, e, domain.Duplicate)
	if equipmentCount(t, p, "work_record") != 0 {
		t.Fatal("stale preview committed")
	}
}

func TestWorkCurrentAuthorityAndArchivedFacts(t *testing.T) {
	p, r, ctx := workFixture(t)
	m := workFact()
	v := workPrepare(t, r, ctx, m)
	receipt := workCommit(t, r, ctx, v)
	if _, e := p.Exec(ctx, `UPDATE well SET archived_at=clock_timestamp() WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	m.SourceRecordKey = "archive-2"
	m.ExpectedWellRevision = 1
	workCommit(t, r, ctx, workPrepare(t, r, ctx, m))
	if _, e := p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='work_records.update'`); e != nil {
		t.Fatal(e)
	}
	_, e := r.ReadWorkReceipt(ctx, equipmentPolicy, receipt.ID)
	equipmentKind(t, e, domain.Forbidden)
}
func TestWorkDeferredGuardRejectsLoneReplace(t *testing.T) {
	p, r, ctx := workFixture(t)
	m := equipmentRegister(1)
	equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(m)))
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	_, e = tx.Exec(ctx, `INSERT INTO equipment_passport_event(passport_id,well_id,revision,receipt_id,row_key,action,slot,recorded_at,actor_id,actor_name,source,reason,diff,payload) SELECT passport_id,well_id,revision,receipt_id,'guard','replace',slot,recorded_at,actor_id,actor_name,source,reason,diff,payload FROM equipment_passport_event LIMIT 1`)
	if e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e == nil {
		t.Fatal("lone replace bypassed deferred guard")
	}
	if equipmentCount(t, p, "equipment_passport_event") != 1 {
		t.Fatal("guard persisted")
	}
}

func TestWorkContractFixtures(t *testing.T) {
	dir := os.Getenv("WORK_CONTRACT_DIR")
	if dir == "" {
		t.Skip("WORK_CONTRACT_DIR not configured")
	}
	_, r, ctx := workFixture(t)
	m := workApply(t, r, ctx)
	v := workPrepare(t, r, ctx, m)
	receipt := workCommit(t, r, ctx, v)
	detail, e := r.ReadWork(ctx, equipmentPolicy, receipt.Rows[0].Work.ID)
	if e != nil {
		t.Fatal(e)
	}
	history, e := r.WorkHistory(ctx, equipmentPolicy, detail.ID, domain.TableRequest{PageSize: 25})
	if e != nil {
		t.Fatal(e)
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	for name, value := range map[string]any{"manual-command": domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{m}}, "apply-preview": v, "apply-receipt": receipt, "detail": detail, "history": history.Items, "redacted-detail": domain.RedactWorkEquipment(detail, false)} {
		raw, e := json.MarshalIndent(value, "", "  ")
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(dir, name+".json"), append(raw, '\n'), 0600); e != nil {
			t.Fatal(e)
		}
	}
}

func TestWorkSharedPreviewQuotaAndGC(t *testing.T) {
	p, r, ctx := workFixture(t)
	v := workPrepare(t, r, ctx, workFact())
	pv := equipmentPreview(t, r, ctx, equipmentRows(equipmentRegister(2)))
	m := workFact()
	m.SourceRecordKey = "second"
	_, e := r.PrepareWork(ctx, equipmentPolicy, domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{m}}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
	equipmentKind(t, e, domain.Limited)
	if e = r.CancelPassportPreview(ctx, equipmentPolicy, pv.ID); e != nil {
		t.Fatal(e)
	}
	v2 := workPrepare(t, r, ctx, m)
	if e = r.CancelWorkPreview(ctx, equipmentPolicy, v2.ID); e != nil {
		t.Fatal(e)
	}
	receipt := workCommit(t, r, ctx, v)
	if _, e = p.Exec(ctx, `UPDATE work_preview SET expires_at=clock_timestamp()-interval '1 day'`); e != nil {
		t.Fatal(e)
	}
	if e = r.PurgeExpiredWorkPreviews(ctx); e != nil {
		t.Fatal(e)
	}
	var n int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM work_preview WHERE payload IS NOT NULL`).Scan(&n); e != nil || n != 0 {
		t.Fatal("private payload retained", n, e)
	}
	if _, e = r.ReadWorkReceipt(ctx, equipmentPolicy, receipt.ID); e != nil {
		t.Fatal("GC deleted receipt", e)
	}
	if equipmentCount(t, p, "work_record_event") != 1 {
		t.Fatal("GC deleted history")
	}
}

func TestWorkApplyRejectsConflictingEquipmentReference(t *testing.T) {
	p, r, ctx := workFixture(t)
	m := workApply(t, r, ctx)
	other := domain.PassportID(999)
	m.Equipment.TargetInstallationID = &other
	v := workPrepare(t, r, ctx, m)
	_, e := r.CommitWork(ctx, equipmentPolicy, domain.WorkCommitRequest{PreviewID: v.ID, Digest: v.Digest, IdempotencyKey: uuid.NewString(), AcknowledgeWarnings: true}, "2026-10-26")
	equipmentKind(t, e, domain.Duplicate)
	if equipmentCount(t, p, "work_record") != 0 || equipmentCount(t, p, "equipment_passport_event") != 1 {
		t.Fatal("conflicting target partially committed")
	}
}

func TestWorkAppliedEffectSurvivesDocumentCorrection(t *testing.T) {
	p, r, ctx := workFixture(t)
	m := workApply(t, r, ctx)
	m.Equipment.TargetInstallationID = m.Replacement.InstallationID
	created := workCommit(t, r, ctx, workPrepare(t, r, ctx, m))
	w := created.Rows[0].Work
	correct := domain.WorkMutation{RowKey: "correct", Action: "correct", WorkID: &w.ID, ExpectedRevision: 1, WellID: w.WellID, ExpectedWellRevision: 1, SourceNamespace: w.SourceNamespace, SourceRecordKey: w.SourceRecordKey, Description: domain.Field[string]{Present: true, Value: "Уточнение описания"}, Reason: "Уточнение"}
	updated := workCommit(t, r, ctx, workPrepare(t, r, ctx, correct))
	if updated.Rows[0].Work.Effect != "applied_replacement" {
		t.Fatal("effect changed")
	}
	correct.ExpectedRevision = 2
	correct.Kind = domain.Field[string]{Present: true, Value: "repair"}
	preview := workPrepare(t, r, ctx, correct)
	_, e := r.CommitWork(ctx, equipmentPolicy, domain.WorkCommitRequest{PreviewID: preview.ID, Digest: preview.Digest, IdempotencyKey: uuid.NewString(), AcknowledgeWarnings: true}, "2026-10-26")
	equipmentKind(t, e, domain.Invalid)
	if e = r.CancelWorkPreview(ctx, equipmentPolicy, preview.ID); e != nil {
		t.Fatal(e)
	}
	correct.Kind = domain.Field[string]{}
	correct.Action = "void"
	preview = workPrepare(t, r, ctx, correct)
	found := false
	for _, i := range preview.Issues {
		if i.Code == "passport_preserved" {
			found = true
		}
	}
	if !found {
		t.Fatal("void warning lost")
	}
	receipt := workCommit(t, r, ctx, preview)
	if !receipt.Rows[0].PassportPreserved || equipmentCount(t, p, "equipment_passport_event") != 2 || equipmentCount(t, p, "work_record_event") != 3 {
		t.Fatal("document correction/void changed physical history")
	}
}

func TestWorkAppliedDescriptionBoundaryPreservesFullFact(t *testing.T) {
	for _, length := range []int{500, 501, 512} {
		t.Run(fmt.Sprint(length), func(t *testing.T) {
			p, r, ctx := workFixture(t)
			m := workApply(t, r, ctx)
			m.Description.Value = strings.Repeat("Я", 499) + strings.Repeat("🔧", length-499)
			m.Replacement.ChangeReason = "Замена по акту"
			v := workPrepare(t, r, ctx, m)
			for _, issue := range v.Issues {
				if issue.Severity == "error" {
					t.Fatalf("valid 512-character work rejected: %+v", issue)
				}
			}
			out := workCommit(t, r, ctx, v)
			if out.Rows[0].Work.Description != m.Description.Value || equipmentCount(t, p, "equipment_passport_event") != 2 {
				t.Fatal("full work fact or atomic replacement lost", out)
			}
			var reason string
			if err := p.QueryRow(ctx, `SELECT payload->>'reason' FROM equipment_passport_event WHERE revision=2`).Scan(&reason); err != nil {
				t.Fatal(err)
			}
			wantReason := m.Description.Value
			if length > 500 {
				wantReason = strings.Repeat("Я", 499) + "…"
			}
			if reason != wantReason || v.Commands.Rows[0].Replacement.ChangeReason != reason {
				t.Fatal("preview and persisted summary disagree")
			}
			original := out.Rows[0].Work.CreateFingerprint
			m.ExpectedWellRevision = 999
			m.Replacement.ExpectedPassportRevision = 999
			again := workPrepare(t, r, ctx, m)
			if again.UnchangedCount != 1 || again.ChangedCount != 0 {
				t.Fatal("business replay lost", again)
			}
			replay := workCommit(t, r, ctx, again)
			if replay.Rows[0].Work.CreateFingerprint != original || replay.Rows[0].Work.Description != m.Description.Value || equipmentCount(t, p, "equipment_passport_event") != 2 {
				t.Fatal("replay changed fact")
			}
			m.Description.Value = strings.Repeat("Я", 499) + strings.Repeat("🔧", length-500) + "Ю"
			_, err := r.PrepareWork(ctx, equipmentPolicy, domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{m}}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
			equipmentKind(t, err, domain.Duplicate)
			correction := workFact()
			correction.Kind = domain.Field[string]{}
			correction.Action = "correct"
			correction.WorkID = &out.Rows[0].Work.ID
			correction.ExpectedRevision = 1
			correction.Description.Value = "Уточнено"
			correction.Reason = "Уточнение документа"
			workCommit(t, r, ctx, workPrepare(t, r, ctx, correction))
			correction.Action = "void"
			correction.ExpectedRevision = 2
			workCommit(t, r, ctx, workPrepare(t, r, ctx, correction))
			var unchangedReason string
			if err := p.QueryRow(ctx, `SELECT payload->>'reason' FROM equipment_passport_event WHERE revision=2`).Scan(&unchangedReason); err != nil {
				t.Fatal(err)
			}
			if unchangedReason != reason || equipmentCount(t, p, "equipment_passport_event") != 2 {
				t.Fatal("documentary edit rewrote passport snapshot")
			}
		})
	}
}
