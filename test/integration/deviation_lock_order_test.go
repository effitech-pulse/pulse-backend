package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

// A source writer may stop either operation at its source barrier. While stopped,
// a command must not own the case/task; creation must already own the pair.
func TestDeviationCommandLocksSourceBeforeCase(t *testing.T) {
	p, s, ctx, actor, _, c, token := deviationFixture(t)
	created, e := s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(950), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"})
	if e != nil {
		t.Fatal(e)
	}
	holder, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var pid int
	if e = holder.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = holder.Exec(ctx, `SELECT id FROM telemetry_source WHERE id='obs' FOR UPDATE`); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() {
		_, e := s.Command(ctx, created.Task.ID, domain.UATaskCommand{RequestID: uaReq(951), ExpectedRevision: 1, Action: "start"})
		done <- e
	}()
	defer func() {
		_ = holder.Rollback(context.Background())
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	equipmentWaitBlocked(t, p, pid)
	probe, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer probe.Rollback(ctx)
	if _, e = probe.Exec(ctx, `SELECT 1 FROM ua_deviation_case WHERE well_id=$1 AND measurement_field_id=$2 FOR UPDATE NOWAIT`, c.WellID, c.MeasurementFieldID); e != nil {
		t.Fatal("command acquired case before blocked source", e)
	}
}
func TestDeviationCreateLocksPairBeforeSource(t *testing.T) {
	p, s, ctx, actor, _, _, token := deviationFixture(t)
	holder, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var pid int
	if e = holder.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = holder.Exec(ctx, `SELECT id FROM telemetry_source WHERE id='obs' FOR UPDATE`); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() {
		_, e := s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(952), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"})
		done <- e
	}()
	defer func() {
		_ = holder.Rollback(context.Background())
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	equipmentWaitBlocked(t, p, pid)
	probe, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer probe.Rollback(ctx)
	if _, e = probe.Exec(ctx, `SELECT pair_id FROM deviation_pair WHERE pair_id='load' FOR UPDATE NOWAIT`); e == nil {
		t.Fatal("create did not lock pair before blocked source")
	}
}

func TestDeviationConcurrentAssignmentCommandAndPairEdit(t *testing.T) {
	p, s, ctx, actor, well, c, token := deviationFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,'integrations.update' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	r := postgres.New(p)
	a, e := r.Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &a})
	var raw []byte
	if e = p.QueryRow(ctx, `SELECT config FROM deviation_pair WHERE pair_id='load'`).Scan(&raw); e != nil {
		t.Fatal(e)
	}
	var pair domain.DeviationPair
	if e = json.Unmarshal(raw, &pair); e != nil {
		t.Fatal(e)
	}
	created, e := s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(970), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"})
	if e != nil {
		t.Fatal(e)
	}
	for iteration := 0; iteration < 3; iteration++ {
		current, e := s.Get(ctx, created.Task.ID)
		if e != nil {
			t.Fatal(e)
		}
		start := make(chan struct{})
		done := make(chan error, 3)
		go func() {
			<-start
			_, e := s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(971 + iteration*2), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"})
			done <- e
		}()
		go func() {
			<-start
			_, e := s.Command(ctx, current.ID, domain.UATaskCommand{RequestID: uaReq(972 + iteration*2), ExpectedRevision: current.Revision, Action: "edit", Title: fmt.Sprintf("Проверить %d", iteration), DueDate: "2026-12-10", WellID: &well})
			done <- e
		}()
		go func() { <-start; _, e := r.SaveDeviationPair(ctx, pair); done <- e }()
		close(start)
		for i := 0; i < 3; i++ {
			if e := <-done; e != nil {
				t.Fatal("same-case assignment/command/pair edit did not progress", e)
			}
		}
	}
	result, e := s.DeviationResults(ctx, well, c.MeasurementFieldID, c.SetpointFieldID)
	if e != nil || result.Open == nil || result.Open.ID != created.Task.ID {
		t.Fatal(result, e)
	}
}

