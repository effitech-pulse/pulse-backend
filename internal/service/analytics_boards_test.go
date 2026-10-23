package service

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type analyticsTestStore struct {
	board         domain.AnalyticsBoard
	after         func()
	mutationCalls int
}

func (s *analyticsTestStore) List(context.Context, domain.AnalyticsAccess, domain.AnalyticsBoardListPage) (domain.AnalyticsBoardListBatch, error) {
	if s.after != nil {
		s.after()
	}
	return domain.AnalyticsBoardListBatch{Items: []domain.AnalyticsBoardSummary{{ID: s.board.ID}}}, nil
}
func (s *analyticsTestStore) Get(context.Context, domain.AnalyticsAccess, string) (domain.AnalyticsBoard, error) {
	if s.after != nil {
		s.after()
	}
	return s.board, nil
}
func (s *analyticsTestStore) Mutate(context.Context, domain.AnalyticsAccess, domain.AnalyticsMutation) (domain.AnalyticsMutationReceipt, error) {
	s.mutationCalls++
	if s.after != nil {
		s.after()
	}
	return domain.AnalyticsMutationReceipt{BoardID: s.board.ID}, nil
}

type analyticsTestQuery struct {
	after func()
	plans []domain.AnalyticsPlan
	pins  []domain.AnalyticsExecutionPin
}

