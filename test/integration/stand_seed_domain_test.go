package integration

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func standDomainFixturePlan(t *testing.T) domain.StandSeedPlan {
	t.Helper()
	raw, e := os.ReadFile("../../configs/stand-seed-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var c domain.StandSeedConfig
	if e = json.Unmarshal(raw, &c); e != nil {
		t.Fatal(e)
	}
	p, e := service.PlanStandSeed(c)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestStandSeedDomainCatalogOwnership(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	ctx := context.Background()
	p := standDomainFixturePlan(t)
	if e := r.RegisterStandSeedManifest(ctx, standSeedTarget, p); e != nil {
		t.Fatal(e)
	}
	// Seed adapters require the same current full application authorization as
	// ordinary writes, including on completed replay.
	actor, e := r.CreateAccount(ctx, domain.Account{Login: "domain.operator", Name: "Domain operator", Role: "admin", Scope: domain.AccessScope{Funds: []string{"operational", "presentation"}}, Active: true}, "fixture-only-hash", true)
	if e != nil {
		t.Fatal(e)
	}
	ctx = reviewActor(t, r, actor.ID)
	ops, e := service.StandSeedDomainOperations(p)
	if e != nil {
		t.Fatal(e)
	}
	var first domain.StandSeedOperation
	var receipt domain.StandSeedReceipt
	for _, op := range ops {
		var in service.StandSeedDomainIntent
		_ = json.Unmarshal(op.Request.Body, &in)
		if in.Kind != "ngdu" && in.Kind != "department" && in.Kind != "well" {
			continue
		}
		op.TargetID = standSeedTarget
		saved, e := r.BeginStandSeedOperation(ctx, op.TargetID, op.Key, op.Request, op.Commitment)
		if e != nil {
			t.Fatal(e)
		}
		v, e := r.ApplyStandSeedCatalogObject(ctx, saved)
		if e != nil {
			t.Fatal(op.Key, e)
		}
		if in.Kind == "well" && first.Key == "" {
			first = saved
			receipt = v
		}
	}
	for table, want := range map[string]int{"ngdu": 4, "department": 16, "well": 1000} {
		var n int
		if e = pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); e != nil || n != want {
			t.Fatal(table, n, e)
		}
	}
	var wells int
	if e = pool.QueryRow(ctx, `SELECT count(*) FROM well WHERE well_number LIKE 'SKW-%' AND ngdu>0 AND department>0`).Scan(&wells); e != nil || wells != 1000 {
		t.Fatal(wells, e)
	}
	id := receipt.Objects[0].ObjectID
	if _, e = pool.Exec(ctx, `UPDATE well SET well_number='MANUAL',revision=revision+1 WHERE id=$1`, id); e != nil {
		t.Fatal(e)
	}
	again, e := r.ApplyStandSeedCatalogObject(ctx, first)
	if e != nil || again.ReceiptID != receipt.ReceiptID {
		t.Fatal("lost original receipt", e)
	}
	var number string
	_ = pool.QueryRow(ctx, `SELECT well_number FROM well WHERE id=$1`, id).Scan(&number)
	if number != "MANUAL" {
		t.Fatal("resume reverted edit")
	}
	if _, e = r.ApplyStandSeedCatalogObject(context.Background(), first); e == nil {
		t.Fatal("completed receipt bypassed current authority")
	}
}

// TestStandSeedDomainServices exercises real Login/Identify and existing domain
// services on a bounded representative slice, while the catalog test proves1000.
func TestStandSeedDomainServices(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	r := postgres.New(pool).WithExecutionProfile("local", "research").WithUAProducer("research", "", "api").WithUASources(true, domain.UASourceCapabilities{Wells: true, EquipmentPassport: true, Tasks: true})
	p := standDomainFixturePlan(t)
	if e := r.RegisterStandSeedManifest(ctx, standSeedTarget, p); e != nil {
		t.Fatal(e)
	}
	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	access = access.WithRBACMode(domain.RBACEnforce)
	operatorPassword := "trusted-fixture-password-stand-domain"
	operator, e := access.Bootstrap(ctx, domain.AccountInput{Login: "domain.operator", Name: "Synthetic operator", Scope: domain.AccessScope{Funds: []string{"operational", "presentation"}}, Password: &operatorPassword})
	if e != nil {
		t.Fatal(e)
	}
	// Explicit fixture-only prerequisite enrollment of the operator. Product seed
	// code cannot grant itself missing permissions or modify old users.
	for _, permission := range domain.PermissionCatalog() {
		if _, e = pool.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,$2 FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, operator.ID, string(permission.Key)); e != nil {
			t.Fatal(e)
		}
	}
	operatorCtx := reviewActor(t, r, operator.ID)
	if _, e = r.SetWorkActivation(operatorCtx, uaReq(98000), "active"); e != nil {
		t.Fatal(e)
	}
	catalogStarted := time.Now()
	dir := t.TempDir()
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	creds, e := bootstrap.StandSeedCredentials(filepath.Join(dir, "credentials.json"), p)
	if e != nil {
		t.Fatal(e)
	}
	// Catalog command behavior is covered separately by the real1000 test.
	// This protocol fixture uses canonical SQL setup to avoid repeating its cost;
	// all81 people/domain/160 task actions below remain actual services/auth.
	standDomainCatalogSetup(t, pool, p)
	t.Logf("fixture-only canonical catalog/journal setup (not command proof): %s", time.Since(catalogStarted))
	ownedWells, e := r.Wells(operatorCtx, false)
	if e != nil || len(ownedWells) != 1000 {
		t.Fatal("owned1000 catalog", len(ownedWells), e)
	}
	oldWells := []domain.Well{}
	for n := 0; n < 100; n++ {
		external := int64(-910000 - n)
		number := fmt.Sprintf("RETAINED-SYNTH-%03d", n+1)
		well, e := r.CreateWell(operatorCtx, domain.Well{UnitekID: &external, ArmitsID: &external, WellNumber: &number, FundType: "presentation", Active: true})
		if e != nil {
			t.Fatal(e)
		}
		oldWells = append(oldWells, well)
	}
	old, e := r.CaptureFund(operatorCtx, standSeedCaptureInput(t, operatorCtx, r, "dev100-v1", oldWells))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.CaptureFund(operatorCtx, standSeedCaptureInput(t, operatorCtx, r, "stand-seed-v1", ownedWells)); e != nil {
		t.Fatal(e)
	}
	allWells := append(append([]domain.Well{}, ownedWells...), oldWells...)
	slices.SortFunc(allWells, func(a, b domain.Well) int { return cmp.Compare(a.ID, b.ID) })
	active, e := r.CaptureFund(operatorCtx, standSeedCaptureInput(t, operatorCtx, r, "stand-fleet-v1", allWells))
	if e != nil {
		t.Fatal(e)
	}
	capture := domain.StandSeedContextCapture{ActiveVersion: active.Version, SourceVersion: old.Version, ActiveSHA256: active.ManifestSHA256, SourceSHA256: old.ManifestSHA256, ActorIDs: []int64{operator.ID}}
	body, _ := json.Marshal(capture)
	request := domain.StandSeedRequest{RequestID: uaReq(98002), Body: body}
	hash, _ := domain.StandSeedRequestCommitment(request)
	binding, e := r.BeginStandSeedOperation(operatorCtx, standSeedTarget, "ua-context:dev100-v1:stand-fleet-v1", request, hash)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.PublishStandSeedUAContext(operatorCtx, binding, capture); e != nil {
		t.Fatal(e)
	}
	scope, e := service.NewFundScope(operatorCtx, r, active.Version)
	if e != nil {
		t.Fatal(e)
	}
	r.WithExecutionProfile("local", "cohort").WithUAProducer("cohort", active.Version, "api")
	peopleStarted := time.Now()
	if _, e = pool.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,tasks=true,self_history=true,policy_approved=true,policy_version='p1',cutoff_at=clock_timestamp()`); e != nil {
		t.Fatal(e)
	}
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	uaOperator, e := service.NewUAOperator(r, ledger, nil)
	if e != nil {
		t.Fatal(e)
	}
	maintenanceCtx := uaMaintenanceContext(t, pool, r, operatorCtx, operator.ID)
	policy := domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Синтетический стенд", ContactText: "Служба поддержки стенда", NoticeText: "Синтетические сеансы стенда", EmployeeRecipients: []string{"Руководитель стенда"}}
	uaOpts := service.UAOptions{AuthMode: "local", Policy: policy, Scope: scope, ContextResolver: r, CursorKey: []byte("0123456789abcdef0123456789abcdef")}
	ua, e := service.NewUAAccess(r, uaOpts)
	if e != nil {
		t.Fatal(e)
	}
	tasks, e := service.NewUATasks(r, uaOpts)
	if e != nil {
		t.Fatal(e)
	}
	results, e := service.NewUAResults(r, uaOpts)
	if e != nil {
		t.Fatal(e)
	}
	passports, e := service.NewEquipmentPassports(r, spreadsheet.PassportCodec{}, service.PassportOptions{AppScope: "cohort", CohortVersion: active.Version, Scope: scope})
	if e != nil {
		t.Fatal(e)
	}
	works, e := service.NewWorkRecords(r, spreadsheet.WorkCodec{}, service.WorkOptions{AppScope: "cohort", CohortVersion: active.Version, Scope: scope})
	if e != nil {
		t.Fatal(e)
	}
	operating, e := service.NewOperatingReports(r, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{AppScope: "cohort", CohortVersion: active.Version, Scope: scope})
	if e != nil {
		t.Fatal(e)
	}
	client, e := bootstrap.NewStandSeedDomainClient(r, p, standSeedTarget, bootstrap.StandSeedDomainOptions{Operator: domain.DevCredential{Login: operator.Login, Password: operatorPassword}, Credentials: creds, Access: access, Passports: passports, Works: works, Operating: operating, UA: ua, Tasks: tasks, Results: results, UAOperator: uaOperator, Recipe: standDomainRecipeFixture{}, GrantScope: func(context.Context) (context.Context, domain.UAScope, error) {
		return maintenanceCtx, domain.UAScope{AppScope: "cohort", CohortVersion: active.Version, ActiveCohortVersion: active.Version, PolicyVersion: "p1"}, nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close(context.Background())
	ops, e := service.StandSeedDomainOperations(p)
	if e != nil {
		t.Fatal(e)
	}
	// Catalog was captured before UA activation. People are new aggregate
	// actors; old operator remains explicitly bound to retained100 UA context.
	for _, op := range ops {
		var in service.StandSeedDomainIntent
		_ = json.Unmarshal(op.Request.Body, &in)
		selected := in.Kind == "role" || in.Kind == "account" || in.Kind == "authority" || in.Kind == "profile" || in.Kind == "manager" || in.Kind == "employee-grant"
		selected = selected || (in.Kind == "operating" || in.Kind == "daily") && in.Ordinal == 0
		selected = selected || in.Kind == "work" || (in.Kind == "passports" || in.Kind == "replacement") && in.Ordinal == 0
		if !selected {
			continue
		}
		if _, e = client.Execute(ctx, op); e != nil {
			t.Fatal(op.Key, e)
		}
	}
	t.Logf("people and bounded real domain-service slice: %s", time.Since(peopleStarted))
	uaStarted := time.Now()
	// Actual history/export ACL is isolated by current auth scope, not job title.
	var engineer, other domain.StandSeedPersona
	for _, persona := range p.Personas {
		if persona.Role == "equipment_engineer" {
			if engineer.Login == "" {
				engineer = persona
			} else if persona.NGDUKey != engineer.NGDUKey {
				other = persona
				break
			}
		}
	}
	loginCtx := func(persona domain.StandSeedPersona) context.Context {
		t.Helper()
		var password string
		for _, c := range creds {
			if c.Login == persona.Login {
				password = c.Password
			}
		}
		_, token, e := access.Login(ctx, persona.Login, password, "domain-test")
		if e != nil {
			t.Fatal(e)
		}
		principal, e := access.Identify(ctx, token)
		if e != nil {
			t.Fatal(e)
		}
		return domain.WithRBACMode(domain.WithPrincipal(ctx, principal), domain.RBACEnforce)
	}
	otherCtx := loginCtx(other)
	owned, e := r.StandSeedOwnedObject(ctx, standSeedTarget, "well", p.Members[0].Number)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = passports.Read(otherCtx, domain.PassportID(owned.ObjectID)); e == nil {
		t.Fatal("crossNGDU passport read")
	}
	if _, e = works.Table(otherCtx, domain.PassportID(owned.ObjectID), "", 25, ""); e == nil {
		t.Fatal("crossNGDU work history")
	}
	// All160 tasks pass through real Create/Start/Complete under actual actors.
	for _, op := range ops {
		var in service.StandSeedDomainIntent
		_ = json.Unmarshal(op.Request.Body, &in)
		if in.Kind != "task" {
			continue
		}
		if _, e = client.Execute(ctx, op); e != nil {
			t.Fatal(op.Key, e)
		}
	}
	for status, want := range map[string]int{"assigned": 32, "in_progress": 64, "completed": 64} {
		var n int
		if e = pool.QueryRow(ctx, `SELECT count(*) FROM ua_task WHERE status=$1`, status).Scan(&n); e != nil || n != want {
			t.Fatal(status, n, e)
		}
	}
	var linked int
	if e = pool.QueryRow(ctx, `SELECT count(*) FROM ua_task WHERE status='completed' AND completion_kind='result'`).Scan(&linked); e != nil || linked != 16 {
		t.Fatal("real linked completions", linked, e)
	}
	head := domain.StandSeedPersona{}
	for _, persona := range p.Personas {
		if persona.Role == "department_head" && persona.DepartmentKey == engineer.DepartmentKey {
			head = persona
		}
	}
	headCtx := loginCtx(head)
	foreign, e := r.StandSeedOwnedObject(ctx, standSeedTarget, "account", other.Login)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.Create(headCtx, domain.UATaskCreate{RequestID: uaReq(98003), Visibility: "managed", AssigneeID: &foreign.ObjectID, Title: "Запрещённое назначение между НГДУ", DueDate: p.Config.T0.Format(time.DateOnly)}); e == nil {
		t.Fatal("crossNGDU task assignment")
	}
	t.Logf("real160 UA protocol: %s", time.Since(uaStarted))
	// Manual task change survives a completed seed replay; source writes are not rerun.
	var manualOp domain.StandSeedOperation
	for _, op := range ops {
		if op.Key == "task/department-1/00" {
			manualOp = op
		}
	}
	var taskID int64
	if e = pool.QueryRow(ctx, `SELECT object_id FROM stand_seed_object WHERE target_id=$1 AND kind='task' AND object_key='department-1/00'`, standSeedTarget).Scan(&taskID); e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `UPDATE ua_task SET title='Manual preserved task',revision=revision+1 WHERE task_id=$1`, taskID); e != nil {
		t.Fatal(e)
	}
	if _, e = client.Execute(ctx, manualOp); e != nil {
		t.Fatal("task replay", e)
	}
	var title string
	_ = pool.QueryRow(ctx, `SELECT title FROM ua_task WHERE task_id=$1`, taskID).Scan(&title)
	if title != "Manual preserved task" {
		t.Fatal("manual task edit reverted")
	}
	// Replaying completed account operations preserves manual password/revision.
	var accountOp domain.StandSeedOperation
	for _, op := range ops {
		if op.Key == "account/"+engineer.Login {
			accountOp = op
		}
	}
	a, _, e := r.LoginCredential(ctx, engineer.Login)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET password_hash='manual-preserved',revision=revision+1 WHERE id=$1`, a.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = client.Execute(ctx, accountOp); e != nil {
		t.Fatal("completed account replay", e)
	}
	_, passwordHash, e := r.LoginCredential(ctx, engineer.Login)
	if e != nil || passwordHash != "manual-preserved" {
		t.Fatal("password overwritten", e)
	}
	ownedRole, e := r.StandSeedOwnedObject(ctx, standSeedTarget, "role", engineer.Role)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `DELETE FROM auth_user_role WHERE user_id=$1 AND role_id=$2`, a.ID, ownedRole.ObjectID); e != nil {
		t.Fatal(e)
	}
	var authorityOp domain.StandSeedOperation
	for _, op := range ops {
		if op.Key == "authority/"+engineer.Login {
			authorityOp = op
		}
	}
	if _, e = client.Execute(ctx, authorityOp); e != nil {
		t.Fatal("completed authority replay", e)
	}
	var restored int
	if e = pool.QueryRow(ctx, `SELECT count(*) FROM auth_user_role WHERE user_id=$1 AND role_id=$2`, a.ID, ownedRole.ObjectID).Scan(&restored); e != nil || restored != 0 {
		t.Fatal("manual grant revocation undone", e)
	}
}