func TestDeviationCrossSourceObservationReadsDoNotInvertSourceLocks(t *testing.T) {
	p, s, ctx, actor, well, c, token := deviationFixture(t)
	r := postgres.New(p)
	var sourceRaw, pairRaw []byte
	if e := p.QueryRow(ctx, `SELECT config FROM telemetry_source WHERE id='obs'`).Scan(&sourceRaw); e != nil {
		t.Fatal(e)
	}
	if e := p.QueryRow(ctx, `SELECT config FROM deviation_pair WHERE pair_id='load'`).Scan(&pairRaw); e != nil {
		t.Fatal(e)
	}
	var source domain.TelemetrySource
	var pair domain.DeviationPair
	if e := json.Unmarshal(sourceRaw, &source); e != nil {
		t.Fatal(e)
	}
	if e := json.Unmarshal(pairRaw, &pair); e != nil {
		t.Fatal(e)
	}
	source.ID = "obs2"
	sourceRaw, _ = json.Marshal(source)
	pair.PairID = "load2"
	pair.SourceID = "obs2"
	pair.MeasurementFieldID = "obs2:Ped_load"
	pair.SetpointFieldID = "obs2:set_Underload_setting"
	pairRaw, _ = json.Marshal(pair)
	if _, e := p.Exec(ctx, `INSERT INTO telemetry_source(id,config)VALUES('obs2',$1)`, sourceRaw); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO deviation_pair(pair_id,source_id,config)VALUES('load2','obs2',$1)`, pairRaw); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)SELECT well_id,measured_at+interval '1 microsecond',values,quality,'obs2' FROM telemetry_measurement WHERE source_id='obs'`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO telemetry_setpoint(source_id,profile_version,well_id,field_id,valid_from,value,quality)SELECT 'obs2',profile_version,well_id,field_id,valid_from,value,quality FROM telemetry_setpoint WHERE source_id='obs'`); e != nil {
		t.Fatal(e)
	}
	q := c.Query
	q.PairID = "load2"
	report, e := r.ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, q, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
	if e != nil || len(report.Items) != 1 {
		t.Fatal(report, e)
	}
	if e = r.IssueDeviationTokens(ctx, domain.OperatingPolicy{AppScope: "research"}, report.Items); e != nil {
		t.Fatal(e)
	}
	tokens := []string{token, report.Items[0].ContextToken}
	tasks := []int64{}
	for i, token := range tokens {
		task, e := s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(980 + i*2), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"})
		if e != nil {
			t.Fatal(e)
		}
		tasks = append(tasks, task.Task.ID)
		observationSource := "obs2"
		if i == 1 {
			observationSource = "obs"
		}
		obs, e := s.CreateObservation(ctx, domain.TelemetryObservationCreate{RequestID: uaReq(981 + i*2), WellID: well, SourceID: observationSource, Channels: []string{"Ped_load"}, From: c.GraphFrom, To: c.GraphTo, Comment: "Перекрёстное наблюдение"})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.LinkObservation(ctx, task.Task.ID, domain.DeviationObservationCommand{RequestID: uaReq(984 + i), ExpectedRevision: 1, Action: "link_observation", ObservationID: obs.ID}); e != nil {
			t.Fatal(e)
		}
	}
	holder, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer holder.Rollback(context.Background())
	var pid int
	if e = holder.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = holder.Exec(ctx, `SELECT task_id FROM ua_task WHERE task_id=ANY($1::bigint[]) ORDER BY task_id FOR UPDATE`, tasks); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 2)
	for i, token := range tokens {
		go func(i int, token string) {
			_, e := s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(986 + i), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"})
			done <- e
		}(i, token)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		var n int
		if e = p.QueryRow(waitCtx, `SELECT count(*)FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))`, pid).Scan(&n); e != nil {
			t.Fatal(e)
		}
		if n == 2 {
			break
		}
		select {
		case <-waitCtx.Done():
			t.Fatal("both creates did not reach task barrier")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if e = holder.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e := <-done; e != nil {
			t.Fatal("cross-linked read projections inverted sources", e)
		}
	}
}
