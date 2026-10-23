package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/observability"
)

// AnalyticsRevisionConflict carries only the currently owned safe revision.
type AnalyticsRevisionConflict struct{ Revision string }

func (e *AnalyticsRevisionConflict) Error() string { return "revision_conflict" }

// AnalyticsIdentity is installed by trusted transport and rereads the session and
// account each time. It must never capture a Principal snapshot or enter a DTO.
type AnalyticsIdentity func(context.Context) (domain.Principal, error)
type analyticsIdentityKey struct{}

func WithAnalyticsIdentity(ctx context.Context, identity AnalyticsIdentity) context.Context {
	return context.WithValue(ctx, analyticsIdentityKey{}, identity)
}

// AnalyticsExecutor is the T5 injection seam. Telemetry does not fall back to SQL.
type AnalyticsExecutor interface {
	Execute(context.Context, domain.AnalyticsAccess, domain.AnalyticsPlan, domain.AnalyticsExecutionPin, domain.AnalyticsQueryPage) (domain.AnalyticsQueryBatch, error)
}
type AnalyticsBoards struct {
	store     AnalyticsBoardStore
	query     AnalyticsQueryStore
	telemetry AnalyticsExecutor
	catalog   AnalyticsCatalog
	policy    AnalyticsPolicy
	tokens    AnalyticsTokens
	mu        sync.Mutex
	actors    map[string]int
	running   int
}

func NewAnalyticsBoards(store AnalyticsBoardStore, query AnalyticsQueryStore, catalog AnalyticsCatalog, policy AnalyticsPolicy, tokens AnalyticsTokens) *AnalyticsBoards {
	return &AnalyticsBoards{store: store, query: query, catalog: catalog, policy: policy, tokens: tokens, actors: map[string]int{}}
}
func (a *AnalyticsBoards) WithTelemetry(executor AnalyticsExecutor) *AnalyticsBoards {
	a.telemetry = executor
	return a
}
func (a *AnalyticsBoards) access(ctx context.Context, required bool) (domain.AnalyticsAccess, error) {
	identity, ok := ctx.Value(analyticsIdentityKey{}).(AnalyticsIdentity)
	if !ok || identity == nil {
		return domain.AnalyticsAccess{}, analyticsProblem("unauthorized")
	}
	p, e := identity(ctx)
	if e != nil {
		return domain.AnalyticsAccess{}, e
	}
	access, e := a.policy.Resolve(domain.WithPrincipal(ctx, p))
	if e != nil {
		return domain.AnalyticsAccess{}, e
	}
	if required && !access.Enabled {
		return domain.AnalyticsAccess{}, analyticsProblem("forbidden")
	}
	return access, nil
}
func analyticsActor(v domain.AnalyticsAccess) string {
	if v.OwnerAccountID != nil {
		return "account:" + strconv.FormatInt(*v.OwnerAccountID, 10)
	}
	return "legacy:shared"
}
func (a *AnalyticsBoards) current(ctx context.Context, before domain.AnalyticsAccess, required bool) error {
	after, e := a.access(ctx, required)
	if e != nil {
		return e
	}
	if after.ScopeRevision != before.ScopeRevision || after.Namespace != before.Namespace || analyticsActor(after) != analyticsActor(before) {
		return analyticsProblem("scope_changed")
	}
	return nil
}
func (a *AnalyticsBoards) Capabilities(ctx context.Context) (domain.AnalyticsCapabilities, error) {
	ac, e := a.access(ctx, false)
	if e != nil {
		return domain.AnalyticsCapabilities{}, e
	}
	c, e := a.catalog.Build(ctx, ac)
	if e != nil {
		return domain.AnalyticsCapabilities{}, e
	}
	if e = a.current(ctx, ac, false); e != nil {
		return domain.AnalyticsCapabilities{}, e
	}
	return domain.AnalyticsCapabilities{AnalyticsAccess: ac, Datasets: c.Datasets, Limits: c.Limits}, nil
}
func (a *AnalyticsBoards) Catalog(ctx context.Context) (domain.AnalyticsCatalog, error) {
	ac, e := a.access(ctx, true)
	if e != nil {
		return domain.AnalyticsCatalog{}, e
	}
	c, e := a.catalog.Build(ctx, ac)
	if e == nil {
		e = a.current(ctx, ac, true)
	}
	if e != nil {
		return domain.AnalyticsCatalog{}, e
	}
	return c, nil
}
func analyticsListBinding(ac domain.AnalyticsAccess) domain.AnalyticsListBinding {
	return domain.AnalyticsListBinding{Actor: analyticsActor(ac), Namespace: ac.Namespace, ScopeRevision: ac.ScopeRevision, CohortVersion: ac.CohortVersion, ExpiresAt: time.Now().UTC().Add(15 * time.Minute)}
}
func analyticsContextBinding(ac domain.AnalyticsAccess, board domain.AnalyticsBoard, c domain.AnalyticsCatalog) domain.AnalyticsContextBinding {
	return domain.AnalyticsContextBinding{Actor: analyticsActor(ac), Namespace: ac.Namespace, BoardID: board.ID, Revision: board.Revision, ScopeRevision: ac.ScopeRevision, CohortVersion: ac.CohortVersion, CatalogRevision: c.Revision}
}
func (a *AnalyticsBoards) List(ctx context.Context, page domain.AnalyticsPage) (domain.AnalyticsBoardListResponse, error) {
	var out domain.AnalyticsBoardListResponse
	ac, e := a.access(ctx, true)
	if e != nil {
		return out, e
	}
	if page.Size == 0 {
		page.Size = 20
	}
	if page.Size < 1 || page.Size > 100 {
		return out, analyticsProblem("limit_exceeded")
	}
	trusted := domain.AnalyticsBoardListPage{Limit: page.Size}
	binding := analyticsListBinding(ac)
	if page.Cursor != "" {
		key, expiry, err := a.tokens.DecodeBoardListContinuation(page.Cursor, binding, time.Now())
		if err != nil {
			return out, err
		}
		trusted.After = &key
		binding.ExpiresAt = expiry
	}
	batch, e := a.store.List(ctx, ac, trusted)
	if e != nil {
		return out, e
	}
	if e = a.current(ctx, ac, true); e != nil {
		return out, e
	}
	out.Items = batch.Items
	if out.Items == nil {
		out.Items = []domain.AnalyticsBoardSummary{}
	}
	if batch.NextKey != nil {
		token, err := a.tokens.EncodeBoardListCursor(*batch.NextKey, binding)
		if err != nil {
			return domain.AnalyticsBoardListResponse{}, err
		}
		out.NextCursor = &token
	}
	return out, nil
}