type standDomainRecipeFixture struct{}

func (standDomainRecipeFixture) Operating(_ context.Context, p domain.StandSeedPlan, _ domain.StandSeedMember, _ int64) ([]bootstrap.StandSeedOperatingInterval, error) {
	split := p.Epoch.Add(24 * time.Hour)
	return []bootstrap.StandSeedOperatingInterval{{State: "operating", From: p.Epoch, To: &split}, {State: "unknown", From: split, To: &p.Config.T0}}, nil
}
func (standDomainRecipeFixture) Daily(_ context.Context, p domain.StandSeedPlan, m domain.StandSeedMember, id int64) (service.StandSeedDailyCapture, error) {
	c := service.StandSeedDailyCapture{TargetID: standSeedTarget, PlanSHA256: p.Fingerprint, RecipeSHA256: strings.Repeat("d", 64), WellID: id, Number: m.Number}
	loc := time.FixedZone("Europe/Moscow", 3*3600)
	v := p.Config.T0.In(loc)
	end := time.Date(v.Year(), v.Month(), v.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -1)
	zero := int64(0)
	for i := 0; i < 90; i++ {
		c.Rows = append(c.Rows, domain.DailyFlowSourceRow{Date: end.AddDate(0, 0, i-89).Format(time.DateOnly), ActualHundredths: &zero, RecordState: "present"})
	}
	raw, _ := json.Marshal(c.Rows)
	sum := sha256.Sum256(raw)
	c.InputSHA256 = hex.EncodeToString(sum[:])
	return c, nil
}
func TestStandSeedDomainDailySnapshot(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	ctx := context.Background()
	p := standDomainFixturePlan(t)
	if e := r.RegisterStandSeedManifest(ctx, standSeedTarget, p); e != nil {
		t.Fatal(e)
	}
	a, e := r.CreateAccount(ctx, domain.Account{Login: "daily.operator", Name: "Synthetic", Role: "admin", Scope: domain.AccessScope{Funds: []string{"operational", "presentation"}}, Active: true}, "fixture-only", true)
	if e != nil {
		t.Fatal(e)
	}
	ctx = reviewActor(t, r, a.ID)
	ops, _ := service.StandSeedDomainOperations(p)
	var well int64
	for _, op := range ops {
		var in service.StandSeedDomainIntent
		_ = json.Unmarshal(op.Request.Body, &in)
		if (in.Kind != "ngdu" && in.Kind != "department" && in.Kind != "well") || in.Ordinal != 0 {
			continue
		}
		op.TargetID = standSeedTarget
		saved, e := r.BeginStandSeedOperation(ctx, op.TargetID, op.Key, op.Request, op.Commitment)
		if e != nil {
			t.Fatal(e)
		}
		receipt, e := r.ApplyStandSeedCatalogObject(ctx, saved)
		if e != nil {
			t.Fatal(e)
		}
		if in.Kind == "well" {
			well = receipt.Objects[0].ObjectID
		}
	}
	capture, _ := (standDomainRecipeFixture{}).Daily(ctx, p, p.Members[0], well)
	key := "daily-capture/" + capture.Number
	raw, _ := json.Marshal(capture)
	request := domain.StandSeedRequest{RequestID: uaReq(98001), Body: raw}
	hash, _ := domain.StandSeedRequestCommitment(request)
	op, e := r.BeginStandSeedOperation(ctx, standSeedTarget, key, request, hash)
	if e != nil {
		t.Fatal(e)
	}
	// Establish an app RR snapshot before the new capsule is published.
	tx, e := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	var n int
	_ = tx.QueryRow(ctx, `SELECT count(*) FROM stand_seed_object`).Scan(&n)
	if _, e = r.ReadStandSeedDailyFlow(ctx, standSeedTarget, well, capture.RecipeSHA256); e == nil {
		t.Fatal("missing capsule fabricated")
	}
	receipt, e := r.CaptureStandSeedDailyFlow(ctx, op, capture)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = postgres.ReadStandSeedDailyFlowTx(ctx, tx, standSeedTarget, well, capture.RecipeSHA256); e == nil {
		t.Fatal("RR snapshot crossed capture boundary")
	}
	actual, e := r.ReadStandSeedDailyFlow(ctx, standSeedTarget, well, capture.RecipeSHA256)
	if e != nil || len(actual.Rows) != 90 || actual.Rows[0].ActualHundredths == nil || *actual.Rows[0].ActualHundredths != 0 || actual.Rows[0].ExpectedHundredths != nil {
		t.Fatal("NULL/zero lost", e)
	}
	currentWell, e := r.Well(ctx, well)
	if e != nil {
		t.Fatal(e)
	}
	batch, e := r.ReadFundDailySnapshot(ctx, service.FundDailyRead{DepartmentID: &currentWell.Department, TargetID: standSeedTarget, Recipe: capture.RecipeSHA256, OwnedIDs: []int64{well}})
	if e != nil || len(batch.Captures) != 1 || batch.Captures[well].InputSHA256 != capture.InputSHA256 || len(batch.Captures[well].Rows) != 90 {
		t.Fatal("batch daily capture differs", e)
	}
	if _, e = r.ReadFundDailySnapshot(ctx, service.FundDailyRead{DepartmentID: &currentWell.Department, TargetID: standSeedTarget, Recipe: strings.Repeat("f", 64), OwnedIDs: []int64{well}}); e == nil {
		t.Fatal("batch recipe mismatch accepted")
	}
	again, e := r.CaptureStandSeedDailyFlow(ctx, op, capture)
	if e != nil || again.ReceiptID != receipt.ReceiptID {
		t.Fatal("daily retry changed identity", e)
	}
	capture.InputSHA256 = strings.Repeat("e", 64)
	if _, e = r.CaptureStandSeedDailyFlow(ctx, op, capture); e == nil {
		t.Fatal("changed exact input accepted")
	}
}

