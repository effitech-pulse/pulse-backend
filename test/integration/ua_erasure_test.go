package integration

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestUAErasePendingDurableCleanupAndSources(t *testing.T) {
	p, r, ctx, usage, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	uaProductSeedUses(t, p, today.AddDate(0, 0, -1), 5)
	// The independent audit account is not the subject being erased.
	operatorCtx := uaMaintenanceContext(t, p, r, ctx, 2)
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.PatchWell(ctx, 1, domain.WellPatch{Responsible: domain.Field[string]{Present: true, Value: "Synthetic preserved source"}}); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE well_event SET ua_origin=decode('ff','hex');INSERT INTO ua_task(creator_id,assignee_id,visibility,title,description,due_date,org_kind,app_scope,cohort_version)VALUES(1,1,'personal','Private subject text','private','2026-11-05','organization','research',''),(1,2,'managed','Subject managed text','private','2026-11-05','organization','research','');INSERT INTO ua_task_event(task_id,revision,actor_id,action,after_state)SELECT task_id,1,1,'create','{"status":"assigned","assignee":{"account_id":"1","display_name":"Synthetic"},"title":"Private subject text","description":"private"}'::jsonb FROM ua_task`); e != nil {
		t.Fatal(e)
	}
	in := domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(71001), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: 1}
	// Marker-only cannot authorize a maintenance operation on another repository instance.
	untrusted := postgres.New(p)
	if _, e = untrusted.BeginUAErase(domain.WithUAOperator(ctx, 2), in, now); e == nil {
		t.Fatal("marker-only operator")
	}
	receipt, e := operator.EraseSubject(operatorCtx, in)
	if e != nil {
		t.Fatal(e)
	}
	if receipt.Watermark.Sequence != 1 || receipt.Complete {
		t.Fatal(receipt)
	}
	if _, e = usage.Product(ctx, 28); e == nil {
		t.Fatal("erased principal still reading")
	}
	replay, e := operator.EraseSubject(operatorCtx, in)
	if e != nil || replay.Watermark != receipt.Watermark || replay.Generation != receipt.Generation {
		t.Fatal("erase replay", e)
	}
	for i := 0; i < 100; i++ {
		v, e := r.SweepUA(operatorCtx, now, 37)
		if e != nil {
			t.Fatal(e)
		}
		if v.Changed > 37 {
			t.Fatal("unbounded erasure")
		}
		if !v.More {
			break
		}
	}
	var remaining int
	if e = p.QueryRow(ctx, `SELECT(SELECT count(*)FROM ua_intent WHERE subject_id=1)+(SELECT count(*)FROM ua_eligibility_day WHERE subject_id=1)+(SELECT count(*)FROM ua_source_fact WHERE actor_account_id=1)+(SELECT count(*)FROM ua_task WHERE visibility='personal' AND(creator_id=1 OR assignee_id=1))+(SELECT count(*)FROM ua_erasure_work WHERE subject_id=1 AND completed_at IS NULL)`).Scan(&remaining); e != nil || remaining != 0 {
		t.Fatal("subject cleanup", remaining, e)
	}
	var source, origin bool
	if e = p.QueryRow(ctx, `SELECT count(*)=1,bool_and(ua_origin IS NULL)FROM well_event`).Scan(&source, &origin); e != nil || !source || !origin {
		t.Fatal("source lost/malformed origin retained", e)
	}
	var managed []byte
	if e = p.QueryRow(ctx, `SELECT to_jsonb(t)FROM ua_task t WHERE visibility='managed'`).Scan(&managed); e != nil {
		t.Fatal(e)
	}
	var skeleton struct {
		Assignee    int64  `json:"assignee_id"`
		Creator     *int64 `json:"creator_id"`
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if e = json.Unmarshal(managed, &skeleton); e != nil || skeleton.Assignee != 2 || skeleton.Creator != nil || skeleton.Description != "" || skeleton.Title != "Участник удалён" {
		t.Fatal("other assignee skeleton", e)
	}
	var events string
	if e = p.QueryRow(ctx, `SELECT coalesce(string_agg(after_state::text,''),'')FROM ua_task_event`).Scan(&events); e != nil || strings.Contains(events, "Private subject") || strings.Contains(events, "Synthetic") {
		t.Fatal("historical subject text retained", e)
	}
	// A late trusted source cannot retain fresh-looking UA origin after a completed erase.
	late, _ := json.Marshal(domain.UAOutcomeOrigin{IntentID: uaReq(71200), SubjectID: 1, Action: "well_card.save_metadata", AcceptedAt: today.AddDate(0, 0, -1), CohortID: "pilot", AppScope: "research", PolicyVersion: "p1"})
	if _, e = p.Exec(ctx, `UPDATE well_event SET ua_origin=$1`, late); e != nil {
		t.Fatal(e)
	}
	if _, e = r.SweepUA(operatorCtx, now, 37); e != nil {
		t.Fatal(e)
	}
	if e = p.QueryRow(ctx, `SELECT bool_and(ua_origin IS NULL)FROM well_event`).Scan(&origin); e != nil || !origin {
		t.Fatal("late erased source origin survived", e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_user(id,login,name,password_hash,role,scope)VALUES(1,'reused','reused','unused','viewer','{"funds":["operational"]}')`); e == nil {
		t.Fatal("subject ID reuse")
	}
}

type uaUnavailableDeletionLedger struct{ *ualedger.Ledger }

func (l uaUnavailableDeletionLedger) Append(context.Context, domain.UADeletionEntry) (domain.UALedgerWatermark, error) {
	return domain.UALedgerWatermark{}, errors.New("synthetic fsync failure")
}
func TestUAEraseLedgerFailureKeepsPendingExcluded(t *testing.T) {
	p, r, ctx, usage, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	operatorCtx := uaMaintenanceContext(t, p, r, ctx, 2)
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	operator, e := service.NewUAOperator(r, uaUnavailableDeletionLedger{ledger}, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	in := domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(71002), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: 1}
	if out, e := operator.EraseSubject(operatorCtx, in); e == nil || out.Generation != 0 {
		t.Fatal("failed durable append acknowledged", out, e)
	}
	var pending bool
	if e = p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=1 AND applied_watermark=0)AND NOT EXISTS(SELECT 1 FROM ua_operator_command WHERE request_id=$1::uuid AND receipt IS NOT NULL)`, in.RequestID).Scan(&pending); e != nil || !pending {
		t.Fatal("pending exclusion missing", e)
	}
	if _, e = usage.Product(ctx, 28); e == nil {
		t.Fatal("pending subject reading")
	}
}
