package integration

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func analyticsAccess(t *testing.T, pool *pgxpool.Pool) domain.AnalyticsAccess {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `INSERT INTO auth_user(login,name,password_hash,role,scope)VALUES($1,'Test','unused','admin','{}')RETURNING id`, uuid.NewString()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return domain.AnalyticsAccess{Enabled: true, Namespace: "account", OwnerAccountID: &id, CanRead: true, CanCreate: true, CanEdit: true, CanDelete: true}
}
func analyticsMutation(t *testing.T, op, id, rev string) domain.AnalyticsMutation {
	t.Helper()
	c, err := (service.AnalyticsCatalog{}).Build(context.Background(), domain.AnalyticsAccess{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	var def *domain.DashboardDefinition
	if op != "delete" {
		d := service.NewAnalyticsDashboard(uuid.NewString())
		d.Title = "Dashboard"
		def = &d
	}
	m, err := service.PrepareAnalyticsMutation(op, id, uuid.NewString(), rev, def, c)
	if err != nil {
		t.Fatal(err)
	}
	return m
}
func analyticsKind(t *testing.T, err error, k domain.Kind) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Kind != k {
		t.Fatalf("want %s, got %v", k, err)
	}
}
func TestAnalyticsBoardNamespaceAndPrivateOwner(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	store := postgres.NewAnalyticsBoardStore(pool)
	a, b := analyticsAccess(t, pool), analyticsAccess(t, pool)
	m := analyticsMutation(t, "create", "", "")
	receipt, err := store.Mutate(ctx, a, m)
	if err != nil {
		t.Fatal(err)
	}
	board, err := store.Get(ctx, a, receipt.BoardID)
	if err != nil || len(board.Definition.Layouts.MD) != 1 || len(board.Definition.Layouts.SM) != 1 {
		t.Fatalf("normalized definition: %+v %v", board, err)
	}
	_, err = store.Get(ctx, b, receipt.BoardID)
	analyticsKind(t, err, domain.Missing)
	batch, err := store.List(ctx, b, domain.AnalyticsBoardListPage{Limit: 20})
	if err != nil || len(batch.Items) != 0 {
		t.Fatal(batch, err)
	}
	for _, op := range []string{"update", "delete"} {
		_, err = store.Mutate(ctx, b, analyticsMutation(t, op, receipt.BoardID, "1"))
		analyticsKind(t, err, domain.Missing)
	}
	legacy := a
	legacy.Namespace = "legacy_workspace"
	legacy.OwnerAccountID = nil
	_, err = store.Get(ctx, legacy, receipt.BoardID)
	analyticsKind(t, err, domain.Missing)
	lr, err := store.Mutate(ctx, legacy, m)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Get(ctx, a, lr.BoardID)
	analyticsKind(t, err, domain.Missing)
	if _, err = store.Get(ctx, legacy, lr.BoardID); err != nil {
		t.Fatal(err)
	}
	// An independent server legacy access sees the shared board, without fake owner.
	legacy2 := b
	legacy2.Namespace = "legacy_workspace"
	legacy2.OwnerAccountID = nil
	if _, err = store.Get(ctx, legacy2, lr.BoardID); err != nil {
		t.Fatal(err)
	}
	denied := a
	denied.Enabled = false
	_, err = store.Mutate(ctx, denied, m)
	analyticsKind(t, err, domain.Forbidden)
	// Raw keyset pagination must neither duplicate nor skip equal timestamps.
	for i := 0; i < 2; i++ {
		if _, err = store.Mutate(ctx, a, analyticsMutation(t, "create", "", "")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = pool.Exec(ctx, `UPDATE analytics_board SET updated_at='2026-10-23Z' WHERE namespace='account' AND owner_account_id=$1`, *a.OwnerAccountID); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	page := domain.AnalyticsBoardListPage{Limit: 1}
	for {
		batch, err = store.List(ctx, a, page)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range batch.Items {
			if seen[v.ID] {
				t.Fatal("duplicate page")
			}
			seen[v.ID] = true
		}
		if batch.NextKey == nil {
			break
		}
		page.After = batch.NextKey
	}
	if len(seen) != 3 {
		t.Fatal("missing page", seen)
	}
}

func TestAnalyticsSaveReplayAndCompareAndSwap(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	store := postgres.NewAnalyticsBoardStore(pool)
	a := analyticsAccess(t, pool)
	m := analyticsMutation(t, "create", "", "")
	r, err := store.Mutate(ctx, a, m)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := store.Mutate(ctx, a, m)
	if err != nil || !reflect.DeepEqual(r, replay) {
		t.Fatalf("replay: %+v %+v %v", r, replay, err)
	}
	changed := m
	d := *m.Definition
	d.Title = "changed"
	changed.Definition = &d
	_, err = store.Mutate(ctx, a, changed)
	analyticsKind(t, err, domain.Duplicate)
	update := analyticsMutation(t, "update", r.BoardID, "1")
	var wg sync.WaitGroup
	out := make(chan error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		w := update
		w.RequestID = uuid.NewString()
		wg.Add(1)
		go func() { defer wg.Done(); <-start; _, e := store.Mutate(ctx, a, w); out <- e }()
	}
	close(start)
	wg.Wait()
	close(out)
	successes := 0
	for e := range out {
		if e == nil {
			successes++
		} else {
			analyticsKind(t, e, domain.Duplicate)
		}
	}
	if successes != 1 {
		t.Fatal("CAS successes", successes)
	}
	b, err := store.Get(ctx, a, r.BoardID)
	if err != nil || b.Revision != "2" || !reflect.DeepEqual(b.Definition, *update.Definition) {
		t.Fatal(b, err)
	}
	del := analyticsMutation(t, "delete", r.BoardID, "2")
	dr, err := store.Mutate(ctx, a, del)
	if err != nil || !dr.Deleted || dr.Revision != "3" {
		t.Fatal(dr, err)
	}
	rr, err := store.Mutate(ctx, a, del)
	if err != nil || !reflect.DeepEqual(dr, rr) {
		t.Fatal(rr, err)
	}
	_, err = store.Get(ctx, a, r.BoardID)
	analyticsKind(t, err, domain.Missing)
	_, err = store.Mutate(ctx, a, analyticsMutation(t, "update", r.BoardID, "3"))
	analyticsKind(t, err, domain.Missing)
	// A new account authorization decision is checked before cached receipt.
	denied := a
	denied.CanDelete = false
	_, err = store.Mutate(ctx, denied, del)
	analyticsKind(t, err, domain.Forbidden)
	var unsafe int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM analytics_mutation WHERE receipt ?| ARRAY['definition','rows','owner_account_id']`).Scan(&unsafe); err != nil || unsafe != 0 {
		t.Fatal("unsafe receipt", unsafe, err)
	}
}
func TestAnalyticsQuotaIsAtomic(t *testing.T) {
	for _, namespace := range []string{"account", "legacy_workspace"} {
		t.Run(namespace, func(t *testing.T) { analyticsQuotaIsAtomic(t, namespace) })
	}
}
func analyticsQuotaIsAtomic(t *testing.T, namespace string) {
	pool := testDB(t)
	ctx := context.Background()
	store := postgres.NewAnalyticsBoardStore(pool)
	a := analyticsAccess(t, pool)
	a.Namespace = namespace
	if namespace == "legacy_workspace" {
		a.OwnerAccountID = nil
	}

	for i := 0; i < 99; i++ {
		if _, err := store.Mutate(ctx, a, analyticsMutation(t, "create", "", "")); err != nil {
			t.Fatal(i, err)
		}
	}
	var wg sync.WaitGroup
	out := make(chan error, 8)
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		m := analyticsMutation(t, "create", "", "")
		wg.Add(1)
		go func() { defer wg.Done(); <-start; _, err := store.Mutate(ctx, a, m); out <- err }()
	}
	close(start)
	wg.Wait()
	close(out)
	successes := 0
	for err := range out {
		if err == nil {
			successes++
		} else {
			analyticsKind(t, err, domain.Limited)
		}
	}
	if successes != 1 {
		t.Fatal("quota concurrent successes", successes)
	}
	batch, err := store.List(ctx, a, domain.AnalyticsBoardListPage{Limit: 100})
	if err != nil || len(batch.Items) != 100 {
		t.Fatal(len(batch.Items), err)
	}
	b := batch.Items[0]
	if _, err = store.Mutate(ctx, a, analyticsMutation(t, "delete", b.ID, b.Revision)); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Mutate(ctx, a, analyticsMutation(t, "create", "", "")); err != nil {
		t.Fatal("tombstone must release quota", err)
	}
	other := analyticsAccess(t, pool)
	if _, err = store.Mutate(ctx, other, analyticsMutation(t, "create", "", "")); err != nil {
		t.Fatal("independent quota", err)
	}
}

func TestAnalyticsMigrationPreservesExistingData(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	// The internal migrations test constructs actual schema15. This test covers the
	// public full empty chain, repeats and application data after new table use.
	if _, err := pool.Exec(ctx, `INSERT INTO telemetry_source(id,config)VALUES('historic','{}');INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)VALUES('old','2026-01-01Z','{"F_out":0,"R_izol":null}','old-quality','historic')`); err != nil {
		t.Fatal(err)
	}
	before := analyticsMigrationFingerprint(t, pool)
	for i := 0; i < 2; i++ {
		if err := migrations.Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	after := analyticsMigrationFingerprint(t, pool)
	if before != after {
		t.Fatal("old rows changed", before, after)
	}
	var version int
	if err := pool.QueryRow(ctx, `SELECT max(version) FROM backend_schema_migration`).Scan(&version); err != nil || version != 16 {
		t.Fatal(version, err)
	}
}
func analyticsMigrationFingerprint(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var s string
	if err := pool.QueryRow(context.Background(), `SELECT json_build_array(values,quality,source_id)::text FROM telemetry_measurement`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Preparation is tested without DB: dropping normalization or the owned deep
// copy would persist partial layouts or a caller's later draft edits.
func TestAnalyticsMutationPreparation(t *testing.T) {
	ctx := context.Background()
	c, err := (service.AnalyticsCatalog{}).Build(ctx, domain.AnalyticsAccess{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	def := service.NewAnalyticsDashboard(uuid.NewString())
	def.Layouts.MD = nil
	def.Layouts.SM = nil
	m, err := service.PrepareAnalyticsMutation("create", "", uuid.NewString(), "", &def, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Definition.Layouts.MD) != 1 || len(m.Definition.Layouts.SM) != 1 {
		t.Fatal("missing normalized breakpoints")
	}
	def.Widgets[0].Query.Columns[0] = "forged"
	def.Layouts.LG[0].W = 1
	if m.Definition.Widgets[0].Query.Columns[0] == "forged" || m.Definition.Layouts.LG[0].W == 1 {
		t.Fatal("prepared definition aliases mutable draft")
	}
	for _, tc := range []struct {
		op, id, req, rev string
		def              *domain.DashboardDefinition
	}{
		{"create", "", "invalid", "", m.Definition},
		{"create", uuid.NewString(), uuid.NewString(), "", m.Definition},
		{"update", uuid.NewString(), uuid.NewString(), "0", m.Definition},
		{"update", uuid.NewString(), uuid.NewString(), "9223372036854775808", m.Definition},
		{"update", uuid.NewString(), uuid.NewString(), "1", nil},
		{"delete", uuid.NewString(), uuid.NewString(), "1", m.Definition},
		{"other", "", uuid.NewString(), "", nil},
	} {
		_, e := service.PrepareAnalyticsMutation(tc.op, tc.id, tc.req, tc.rev, tc.def, c)
		analyticsKind(t, e, domain.Invalid)
	}
	bad := *m.Definition
	bad.Title = ""
	_, err = service.PrepareAnalyticsMutation("create", "", uuid.NewString(), "", &bad, c)
	analyticsKind(t, err, domain.Invalid)
	bad = *m.Definition
	bad.Description = string(make([]byte, 256<<10))
	_, err = service.PrepareAnalyticsMutation("create", "", uuid.NewString(), "", &bad, c)
	analyticsKind(t, err, domain.Invalid)
	bad = *m.Definition
	bad.Layouts.MD = []domain.AnalyticsGridItem{}
	_, err = service.PrepareAnalyticsMutation("create", "", uuid.NewString(), "", &bad, c)
	analyticsKind(t, err, domain.Invalid)
}

func TestAnalyticsSaveReplayConcurrentSameRequest(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	store := postgres.NewAnalyticsBoardStore(pool)
	a := analyticsAccess(t, pool)
	create := analyticsMutation(t, "create", "", "")
	for _, op := range []string{"create", "update", "delete"} {
		m := create
		if op != "create" {
			r, err := store.Mutate(ctx, a, create)
			if err != nil {
				t.Fatal(err)
			}
			rev := "1"
			if op == "delete" {
				rev = "2"
			}
			m = analyticsMutation(t, op, r.BoardID, rev)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		receipts := make(chan domain.AnalyticsMutationReceipt, 4)
		errs := make(chan error, 4)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; r, e := store.Mutate(ctx, a, m); receipts <- r; errs <- e }()
		}
		close(start)
		wg.Wait()
		close(receipts)
		close(errs)
		for e := range errs {
			if e != nil {
				t.Fatal(op, e)
			}
		}
		var first *domain.AnalyticsMutationReceipt
		for r := range receipts {
			if first == nil {
				v := r
				first = &v
			} else if !reflect.DeepEqual(*first, r) {
				t.Fatal("different receipts", op, *first, r)
			}
		}
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM analytics_mutation WHERE request_id=$1`, m.RequestID).Scan(&n); err != nil || n != 1 {
			t.Fatal("duplicate effects", n, err)
		}
	}
}