// selectors authorizes explicit saved/default/effective IDs in scoped batches.
// The Options adapter uses current registry scope rather than fact existence.
func (a *AnalyticsBoards) selectors(ctx context.Context, ac domain.AnalyticsAccess, def domain.DashboardDefinition, plans []domain.AnalyticsPlan) error {
	type selectorKey struct{ dataset, field string }
	groups := map[selectorKey]map[string]bool{}
	add := func(dataset string, p domain.AnalyticsPredicate) {
		if p.Target.Kind != "field" || (p.Target.ID != "well.id" && p.Target.ID != "well.ngdu_id" && p.Target.ID != "well.department_id" && p.Target.ID != "cohort.run_id") {
			return
		}
		if p.Filter.Op != "eq" && p.Filter.Op != "in" {
			return
		}
		k := selectorKey{dataset, p.Target.ID}
		if groups[k] == nil {
			groups[k] = map[string]bool{}
		}
		for _, raw := range p.Filter.Values {
			var id string
			if json.Unmarshal(raw, &id) == nil {
				groups[k][id] = true
			}
		}
	}
	for _, w := range def.Widgets {
		for _, p := range w.Query.Where {
			add(w.Query.DatasetID, p)
		}
		for _, in := range w.Interactions {
			if in.DefaultFilter != nil {
				add(w.Query.DatasetID, domain.AnalyticsPredicate{Target: in.Target, Filter: *in.DefaultFilter})
			}
		}
	}
	for _, p := range plans {
		for _, pred := range p.Query.Where {
			add(p.Query.DatasetID, pred)
		}
	}
	for k, values := range groups {
		ids := make([]string, 0, len(values))
		for id := range values {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for offset := 0; offset < len(ids); offset += 100 {
			end := min(offset+100, len(ids))
			batch := ids[offset:end]
			q := domain.AnalyticsOptionsQuery{Kind: "field", DatasetID: k.dataset, FieldID: k.field, Values: batch}
			if k.field == "cohort.run_id" {
				q = domain.AnalyticsOptionsQuery{Kind: "cohort_run", Values: batch}
			}
			if _, e := a.query.Options(ctx, ac, q, domain.AnalyticsOptionsPage{Limit: 100}); e != nil {
				var de *domain.Error
				if errors.As(e, &de) && de.Kind == domain.Missing {
					return analyticsProblem("scope_changed")
				}
				return e
			}
		}
	}
	if def.CohortRun.Kind == "selected" {
		if _, e := a.query.Options(ctx, ac, domain.AnalyticsOptionsQuery{Kind: "cohort_run", Values: []string{def.CohortRun.RunID}}, domain.AnalyticsOptionsPage{Limit: 100}); e != nil {
			var de *domain.Error
			if errors.As(e, &de) && de.Kind == domain.Missing {
				return analyticsProblem("scope_changed")
			}
			return e
		}
	}
	return a.current(ctx, ac, true)
}
func (a *AnalyticsBoards) Read(ctx context.Context, id string) (domain.AnalyticsBoardResponse, error) {
	var out domain.AnalyticsBoardResponse
	ac, e := a.access(ctx, true)
	if e != nil {
		return out, e
	}
	if !analyticsUUID.MatchString(id) {
		return out, analyticsProblem("not_found")
	}
	board, e := a.store.Get(ctx, ac, id)
	if e != nil {
		return out, e
	}
	if e = a.selectors(ctx, ac, board.Definition, nil); e != nil {
		return out, e
	}
	c, e := a.catalog.Build(ctx, ac)
	if e != nil {
		return out, e
	}
	pin, e := a.query.ResolveExecution(ctx, ac, board.Definition.CohortRun, board.Revision)
	if e != nil {
		return out, e
	}
	if e = a.current(ctx, ac, true); e != nil {
		return out, e
	}
	expires := pin.EvaluatedAt.Add(15 * time.Minute)
	token, e := a.tokens.IssueContext(domain.AnalyticsContextClaims{Binding: analyticsContextBinding(ac, board, c), Pin: pin, ExpiresAt: expires})
	if e != nil {
		return out, e
	}
	out.Board = board
	out.ExecutionContext = domain.AnalyticsExecutionContext{Token: token, EvaluatedAt: pin.EvaluatedAt, ExpiresAt: expires, CohortRunID: pin.CohortRunID, CohortAsOf: pin.CohortAsOf, DefinitionRevision: board.Revision, ScopeRevision: ac.ScopeRevision}
	return out, nil
}
func (a *AnalyticsBoards) Create(ctx context.Context, in domain.AnalyticsCreateRequest) (domain.AnalyticsMutationReceipt, error) {
	return a.mutate(ctx, "create", "", in.RequestID, "", &in.Definition)
}
func (a *AnalyticsBoards) Update(ctx context.Context, id string, in domain.AnalyticsUpdateRequest) (domain.AnalyticsMutationReceipt, error) {
	return a.mutate(ctx, "update", id, in.RequestID, in.ExpectedRevision, &in.Definition)
}
func (a *AnalyticsBoards) Delete(ctx context.Context, id string, in domain.AnalyticsDeleteRequest) (domain.AnalyticsMutationReceipt, error) {
	return a.mutate(ctx, "delete", id, in.RequestID, in.ExpectedRevision, nil)
}
func (a *AnalyticsBoards) mutate(ctx context.Context, op, id, request, revision string, def *domain.DashboardDefinition) (domain.AnalyticsMutationReceipt, error) {
	var zero domain.AnalyticsMutationReceipt
	ac, e := a.access(ctx, true)
	if e != nil {
		return zero, e
	}
	c, e := a.catalog.Build(ctx, ac)
	if e != nil {
		return zero, e
	}
	m, e := PrepareAnalyticsMutation(op, id, request, revision, def, c)
	if e != nil {
		return zero, e
	}
	if op == "update" {
		board, err := a.store.Get(ctx, ac, id)
		if err != nil {
			return zero, err
		}
		if err = a.selectors(ctx, ac, board.Definition, nil); err != nil {
			return zero, err
		}
	}
	if m.Definition != nil {
		if e = a.selectors(ctx, ac, *m.Definition, nil); e != nil {
			return zero, e
		}
	} else if e = a.current(ctx, ac, true); e != nil {
		return zero, e
	}
	receipt, e := a.store.Mutate(ctx, ac, m)
	if e != nil {
		var de *domain.Error
		if errors.As(e, &de) && de.Kind == domain.Duplicate && de.Message == "analytics_revision_conflict" {
			current, readErr := a.store.Get(ctx, ac, id)
			if readErr != nil {
				return zero, readErr
			}
			if freshErr := a.current(ctx, ac, true); freshErr != nil {
				return zero, freshErr
			}
			return zero, &AnalyticsRevisionConflict{Revision: current.Revision}
		}
		return zero, e
	}
	if e = a.current(ctx, ac, true); e != nil {
		return zero, e
	}
	if m.Definition != nil {
		if e = a.selectors(ctx, ac, *m.Definition, nil); e != nil {
			return zero, e
		}
	}
	return receipt, nil
}
func (a *AnalyticsBoards) Options(ctx context.Context, in domain.AnalyticsOptionRequest) (domain.AnalyticsOptionResponse, error) {
	var out domain.AnalyticsOptionResponse
	ac, e := a.access(ctx, true)
	if e != nil {
		return out, e
	}
	c, e := a.catalog.Build(ctx, ac)
	if e != nil {
		return out, e
	}
	in, e = ValidateAnalyticsOptions(in, c)
	if e != nil {
		return out, e
	}
	q := domain.AnalyticsOptionsQuery{Kind: in.Kind}
	if in.DatasetID != nil {
		q.DatasetID = *in.DatasetID
	}
	if in.FieldID != nil {
		q.FieldID = *in.FieldID
	}
	if in.Search != nil {
		q.Search = *in.Search
	}
	if in.Values != nil {
		q.Values = *in.Values
	}
	binding := domain.AnalyticsOptionsBinding{List: analyticsListBinding(ac), CatalogRevision: c.Revision, RequestDigest: analyticsDigest(q)}
	page := domain.AnalyticsOptionsPage{Limit: in.Limit}
	if in.Cursor != "" {
		key, expiry, err := a.tokens.DecodeOptionsContinuation(in.Cursor, binding, time.Now())
		if err != nil {
			return out, err
		}
		page.After = &key
		binding.List.ExpiresAt = expiry
	}
	batch, e := a.query.Options(ctx, ac, q, page)
	if e != nil {
		return out, e
	}
	if e = a.current(ctx, ac, true); e != nil {
		return out, e
	}
	out = domain.AnalyticsOptionResponse{Kind: in.Kind, Items: batch.Items, ScopeRevision: ac.ScopeRevision, CatalogRevision: c.Revision}
	if out.Items == nil {
		out.Items = []domain.AnalyticsOption{}
	}
	if batch.NextKey != nil {
		token, err := a.tokens.EncodeOptionsCursor(*batch.NextKey, binding)
		if err != nil {
			return domain.AnalyticsOptionResponse{}, err
		}
		out.NextCursor = &token
	}
	return out, nil
}
func (a *AnalyticsBoards) Preview(ctx context.Context, in domain.AnalyticsPreviewRequest) (domain.AnalyticsQueryResult, error) {
	var zero domain.AnalyticsQueryResult
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ac, e := a.access(ctx, true)
	if e != nil {
		return zero, e
	}
	release, e := a.acquire(ac)
	if e != nil {
		return zero, e
	}
	defer release()
	c, e := a.catalog.Build(ctx, ac)
	if e != nil {
		return zero, e
	}
	def := NewAnalyticsDashboard(in.Widget.ID)
	def.Widgets = []domain.WidgetDefinition{in.Widget}
	def.Timezone = in.Timezone
	def.CohortRun = in.CohortRun
	def = NormalizeAnalyticsLayouts(def)
	// Preview layout is irrelevant; regenerate the deterministic one-widget grids.
	def.Layouts = domain.AnalyticsLayouts{LG: []domain.AnalyticsGridItem{{WidgetID: in.Widget.ID, W: 6, H: 8}}}
	def = NormalizeAnalyticsLayouts(def)
	if e = ValidateDashboard(def, c); e != nil {
		return zero, e
	}
	plan, e := ValidateRuntime(in.Widget, domain.AnalyticsRuntime{}, c)
	if e != nil {
		return zero, e
	}
	plan.Timezone = in.Timezone
	if e = a.selectors(ctx, ac, def, []domain.AnalyticsPlan{plan}); e != nil {
		return zero, e
	}
	pin, e := a.query.ResolveExecution(ctx, ac, in.CohortRun, "")
	if e != nil {
		return zero, e
	}
	return a.execute(ctx, ac, c, def, plan, pin, domain.AnalyticsPage{Size: 50}, domain.AnalyticsCursorBinding{})
}
func (a *AnalyticsBoards) QueryWidget(ctx context.Context, id, wid string, in domain.AnalyticsSavedQueryRequest) (domain.AnalyticsQueryResult, error) {
	var zero domain.AnalyticsQueryResult
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ac, e := a.access(ctx, true)
	if e != nil {
		return zero, e
	}
	release, e := a.acquire(ac)
	if e != nil {
		return zero, e
	}
	defer release()
	if !analyticsUUID.MatchString(id) || !analyticsUUID.MatchString(wid) {
		return zero, analyticsProblem("not_found")
	}
	board, e := a.store.Get(ctx, ac, id)
	if e != nil {
		return zero, e
	}
	if e = a.current(ctx, ac, true); e != nil {
		return zero, e
	}
	if board.Revision != in.DefinitionRevision {
		return zero, &AnalyticsRevisionConflict{Revision: board.Revision}
	}
	c, e := a.catalog.Build(ctx, ac)
	if e != nil {
		return zero, e
	}
	binding := analyticsContextBinding(ac, board, c)
	pin, e := a.tokens.VerifyContext(in.ContextToken, binding, time.Now())
	if e != nil {
		return zero, e
	}
	var widget *domain.WidgetDefinition
	for i := range board.Definition.Widgets {
		if board.Definition.Widgets[i].ID == wid {
			widget = &board.Definition.Widgets[i]
			break
		}
	}
	if widget == nil {
		return zero, analyticsProblem("not_found")
	}
	// A saved definition was valid when persisted. Incompatibility with the
	// current registry needs catalog recovery; invalid temporary controls remain
	// ordinary runtime validation errors.
	if _, err := ValidateRuntime(*widget, domain.AnalyticsRuntime{}, c); err != nil {
		return zero, analyticsProblem("catalog_changed")
	}
	plan, e := ValidateRuntime(*widget, in.Runtime, c)
	if e != nil {
		return zero, e
	}
	plan.Timezone = board.Definition.Timezone
	if e = a.selectors(ctx, ac, board.Definition, []domain.AnalyticsPlan{plan}); e != nil {
		return zero, e
	}
	// Recheck the pinned immutable run without resolving latest a second time.
	if pin.CohortRunID != nil {
		selected, e := a.query.ResolveExecution(ctx, ac, domain.AnalyticsRunRef{Kind: "selected", RunID: *pin.CohortRunID}, board.Revision)
		if e != nil {
			return zero, e
		}
		if selected.CohortAsOf == nil || pin.CohortAsOf == nil || !selected.CohortAsOf.Equal(*pin.CohortAsOf) {
			return zero, analyticsProblem("context_expired")
		}
	}
	cursor := domain.AnalyticsCursorBinding{Context: binding, WidgetID: wid, ContextDigest: analyticsDigest(in.ContextToken), QueryDigest: analyticsDigest(plan), ExpiresAt: pin.EvaluatedAt.Add(15 * time.Minute)}
	return a.execute(ctx, ac, c, board.Definition, plan, pin, in.Page, cursor)
}
func (a *AnalyticsBoards) execute(ctx context.Context, ac domain.AnalyticsAccess, c domain.AnalyticsCatalog, def domain.DashboardDefinition, plan domain.AnalyticsPlan, pin domain.AnalyticsExecutionPin, page domain.AnalyticsPage, binding domain.AnalyticsCursorBinding) (result domain.AnalyticsQueryResult, resultErr error) {
	var zero domain.AnalyticsQueryResult
	if page.Size == 0 {
		page.Size = 50
	}
	if page.Size < 1 || page.Size > 500 {
		return zero, analyticsProblem("limit_exceeded")
	}
	trusted := domain.AnalyticsQueryPage{Size: page.Size}
	if page.Cursor != "" {
		key, e := a.tokens.DecodeQueryCursor(page.Cursor, binding, time.Now())
		if e != nil {
			return zero, e
		}
		trusted.After = &key
	}
	start := time.Now()
	ctx, span := observability.Start(ctx, "analytics query", trace.SpanKindInternal)
	defer func() {
		observability.Complete(ctx, span, "analytics query completed", start, resultErr, slog.String("dataset", plan.Query.DatasetID), slog.String("read_profile", plan.Query.ReadProfile), slog.Int64("input_count", result.Meta.InputCount), slog.Int("output_count", len(result.Rows)))
	}()
	if e := a.current(ctx, ac, true); e != nil {
		return zero, e
	}
	executor := AnalyticsExecutor(a.query)
	if plan.Query.DatasetID == "telemetry" {
		executor = a.telemetry
	}
	if executor == nil {
		return zero, analyticsProblem("source_unavailable")
	}
	batch, e := executor.Execute(ctx, ac, plan, pin, trusted)
	if e != nil {
		return zero, e
	}
	if e = a.selectors(ctx, ac, def, []domain.AnalyticsPlan{plan}); e != nil {
		return zero, e
	}
	batch.Meta.CatalogRevision = c.Revision
	batch.Meta.ScopeRevision = ac.ScopeRevision
	batch.Meta.ReadProfile = plan.Query.ReadProfile
	batch.Meta.DatasetID = plan.Query.DatasetID
	if pin.DefinitionRevision != "" {
		r := pin.DefinitionRevision
		batch.Meta.DefinitionRevision = &r
	} else {
		batch.Meta.DefinitionRevision = nil
	}
	if batch.Columns == nil {
		batch.Columns = []domain.AnalyticsResultColumn{}
	}
	if batch.Rows == nil {
		batch.Rows = [][]domain.AnalyticsScalar{}
	}
	if batch.Meta.Warnings == nil {
		batch.Meta.Warnings = []string{}
	}
	if batch.Meta.Channels == nil {
		batch.Meta.Channels = []domain.AnalyticsQualityCounts{}
	}
	out := domain.AnalyticsQueryResult{Columns: batch.Columns, Rows: batch.Rows, Meta: batch.Meta}
	if batch.NextKey != nil && binding.WidgetID != "" {
		token, err := a.tokens.EncodeQueryCursor(*batch.NextKey, binding)
		if err != nil {
			return zero, err
		}
		out.NextCursor = &token
	}
	raw, e := json.Marshal(out)
	if e != nil || len(raw)+1 > 2<<20 {
		return zero, analyticsProblem("limit_exceeded")
	}
	return out, nil
}

func (a *AnalyticsBoards) acquire(ac domain.AnalyticsAccess) (func(), error) {
	actor := analyticsActor(ac)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running >= 8 || a.actors[actor] >= 4 {
		return nil, analyticsProblem("capacity")
	}
	a.running++
	a.actors[actor]++
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.running--
		a.actors[actor]--
		if a.actors[actor] == 0 {
			delete(a.actors, actor)
		}
	}, nil
}