func (q *analyticsTestQuery) Execute(_ context.Context, _ domain.AnalyticsAccess, p domain.AnalyticsPlan, pin domain.AnalyticsExecutionPin, _ domain.AnalyticsQueryPage) (domain.AnalyticsQueryBatch, error) {
	q.plans = append(q.plans, p)
	q.pins = append(q.pins, pin)
	if q.after != nil {
		q.after()
	}
	return domain.AnalyticsQueryBatch{Rows: [][]domain.AnalyticsScalar{{[]byte(`42`)}}}, nil
}
func (q *analyticsTestQuery) ResolveExecution(_ context.Context, _ domain.AnalyticsAccess, _ domain.AnalyticsRunRef, r string) (domain.AnalyticsExecutionPin, error) {
	return domain.AnalyticsExecutionPin{EvaluatedAt: time.Now().UTC(), DefinitionRevision: r}, nil
}
func (q *analyticsTestQuery) Options(context.Context, domain.AnalyticsAccess, domain.AnalyticsOptionsQuery, domain.AnalyticsOptionsPage) (domain.AnalyticsOptionsBatch, error) {
	return domain.AnalyticsOptionsBatch{}, nil
}
func analyticsApplicationFixture(t *testing.T) (*AnalyticsBoards, *analyticsTestStore, *analyticsTestQuery, context.Context, *bool) {
	t.Helper()
	id := int64(1)
	p := domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Role: "admin"}
	revoked := false
	ctx := WithAnalyticsIdentity(context.Background(), func(ctx context.Context) (domain.Principal, error) {
		if revoked {
			return domain.Principal{}, domain.NewError(domain.Unauthorized, "revoked")
		}
		return p, nil
	})
	st := &analyticsTestStore{board: domain.AnalyticsBoard{ID: "f324ce3b-14d1-4c55-b87a-15438a181200", Revision: "1", Definition: NewAnalyticsDashboard("f324ce3b-14d1-4c55-b87a-15438a181201")}}
	q := &analyticsTestQuery{}
	tokens, _ := NewAnalyticsTokens([]byte("12345678901234567890123456789012"))
	return NewAnalyticsBoards(st, q, AnalyticsCatalog{}, AnalyticsPolicy{Enabled: true}, tokens), st, q, ctx, &revoked
}
func TestAnalyticsScopeShrinkDuringIOAndReplay(t *testing.T) {
	app, st, q, ctx, revoked := analyticsApplicationFixture(t)
	st.after = func() { *revoked = true }
	if got, err := app.Read(ctx, st.board.ID); err == nil || got.Board.ID != "" {
		t.Fatal("definition leaked", got, err)
	}
	*revoked = false
	st.after = nil
	read, err := app.Read(ctx, st.board.ID)
	if err != nil {
		t.Fatal(err)
	}
	q.after = func() { *revoked = true }
	if got, err := app.QueryWidget(ctx, st.board.ID, st.board.Definition.Widgets[0].ID, domain.AnalyticsSavedQueryRequest{DefinitionRevision: "1", ContextToken: read.ExecutionContext.Token, Page: domain.AnalyticsPage{Size: 50}}); err == nil || len(got.Rows) != 0 {
		t.Fatal("rows leaked", got, err)
	}
	if _, err = app.Create(ctx, domain.AnalyticsCreateRequest{RequestID: "f324ce3b-14d1-4c55-b87a-15438a181202", Definition: st.board.Definition}); err == nil || st.mutationCalls != 0 {
		t.Fatal("replay after revoke", err)
	}
}
func TestAnalyticsSavedQueryLoadsServerDefinition(t *testing.T) {
	app, st, q, ctx, _ := analyticsApplicationFixture(t)
	read, err := app.Read(ctx, st.board.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = app.QueryWidget(ctx, st.board.ID, st.board.Definition.Widgets[0].ID, domain.AnalyticsSavedQueryRequest{DefinitionRevision: "1", ContextToken: read.ExecutionContext.Token, Page: domain.AnalyticsPage{Size: 50}})
	if err != nil || len(q.plans) != 1 || q.plans[0].Query.DatasetID != "wells" {
		t.Fatal(q.plans, err)
	}
}
func TestAnalyticsExecutionContextRejectsMixedRunAndRevision(t *testing.T) {
	app, st, _, ctx, _ := analyticsApplicationFixture(t)
	read, err := app.Read(ctx, st.board.ID)
	if err != nil {
		t.Fatal(err)
	}
	st.board.Revision = "2"
	if _, err = app.QueryWidget(ctx, st.board.ID, st.board.Definition.Widgets[0].ID, domain.AnalyticsSavedQueryRequest{DefinitionRevision: "1", ContextToken: read.ExecutionContext.Token}); err == nil {
		t.Fatal("old revision")
	}
}
func TestAnalyticsPreviewUsesDraftAndNullRevision(t *testing.T) {
	app, st, _, ctx, _ := analyticsApplicationFixture(t)
	out, err := app.Preview(ctx, domain.AnalyticsPreviewRequest{Widget: st.board.Definition.Widgets[0], Timezone: "Europe/Moscow", CohortRun: domain.AnalyticsRunRef{Kind: "latest"}})
	if err != nil || len(out.Rows) != 1 || out.Meta.DefinitionRevision != nil {
		t.Fatal(out, err)
	}
}

type analyticsBlockingQuery struct {
	AnalyticsQueryStore
	entered chan struct{}
}

func (q analyticsBlockingQuery) Execute(ctx context.Context, _ domain.AnalyticsAccess, _ domain.AnalyticsPlan, _ domain.AnalyticsExecutionPin, _ domain.AnalyticsQueryPage) (domain.AnalyticsQueryBatch, error) {
	q.entered <- struct{}{}
	<-ctx.Done()
	return domain.AnalyticsQueryBatch{}, ctx.Err()
}
func TestAnalyticsQueryCapacityAndCancellationRelease(t *testing.T) {
	app, st, _, ctx, _ := analyticsApplicationFixture(t)
	read, err := app.Read(ctx, st.board.ID)
	if err != nil {
		t.Fatal(err)
	}
	block := analyticsBlockingQuery{AnalyticsQueryStore: app.query, entered: make(chan struct{}, 8)}
	app.query = block
	in := domain.AnalyticsSavedQueryRequest{DefinitionRevision: "1", ContextToken: read.ExecutionContext.Token}
	done := make(chan error, 4)
	running, cancel := context.WithCancel(ctx)
	for i := 0; i < 4; i++ {
		go func() {
			_, err := app.QueryWidget(running, st.board.ID, st.board.Definition.Widgets[0].ID, in)
			done <- err
		}()
	}
	for i := 0; i < 4; i++ {
		select {
		case <-block.entered:
		case <-time.After(time.Second):
			cancel()
			t.Fatal("query did not enter")
		}
	}
	_, err = app.QueryWidget(ctx, st.board.ID, st.board.Definition.Widgets[0].ID, in)
	if err == nil || err.Error() != "capacity" {
		cancel()
		t.Fatal("actor capacity", err)
	}
	cancel()
	for i := 0; i < 4; i++ {
		if err = <-done; err == nil {
			t.Fatal("cancellation returned data")
		}
	}
	app.mu.Lock()
	runningCount := app.running
	actors := len(app.actors)
	app.mu.Unlock()
	if runningCount != 0 || actors != 0 {
		t.Fatal("capacity leaked", runningCount, actors)
	}
}

type analyticsBoundedOptions struct{ AnalyticsQueryStore }

func (q analyticsBoundedOptions) Options(ctx context.Context, a domain.AnalyticsAccess, qry domain.AnalyticsOptionsQuery, page domain.AnalyticsOptionsPage) (domain.AnalyticsOptionsBatch, error) {
	if len(qry.Values) > 100 {
		return domain.AnalyticsOptionsBatch{}, domain.NewError(domain.Invalid, "options values")
	}
	return q.AnalyticsQueryStore.Options(ctx, a, qry, page)
}
func TestAnalyticsSavedSelectorsUseBoundedBatches(t *testing.T) {
	app, st, _, ctx, _ := analyticsApplicationFixture(t)
	app.query = analyticsBoundedOptions{app.query}
	def := st.board.Definition
	w := def.Widgets[0]
	w.ID = "f324ce3b-14d1-4c55-b87a-15438a181209"
	def.Widgets = append(def.Widgets, w)
	def.Layouts = domain.AnalyticsLayouts{LG: []domain.AnalyticsGridItem{{WidgetID: def.Widgets[0].ID, W: 6, H: 8}, {WidgetID: w.ID, X: 6, W: 6, H: 8}}}
	for i := range def.Widgets {
		values := []domain.AnalyticsScalar{}
		for j := 1; j <= 100; j++ {
			raw, _ := json.Marshal(strconv.Itoa(i*100 + j))
			values = append(values, raw)
		}
		def.Widgets[i].Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "in", Values: values}}}
	}
	_, err := app.Create(ctx, domain.AnalyticsCreateRequest{RequestID: "f324ce3b-14d1-4c55-b87a-15438a181202", Definition: def})
	if err != nil {
		t.Fatal("valid multi-widget selectors rejected", err)
	}
}
func TestAnalyticsProcessQueryCapacity(t *testing.T) {
	app, st, _, _, _ := analyticsApplicationFixture(t)
	block := analyticsBlockingQuery{AnalyticsQueryStore: app.query, entered: make(chan struct{}, 8)}
	app.query = block
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 8)
	identity := func(id int64) context.Context {
		return WithAnalyticsIdentity(base, func(context.Context) (domain.Principal, error) {
			return domain.Principal{AccountID: &id, Role: "admin", Authenticated: true, Mechanism: "session"}, nil
		})
	}
	in := domain.AnalyticsPreviewRequest{Widget: st.board.Definition.Widgets[0], Timezone: "Europe/Moscow", CohortRun: domain.AnalyticsRunRef{Kind: "latest"}}
	for i := int64(1); i <= 8; i++ {
		ctx := identity(i)
		go func() { _, err := app.Preview(ctx, in); done <- err }()
	}
	for i := 0; i < 8; i++ {
		select {
		case <-block.entered:
		case <-time.After(time.Second):
			t.Fatal("query did not enter")
		}
	}
	if _, err := app.Preview(identity(9), in); err == nil || err.Error() != "capacity" {
		t.Fatal("process capacity", err)
	}
	cancel()
	for i := 0; i < 8; i++ {
		if err := <-done; err == nil {
			t.Fatal("cancellation returned data")
		}
	}
}

