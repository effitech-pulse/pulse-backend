package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func operatingFixtureDB(t *testing.T) (*postgres.Repository, context.Context, *pgxpool.Pool) {
	t.Helper()
	p := testDB(t)
	ctx := context.Background()
	_, e := p.Exec(ctx, `INSERT INTO well(ngdu,department)VALUES(0,0),(0,0);INSERT INTO auth_user(login,name,password_hash,role,scope,organization_scope)VALUES('operating','Иван','hash','viewer','{"funds":["operational"]}','{"kind":"organization","ngdu_id":null,"department_id":null}');INSERT INTO auth_role(name)VALUES('operating-test');INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['wells.read','operating_reports.read','operating_states.update','operating_reports.export'])k WHERE name='operating-test';INSERT INTO auth_user_role SELECT u.id,r.id FROM auth_user u CROSS JOIN auth_role r WHERE u.login='operating' AND r.name='operating-test'`)
	if e != nil {
		t.Fatal(e)
	}
	r := postgres.New(p)
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	id := int64(1)
	return r, domain.WithRBACMode(domain.WithPrincipal(ctx, domain.Principal{Authenticated: true, Mechanism: "session", AccountID: &id, Name: "Иван", Authorization: &a}), domain.RBACEnforce), p
}
func operatingFixture(t *testing.T) (*postgres.Repository, context.Context) {
	r, ctx, _ := operatingFixtureDB(t)
	return r, ctx
}
func operatingCreate() domain.OperatingCommand {
	from := domain.OperatingTime{Time: time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)}
	return domain.OperatingCommand{Action: "create", RequestID: uuid.NewString(), Reason: "Проверено", Data: domain.OperatingCommandData{State: domain.Field[domain.OperatingState]{Present: true, Value: "repair"}, EffectiveFrom: domain.Field[domain.OperatingTime]{Present: true, Value: from}, EffectiveTo: domain.Field[domain.OperatingTime]{Present: true, Null: true}, ConfirmContinuing: domain.Field[bool]{Present: true, Value: true}}}
}
func TestOperatingCommandsAuditAndRetry(t *testing.T) {
	r, ctx := operatingFixture(t)
	p := domain.OperatingPolicy{AppScope: "research"}
	cmd := operatingCreate()
	receipt, e := r.ApplyOperatingCommand(ctx, p, 1, cmd)
	if e != nil {
		t.Fatal(e)
	}
	if receipt.TimelineRevision != 1 || len(receipt.EventIDs) != 1 || len(receipt.Changes) != 1 {
		t.Fatalf("receipt: %+v", receipt)
	}
	retry, e := r.ApplyOperatingCommand(ctx, p, 1, cmd)
	if e != nil || retry.EventIDs[0] != receipt.EventIDs[0] {
		t.Fatalf("retry: %+v %v", retry, e)
	}
	cmd.Reason = "Другое"
	_, e = r.ApplyOperatingCommand(ctx, p, 1, cmd)
	equipmentKind(t, e, domain.Duplicate)
	cmd.RequestID = uuid.NewString()
	cmd.ExpectedTimelineRevision = 1
	cmd.Action = "transition"
	at := domain.OperatingTime{Time: time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)}
	cmd.Data = domain.OperatingCommandData{State: domain.Field[domain.OperatingState]{Present: true, Value: "operating"}, EffectiveAt: domain.Field[domain.OperatingTime]{Present: true, Value: at}, ConfirmContinuing: domain.Field[bool]{Present: true, Value: true}}
	transition, e := r.ApplyOperatingCommand(ctx, p, 1, cmd)
	if e != nil || transition.TimelineRevision != 2 || len(transition.EventIDs) != 2 {
		t.Fatalf("transition: %+v %v", transition, e)
	}
	history, e := r.ReadOperatingHistory(ctx, p, 1, receipt.Changes[0].After.ID, domain.OperatingHistoryRequest{PageSize: 50})
	if e != nil || len(history.Items) != 2 || history.Items[0].Before == nil {
		t.Fatalf("history: %+v %v", history, e)
	}
	page, e := r.ReadOperatingHistory(ctx, p, 1, receipt.Changes[0].After.ID, domain.OperatingHistoryRequest{PageSize: 1})
	if e != nil || page.NextCursor == nil {
		t.Fatalf("history firstpage: %+v %v", page, e)
	}
	next, e := r.ReadOperatingHistory(ctx, p, 1, receipt.Changes[0].After.ID, domain.OperatingHistoryRequest{PageSize: 1, Cursor: *page.NextCursor})
	if e != nil || len(next.Items) != 1 || next.NextCursor != nil {
		t.Fatalf("history continuation: %+v %v", next, e)
	}
	_, e = r.ReadOperatingHistory(ctx, p, 1, receipt.Changes[0].After.ID, domain.OperatingHistoryRequest{PageSize: 1, Cursor: *page.NextCursor + "\n"})
	equipmentKind(t, e, domain.Invalid)
	decoded, _ := base64.RawURLEncoding.DecodeString(*page.NextCursor)
	var cursor struct {
		Fingerprint string `json:"fingerprint"`
	}
	if e = json.Unmarshal(decoded, &cursor); e != nil {
		t.Fatal(e)
	}
	_, e = r.ReadOperatingHistory(ctx, p, 1, receipt.Changes[0].After.ID, domain.OperatingHistoryRequest{PageSize: 1, Cursor: domain.EncodeOperatingHistoryCursor(cursor.Fingerprint, 2)})
	equipmentKind(t, e, domain.Invalid)

}
func TestOperatingScopeAndArchive(t *testing.T) {
	r, ctx := operatingFixture(t)
	p := domain.OperatingPolicy{AppScope: "research"}
	from := domain.OperatingTime{Time: time.Now().UTC().Add(-24 * time.Hour)}
	to := domain.OperatingTime{Time: time.Now().UTC()}
	q := domain.OperatingQuery{Mode: "period", From: &from, To: &to}
	snapshot, e := r.ReadOperatingSnapshot(ctx, p, q)
	if e != nil || len(snapshot.Wells) != 2 {
		t.Fatalf("snapshot: %+v %v", snapshot, e)
	}
	if e = r.RevalidateOperatingGuard(ctx, p, snapshot.Guard); e != nil {
		t.Fatal(e)
	}
	_, e = r.ApplyOperatingCommand(ctx, p, 1, operatingCreate())
	if e != nil {
		t.Fatal(e)
	}
	if e = r.RevalidateOperatingGuard(ctx, p, snapshot.Guard); e == nil {
		t.Fatal("late write did not invalidate snapshot")
	}
}