func TestAnalyticsSaveRollbackWhenReceiptFails(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	var store service.AnalyticsBoardStore = postgres.NewAnalyticsBoardStore(pool)
	a := analyticsAccess(t, pool)
	r, err := store.Mutate(ctx, a, analyticsMutation(t, "create", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	// Force failure after the board write, at receipt insertion, to observe the
	// transaction guarantee through Get/List rather than the writer's internals.
	if _, err = pool.Exec(ctx, `CREATE FUNCTION reject_analytics_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test receipt failure'; END $$;CREATE TRIGGER reject_analytics_receipt BEFORE INSERT ON analytics_mutation FOR EACH ROW EXECUTE FUNCTION reject_analytics_receipt()`); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"create", "update", "delete"} {
		id, rev := r.BoardID, "1"
		if op == "create" {
			id = ""
			rev = ""
		}
		if _, err = store.Mutate(ctx, a, analyticsMutation(t, op, id, rev)); err == nil {
			t.Fatal("expected injected receipt failure", op)
		}
		b, err := store.Get(ctx, a, r.BoardID)
		if err != nil || b.Revision != "1" {
			t.Fatal("partial board mutation", op, b, err)
		}
		batch, err := store.List(ctx, a, domain.AnalyticsBoardListPage{Limit: 100})
		if err != nil || len(batch.Items) != 1 {
			t.Fatal("partial create", batch, err)
		}
	}
}