func TestAnalyticsPreparedDefinitionCanonicalArrays(t *testing.T) {
	catalog, err := (AnalyticsCatalog{}).Build(context.Background(), domain.AnalyticsAccess{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	def := NewAnalyticsDashboard("f324ce3b-14d1-4c55-b87a-15438a181201")
	original, _ := json.Marshal(def)
	mutation, err := PrepareAnalyticsMutation("create", "", "f324ce3b-14d1-4c55-b87a-15438a181202", "", &def, catalog)
	if err != nil {
		t.Fatal(err)
	}
	w := mutation.Definition.Widgets[0]
	if w.Query.GroupBy == nil || w.Query.Metrics == nil || w.Query.Where == nil || w.Query.Having == nil || w.Interactions == nil || w.DefaultSort == nil {
		t.Fatal("null optional collection in prepared definition")
	}
	after, _ := json.Marshal(def)
	if string(original) != string(after) {
		t.Fatal("caller draft mutated")
	}
	def.Widgets = nil
	if _, err = PrepareAnalyticsMutation("create", "", "f324ce3b-14d1-4c55-b87a-15438a181202", "", &def, catalog); err == nil {
		t.Fatal("missing widgets accepted")
	}
}
func TestAnalyticsSavedQueryRejectsChangedCatalog(t *testing.T) {
	app, st, _, ctx, _ := analyticsApplicationFixture(t)
	st.board.Definition.Widgets[0].Query.Columns = append(st.board.Definition.Widgets[0].Query.Columns, "removed.catalog_field")
	read, err := app.Read(ctx, st.board.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = app.QueryWidget(ctx, st.board.ID, st.board.Definition.Widgets[0].ID, domain.AnalyticsSavedQueryRequest{DefinitionRevision: "1", ContextToken: read.ExecutionContext.Token})
	var problem *domain.Error
	if !errors.As(err, &problem) || problem.Kind != "catalog_changed" {
		t.Fatal("saved schema incompatibility must trigger catalog recovery", err)
	}
}
