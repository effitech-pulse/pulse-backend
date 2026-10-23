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

// T8 regressions reproduce the real application boundaries.
type reviewPagingStore struct{ *analyticsTestStore }

func (s reviewPagingStore) List(context.Context, domain.AnalyticsAccess, domain.AnalyticsBoardListPage) (domain.AnalyticsBoardListBatch, error) {
	return domain.AnalyticsBoardListBatch{NextKey: &domain.AnalyticsBoardListKey{ID: "f324ce3b-14d1-4c55-b87a-15438a181200", UpdatedAt: time.Now().UTC()}}, nil
}
func TestReviewListCursorOriginalExpiry(t *testing.T) {
	app, st, _, ctx, _ := analyticsApplicationFixture(t)
	app.store = reviewPagingStore{st}
	ac, e := app.access(ctx, true)
	if e != nil {
		t.Fatal(e)
	}
	b := analyticsListBinding(ac)
	b.ExpiresAt = time.Now().UTC().Add(time.Minute)
	tok, e := app.tokens.EncodeBoardListCursor(domain.AnalyticsBoardListKey{}, b)
	if e != nil {
		t.Fatal(e)
	}
	out, e := app.List(ctx, domain.AnalyticsPage{Size: 1, Cursor: tok})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = app.tokens.DecodeBoardListCursor(*out.NextCursor, b, time.Now().UTC().Add(2*time.Minute)); e == nil {
		t.Fatal("continued cursor remained valid after original expiry")
	}
}
func TestReviewTelemetryAggregateUnits(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	schema.Channels[0].Unit = "Hz"
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{Size: 1})
	if e != nil {
		t.Fatal(e)
	}
	if b.Columns[0].Unit != "Hz" {
		t.Fatalf("avg(F_out) unit=%q, want Hz", b.Columns[0].Unit)
	}
}

type reviewSelectorQuery struct {
	AnalyticsQueryStore
	revoked *bool
}

func (q reviewSelectorQuery) Options(context.Context, domain.AnalyticsAccess, domain.AnalyticsOptionsQuery, domain.AnalyticsOptionsPage) (domain.AnalyticsOptionsBatch, error) {
	if *q.revoked {
		return domain.AnalyticsOptionsBatch{}, domain.NewError(domain.Missing, "selector unavailable")
	}
	return domain.AnalyticsOptionsBatch{}, nil
}
func TestReviewMutationSelectorRecheckAfterIO(t *testing.T) {
	app, st, _, ctx, _ := analyticsApplicationFixture(t)
	revoked := false
	app.query = reviewSelectorQuery{app.query, &revoked}
	st.after = func() { revoked = true }
	def := st.board.Definition
	def.Widgets[0].Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{json.RawMessage(`"1"`)}}}}
	out, e := app.Create(ctx, domain.AnalyticsCreateRequest{RequestID: "f324ce3b-14d1-4c55-b87a-15438a181202", Definition: def})
	if e == nil {
		t.Fatalf("receipt returned after selector became unavailable during store I/O: %+v", out)
	}
}

type reviewPagingQuery struct{ AnalyticsQueryStore }