// standDomainCatalogSetup is test-only canonical initial state. It does not
// exercise or replace the separately tested real catalog adapter commands.
func standDomainCatalogSetup(t *testing.T, pool *pgxpool.Pool, p domain.StandSeedPlan) {
	t.Helper()
	ctx := context.Background()
	tx, e := pool.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	ops, e := service.StandSeedDomainOperations(p)
	if e != nil {
		t.Fatal(e)
	}
	ngdus := map[string]int64{}
	departments := map[string]int64{}
	for _, op := range ops {
		var in service.StandSeedDomainIntent
		if e = json.Unmarshal(op.Request.Body, &in); e != nil {
			t.Fatal(e)
		}
		var id, revision int64
		var payload []byte
		switch in.Kind {
		case "ngdu":
			v := p.Organizations[in.Ordinal]
			id = int64(in.Ordinal + 1)
			e = tx.QueryRow(ctx, `INSERT INTO ngdu(id,name) VALUES($1,$2) RETURNING id,0,to_jsonb(ngdu)`, id, v.Name).Scan(&id, &revision, &payload)
			ngdus[v.Key] = id
		case "department":
			v := p.Departments[in.Ordinal]
			id = int64(in.Ordinal + 1)
			e = tx.QueryRow(ctx, `INSERT INTO department(id,name) VALUES($1,$2) RETURNING id,0,to_jsonb(department)`, id, v.Name).Scan(&id, &revision, &payload)
			departments[v.Key] = id
		case "well":
			v := p.Members[in.Ordinal]
			e = tx.QueryRow(ctx, `INSERT INTO well(well_number,unitek_id,armits_id,ngdu,department,fund_type,active) VALUES($1,$2,$3,$4,$5,'presentation',true) RETURNING id,revision,to_jsonb(well)`, v.Number, v.UnitekID, v.ArmitsID, ngdus[v.NGDUKey], departments[v.DepartmentKey]).Scan(&id, &revision, &payload)
		default:
			continue
		}
		if e != nil {
			t.Fatal(op.Key, e)
		}
		hash := sha256.Sum256(payload)
		object := domain.StandSeedObject{Kind: in.Kind, Key: in.Key, ObjectID: id, OriginalRevision: revision, OriginalSHA256: hex.EncodeToString(hash[:])}
		receipt := domain.StandSeedReceipt{ReceiptID: op.Request.RequestID, Objects: []domain.StandSeedObject{object}, Payload: payload}
		rawRequest, e := json.Marshal(op.Request)
		if e != nil {
			t.Fatal(e)
		}
		rawReceipt, e := json.Marshal(receipt)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_operation(target_id,operation_key,request_id,commitment,request,state,receipt) VALUES($1,$2,$3,$4,$5,'completed',$6)`, standSeedTarget, op.Key, op.Request.RequestID, op.Commitment, rawRequest, rawReceipt); e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_object(target_id,kind,object_key,object_id,original_sha256,original_revision,operation_key) VALUES($1,$2,$3,$4,$5,$6,$7)`, standSeedTarget, object.Kind, object.Key, object.ObjectID, object.OriginalSHA256, object.OriginalRevision, op.Key); e != nil {
			t.Fatal(e)
		}
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
}
