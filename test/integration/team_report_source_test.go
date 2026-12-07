package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/workevents"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func TestTeamReportSourceReplayConflictErasureAndRetention(t *testing.T) {
	p, _, ctx, actor := uaTasksFixture(t)
	r := postgres.New(p)
	op := uaMaintenanceContext(t, p, r, ctx, actor)
	var database string
	if err := p.QueryRow(ctx, `SELECT current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	subject := rbacReadUser(t, p, "external-worker", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := fmt.Sprintf(`{"source":"demo-work-journal","event_id":"e1","occurred_at":%q,"employee_key":"a","action":"complete","object_id":"external-v1"}`, now.Add(-time.Hour).Format(time.RFC3339Nano))
	events, err := workevents.Decode(strings.NewReader(row+"\n"+row), map[string]int64{"a": subject}, now)
	if err != nil {
		t.Fatal(err)
	}
	scope := domain.UAScope{AppScope: "research", PolicyVersion: "p1"}
	if err = migrations.Apply(ctx, p); err != nil {
		t.Fatal("migration retry", err)
	}
	if _, err = p.Exec(ctx, `UPDATE ua_activation SET restore_ready=false`); err != nil {
		t.Fatal(err)
	}
	if _, err = r.ImportSyntheticWorkEvents(op, database, scope, events, now); err == nil {
		t.Fatal("accepted import during restore")
	}
	if _, err = p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true`); err != nil {
		t.Fatal(err)
	}
	result, err := r.ImportSyntheticWorkEvents(op, database, scope, events, now)
	if err != nil || result.Inserted != 1 || result.Duplicates != 1 {
		t.Fatal(result, err)
	}
	result, err = r.ImportSyntheticWorkEvents(op, database, scope, events, now)
	if err != nil || result.Inserted != 0 || result.Duplicates != 2 {
		t.Fatal(result, err)
	}
	conflicting, err := workevents.Decode(strings.NewReader(strings.Replace(row, "external-v1", "external-v2", 1)), map[string]int64{"a": subject}, now)
	if err != nil {
		t.Fatal(err)
	}
	fresh := events[0]
	fresh.EventID = "fresh"
	fresh.PayloadHash[0]++
	if _, err = r.ImportSyntheticWorkEvents(op, database, scope, append([]domain.EmployeeWorkEventV1{fresh}, conflicting...), now); err == nil {
		t.Fatal("accepted conflicting identity")
	}
	var count int
	if err = p.QueryRow(ctx, `SELECT count(*) FROM employee_work_event`).Scan(&count); err != nil || count != 1 {
		t.Fatal("batch was not atomic", count, err)
	}
	if _, err = r.ImportSyntheticWorkEvents(ctx, database, scope, events, now); err == nil {
		t.Fatal("accepted app session")
	}
	if _, err = r.ImportSyntheticWorkEvents(op, "different-db", scope, events, now); err == nil {
		t.Fatal("accepted mismatching test DB")
	}
	if _, err = p.Exec(ctx, `INSERT INTO ua_subject_erasure(subject_id,requested_at,effective_at,applied_watermark) VALUES($1,$2,$2,0)`, subject, now); err != nil {
		t.Fatal(err)
	}
	if _, err = r.ImportSyntheticWorkEvents(op, database, scope, events, now); err == nil {
		t.Fatal("reintroduced erased subject")
	}
	if _, err = p.Exec(ctx, `INSERT INTO ua_erasure_work(subject_id,request_id,requested_at,ledger_sequence,ledger_digest) VALUES($1,$2::uuid,$3,1,repeat('a',64))`, subject, uaReq(9801), now); err != nil {
		t.Fatal(err)
	}
	if _, err = r.SweepUA(op, now, 1000); err != nil {
		t.Fatal(err)
	}
	if err = p.QueryRow(ctx, `SELECT count(*) FROM employee_work_event`).Scan(&count); err != nil || count != 0 {
		t.Fatal("erasure kept events", count, err)
	}
	if _, err = r.ImportSyntheticWorkEvents(op, database, scope, events, now); err == nil {
		t.Fatal("import restored erased person")
	}
	if _, err = p.Exec(ctx, `DELETE FROM ua_erasure_work WHERE subject_id=$1;`, subject); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Exec(ctx, `DELETE FROM ua_subject_erasure WHERE subject_id=$1`, subject); err != nil {
		t.Fatal(err)
	}
	if _, err = r.ImportSyntheticWorkEvents(op, database, scope, events, now); err != nil {
		t.Fatal(err)
	}
	if _, err = r.SweepUA(op, now.AddDate(0, 0, 92), 1000); err != nil {
		t.Fatal(err)
	}
	if err = p.QueryRow(ctx, `SELECT count(*) FROM employee_work_event`).Scan(&count); err != nil || count != 0 {
		t.Fatal("retained expired personal events", count, err)
	}
}