func (q reviewPagingQuery) Options(context.Context, domain.AnalyticsAccess, domain.AnalyticsOptionsQuery, domain.AnalyticsOptionsPage) (domain.AnalyticsOptionsBatch, error) {
	return domain.AnalyticsOptionsBatch{NextKey: &domain.AnalyticsOptionsKey{ID: "2"}}, nil
}
func TestReviewOptionsCursorOriginalExpiry(t *testing.T) {
	app, _, q, ctx, _ := analyticsApplicationFixture(t)
	app.query = reviewPagingQuery{q}
	ac, e := app.access(ctx, true)
	if e != nil {
		t.Fatal(e)
	}
	c, e := app.catalog.Build(ctx, ac)
	if e != nil {
		t.Fatal(e)
	}
	query := domain.AnalyticsOptionsQuery{Kind: "field", DatasetID: "wells", FieldID: "well.id"}
	binding := domain.AnalyticsOptionsBinding{List: analyticsListBinding(ac), CatalogRevision: c.Revision, RequestDigest: analyticsDigest(query)}
	binding.List.ExpiresAt = time.Now().Add(time.Minute)
	token, e := app.tokens.EncodeOptionsCursor(domain.AnalyticsOptionsKey{ID: "1"}, binding)
	if e != nil {
		t.Fatal(e)
	}
	dataset, field := "wells", "well.id"
	out, e := app.Options(ctx, domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field, Cursor: token, Limit: 1})
	if e != nil || out.NextCursor == nil {
		t.Fatal(out, e)
	}
	if _, e = app.tokens.DecodeOptionsCursor(*out.NextCursor, binding, time.Now().Add(2*time.Minute)); e == nil {
		t.Fatal("continued options cursor extended original expiry")
	}
}
func TestReviewTelemetryMetricAndHistogramUnits(t *testing.T) {
	for _, kind := range []string{"table", "kpi", "line", "category_bar"} {
		for _, op := range []string{"avg", "min", "max", "count", "count_rows"} {
			t.Run(kind+"/"+op, func(t *testing.T) {
				schema, p, a, pin, set := atFixture()
				schema.Channels[0].Unit = "Hz"
				p.Kind = kind
				p.Query.Metrics = []domain.AnalyticsMetric{{ID: "value", Op: op, FieldID: "channel:F_out"}}
				if op == "count_rows" {
					p.Query.Metrics[0].FieldID = ""
					p.TelemetryChannels = []string{"F_out"}
				}
				if kind == "line" {
					p.Query.GroupBy = []domain.AnalyticsDimension{{FieldID: "telemetry.timestamp", Bucket: "day"}}
				}
				if kind == "category_bar" {
					p.Query.GroupBy = []domain.AnalyticsDimension{{FieldID: "telemetry.quality"}}
				}
				b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
				if e != nil {
					t.Fatal(e)
				}
				want := "Hz"
				if op == "count" || op == "count_rows" {
					want = ""
				}
				if b.Columns[len(b.Columns)-1].Unit != want {
					t.Fatal(b.Columns)
				}
			})
		}
	}
	schema, p, a, pin, set := atFixture()
	schema.Channels[0].Unit = "Hz"
	p.Kind = "histogram"
	p.Query.Mode = "histogram"
	p.Query.Metrics = nil
	p.Query.Histogram = &domain.AnalyticsHistogram{FieldID: "channel:F_out", BinCount: 2}
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || b.Columns[0].Unit != "Hz" || b.Columns[1].Unit != "Hz" || b.Columns[2].Unit != "" {
		t.Fatal(b.Columns, e)
	}
}

type reviewTimeoutExecutor struct{}

func (reviewTimeoutExecutor) Execute(context.Context, domain.AnalyticsAccess, domain.AnalyticsPlan, domain.AnalyticsExecutionPin, domain.AnalyticsQueryPage) (domain.AnalyticsQueryBatch, error) {
	return domain.AnalyticsQueryBatch{}, context.DeadlineExceeded
}
func TestReviewTelemetryTimeoutReleasesQuerySlot(t *testing.T) {
	app, _, _, ctx, _ := analyticsApplicationFixture(t)
	schema, p, _, _, _ := atFixture()
	app.catalog = AnalyticsCatalog{Schema: &schema, ReadProfiles: []domain.AnalyticsReadProfile{{ID: "local_stored", InputResolution: "sample"}}}
	app.WithTelemetry(reviewTimeoutExecutor{})
	w := analyticsTestWidget()
	w.Query = p.Query
	w.Kind = "kpi"
	for range 5 {
		out, e := app.Preview(ctx, domain.AnalyticsPreviewRequest{Widget: w, Timezone: "Europe/Moscow", CohortRun: domain.AnalyticsRunRef{Kind: "latest"}})
		if !errors.Is(e, context.DeadlineExceeded) || len(out.Rows) > 0 {
			t.Fatal("timeout leaked slot/result", e)
		}
	}
}
func TestReviewDeleteDoesNotReauthorizeUnavailableSelectors(t *testing.T) {
	app, st, _, ctx, _ := analyticsApplicationFixture(t)
	revoked := true
	app.query = reviewSelectorQuery{app.query, &revoked}
	out, e := app.Delete(ctx, st.board.ID, domain.AnalyticsDeleteRequest{RequestID: "f324ce3b-14d1-4c55-b87a-15438a181202", ExpectedRevision: "1"})
	if e != nil || out.BoardID != st.board.ID {
		t.Fatal("owner delete blocked by selectors", out, e)
	}
}