func TestOperatingConcurrentOverlap(t *testing.T) {
	r, ctx := operatingFixture(t)
	policy := domain.OperatingPolicy{AppScope: "research"}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, e := r.ApplyOperatingCommand(ctx, policy, 1, operatingCreate())
			results <- e
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	success := 0
	for e := range results {
		if e == nil {
			success++
		} else {
			equipmentKind(t, e, domain.Duplicate)
		}
	}
	if success != 1 {
		t.Fatalf("successes %d", success)
	}
	cmd := operatingCreate()
	cmd.ExpectedTimelineRevision = 1
	_, e := r.ApplyOperatingCommand(ctx, policy, 1, cmd)
	equipmentKind(t, e, domain.Duplicate)
}
func TestOperatingHiddenWorkReference(t *testing.T) {
	r, ctx, pool := operatingFixtureDB(t)
	policy := domain.OperatingPolicy{AppScope: "research"}
	_, e := pool.Exec(ctx, `INSERT INTO auth_role_permission SELECT id,'work_records.read' FROM auth_role WHERE name='operating-test';INSERT INTO work_record(well_id,revision,state,source_namespace,source_record_key,origin,effect,kind,description,create_fingerprint,payload)VALUES(1,1,'recorded','fixture','1','work_record','none','repair','Запись','aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','{"id":"1","well_id":"1","revision":"1","state":"recorded"}')`)
	if e != nil {
		t.Fatal(e)
	}
	cmd := operatingCreate()
	cmd.Data.WorkRef = domain.Field[domain.PassportID]{Present: true, Value: 1}
	receipt, e := r.ApplyOperatingCommand(ctx, policy, 1, cmd)
	if e != nil {
		t.Fatal(e)
	}
	if receipt.Changes[0].After.WorkRef == nil {
		t.Fatal("missing allowed ref")
	}
	_, e = pool.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='work_records.read'`)
	if e != nil {
		t.Fatal(e)
	}
	retry, e := r.ApplyOperatingCommand(ctx, policy, 1, cmd)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(retry)
	if strings.Contains(string(raw), "work_ref\"") {
		t.Fatalf("ref leaked: %s", raw)
	}
	interval := receipt.Changes[0].After
	revision := interval.Revision
	correct := domain.OperatingCommand{Action: "correct", RequestID: uuid.NewString(), ExpectedTimelineRevision: 1, IntervalID: &interval.ID, ExpectedIntervalRevision: &revision, Reason: "Подтверждено повторно", Data: domain.OperatingCommandData{State: domain.Field[domain.OperatingState]{Present: true, Value: "idle"}, ConfirmContinuing: domain.Field[bool]{Present: true, Value: true}}}
	_, e = r.ApplyOperatingCommand(ctx, policy, 1, correct)
	if e != nil {
		t.Fatal(e)
	}
	var ref int64
	if e = pool.QueryRow(ctx, `SELECT work_ref FROM operating_interval WHERE id=$1`, int64(interval.ID)).Scan(&ref); e != nil || ref != 1 {
		t.Fatal("hidden ref lost", ref, e)
	}
	correct.RequestID = uuid.NewString()
	correct.ExpectedTimelineRevision = 2
	revision = 2
	correct.Data.WorkRef = domain.Field[domain.PassportID]{Present: true, Null: true}
	_, e = r.ApplyOperatingCommand(ctx, policy, 1, correct)
	equipmentKind(t, e, domain.Forbidden)
}
func TestOperatingWellSelectionCap(t *testing.T) {
	r, ctx, p := operatingFixtureDB(t)
	_, e := p.Exec(ctx, `INSERT INTO well(ngdu,department,active)SELECT 0,0,false FROM generate_series(1,9999)`)
	if e != nil {
		t.Fatal(e)
	}
	now := domain.OperatingTime{Time: time.Now().UTC()}
	q := domain.OperatingQuery{Mode: "current", AsOf: &now}
	_, e = r.ReadOperatingSnapshot(ctx, domain.OperatingPolicy{AppScope: "research"}, q)
	equipmentKind(t, e, domain.Invalid)
	q.Selection.WellIDs = []domain.PassportID{1, 3}
	snapshot, e := r.ReadOperatingSnapshot(ctx, domain.OperatingPolicy{AppScope: "research"}, q)
	if e != nil || len(snapshot.Wells) != 2 || snapshot.Wells[1].Active {
		t.Fatalf("selection before cap/active inference: %+v %v", snapshot, e)
	}
}
func TestOperatingTimelineCurrentOverlapOutsideRequestedRange(t *testing.T) {
	r, ctx, p := operatingFixtureDB(t)
	_, e := p.Exec(ctx, `INSERT INTO operating_interval(well_id,revision,state,effective_from,effective_to,validity,source,recorded_at,last_confirmed_at,actor_account_id,reason)VALUES(1,1,'operating',clock_timestamp()-interval '1 hour',NULL,'recorded','manual',clock_timestamp(),clock_timestamp(),1,'Corrupt fixture A'),(1,1,'repair',clock_timestamp()-interval '30 minutes',NULL,'recorded','manual',clock_timestamp(),clock_timestamp(),1,'Corrupt fixture B')`)
	if e != nil {
		t.Fatal(e)
	}
	from := domain.OperatingTime{Time: time.Now().UTC().Add(-72 * time.Hour)}
	to := domain.OperatingTime{Time: from.Add(24 * time.Hour)}
	_, e = r.ReadOperatingTimeline(ctx, domain.OperatingPolicy{AppScope: "research"}, 1, domain.OperatingTimelineRequest{From: from, To: to})
	equipmentKind(t, e, domain.Unavailable)
}
