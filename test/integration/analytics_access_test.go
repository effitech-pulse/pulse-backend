package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func analyticsHTTPFixture(t *testing.T) (*application, http.Handler, *service.Access, *http.Cookie, *http.Cookie, *http.Cookie, *pgxpool.Pool) {
	t.Helper()
	pool := testDB(t)
	app := New(testConfig(), pool, &fakeML{})
	access, err := service.NewAccess(app.store, true)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := access.Bootstrap(context.Background(), accountInput("anaadmin", "admin"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := domain.WithPrincipal(context.Background(), domain.AccountPrincipal(admin))
	for _, role := range []string{"viewer", "technologist"} {
		if _, err = access.Create(ctx, accountInput("ana"+role, role)); err != nil {
			t.Fatal(err)
		}
	}
	tokens, _ := service.NewAnalyticsTokens([]byte("12345678901234567890123456789012"))
	app.http.Access = access
	app.http.AnalyticsBoards = service.NewAnalyticsBoards(postgres.NewAnalyticsBoardStore(pool), postgres.NewAnalyticsQueryStore(pool), service.AnalyticsCatalog{}, service.AnalyticsPolicy{Enabled: true}, tokens)
	h := app.Handler()
	return app, h, access, loginCookie(t, h, "anaadmin"), loginCookie(t, h, "anatechnologist"), loginCookie(t, h, "anaviewer"), pool
}
func TestAnalyticsRoutesEnforceNewPolicyWithoutOpeningLegacy(t *testing.T) {
	app, h, _, admin, tech, viewer, _ := analyticsHTTPFixture(t)
	authRequest(t, h, "GET", "/api/v1/analytics/capabilities", "", nil, 401)
	for _, cookie := range []*http.Cookie{admin, tech} {
		w := authRequest(t, h, "GET", "/api/v1/analytics/capabilities", "", cookie, 200)
		var caps domain.AnalyticsCapabilities
		if err := json.Unmarshal(w.Body.Bytes(), &caps); err != nil || !caps.Enabled || !caps.CanQuery || caps.Namespace != "account" {
			t.Fatal(w.Body.String(), err)
		}
		authRequest(t, h, "GET", "/api/v1/analytics/catalog", "", cookie, 200)
		authRequest(t, h, "GET", "/api/v1/analytics/boards", "", cookie, 200)
		authRequest(t, h, "POST", "/api/v1/analytics/catalog/options", `{"kind":"field","dataset_id":"wells","field_id":"well.id"}`, cookie, 200)
	}
	w := authRequest(t, h, "GET", "/api/v1/analytics/capabilities", "", viewer, 200)
	var caps domain.AnalyticsCapabilities
	_ = json.Unmarshal(w.Body.Bytes(), &caps)
	if caps.Enabled || caps.CanRead {
		t.Fatal("viewer enabled")
	}
	authRequest(t, h, "GET", "/api/v1/analytics/boards", "", viewer, 403)
	for _, path := range []string{"/integrations", "/telemetry", "/telemetry/bounds", "/analytics/status", "/analytics/dashboards/1/embed"} {
		authRequest(t, h, "GET", "/api/v1"+path, "", tech, 403)
	}
	// Separate shared legacy namespace comes only from the server profile.
	app.http.Access = nil
	tokens, _ := service.NewAnalyticsTokens([]byte("12345678901234567890123456789012"))
	app.http.AnalyticsBoards = service.NewAnalyticsBoards(nil, nil, service.AnalyticsCatalog{}, service.AnalyticsPolicy{Enabled: true, Legacy: true}, tokens)
	legacy := app.Handler()
	w = authRequest(t, legacy, "GET", "/api/v1/analytics/capabilities", "", nil, 200)
	_ = json.Unmarshal(w.Body.Bytes(), &caps)
	if !caps.Enabled || caps.Namespace != "legacy_workspace" {
		t.Fatal(w.Body.String())
	}
}
func TestAnalyticsSavedQueryLoadsServerDefinitionHTTP(t *testing.T) {
	_, h, _, admin, tech, _, _ := analyticsHTTPFixture(t)
	def := service.NewAnalyticsDashboard(uuid.NewString())
	raw, _ := json.Marshal(domain.AnalyticsCreateRequest{RequestID: uuid.NewString(), Definition: def})
	created := authRequest(t, h, "POST", "/api/v1/analytics/boards", string(raw), tech, 201)
	var receipt domain.AnalyticsMutationReceipt
	_ = json.Unmarshal(created.Body.Bytes(), &receipt)
	path := "/api/v1/analytics/boards/" + receipt.BoardID
	authRequest(t, h, "GET", path, "", admin, 404)
	read := authRequest(t, h, "GET", path, "", tech, 200)
	var board domain.AnalyticsBoardResponse
	_ = json.Unmarshal(read.Body.Bytes(), &board)
	// Optional arrays omitted by a legal API client are canonical [] on read.
	for _, fragment := range []string{`"group_by":[]`, `"metrics":[]`, `"where":[]`, `"having":[]`, `"interactions":[]`} {
		if !strings.Contains(read.Body.String(), fragment) {
			t.Fatal("non-canonical definition", read.Body.String())
		}
	}
	replay := authRequest(t, h, "POST", "/api/v1/analytics/boards", string(raw), tech, 201)
	if replay.Body.String() != created.Body.String() {
		t.Fatal("canonical replay changed receipt")
	}
	qpath := path + "/widgets/" + def.Widgets[0].ID + "/query"
	body, _ := json.Marshal(domain.AnalyticsSavedQueryRequest{DefinitionRevision: receipt.Revision, ContextToken: board.ExecutionContext.Token, Page: domain.AnalyticsPage{Size: 50}})
	authRequest(t, h, "POST", qpath, string(body), tech, 200)
	for _, field := range []string{"query", "policy", "owner", "run_id", "widget"} {
		var obj map[string]any
		_ = json.Unmarshal(body, &obj)
		obj[field] = map[string]any{}
		invalid, _ := json.Marshal(obj)
		authRequest(t, h, "POST", qpath, string(invalid), tech, 400)
	}
	authRequest(t, h, "POST", qpath, `{"definition_revision":"999","context_token":"x","runtime":{"filters":[]},"page":{"size":50}}`, tech, 409)
}
func TestAnalyticsMutationConflictCodesAndStableReplay(t *testing.T) {
	_, h, _, _, tech, _, _ := analyticsHTTPFixture(t)
	def := service.NewAnalyticsDashboard(uuid.NewString())
	in := domain.AnalyticsCreateRequest{RequestID: uuid.NewString(), Definition: def}
	raw, _ := json.Marshal(in)
	first := authRequest(t, h, "POST", "/api/v1/analytics/boards", string(raw), tech, 201)
	replay := authRequest(t, h, "POST", "/api/v1/analytics/boards", string(raw), tech, 201)
	if first.Body.String() != replay.Body.String() {
		t.Fatal("unstable receipt")
	}
	in.Definition.Title = "Different"
	raw, _ = json.Marshal(in)
	conflict := authRequest(t, h, "POST", "/api/v1/analytics/boards", string(raw), tech, 409)
	var problem struct {
		Code     string `json:"code"`
		Revision string `json:"revision"`
	}
	_ = json.Unmarshal(conflict.Body.Bytes(), &problem)
	if problem.Code != "idempotency_conflict" {
		t.Fatal(conflict.Body.String())
	}
	var receipt domain.AnalyticsMutationReceipt
	_ = json.Unmarshal(first.Body.Bytes(), &receipt)
	upd, _ := json.Marshal(domain.AnalyticsUpdateRequest{RequestID: uuid.NewString(), ExpectedRevision: "9", Definition: def})
	conflict = authRequest(t, h, "PUT", "/api/v1/analytics/boards/"+receipt.BoardID, string(upd), tech, 409)
	_ = json.Unmarshal(conflict.Body.Bytes(), &problem)
	if problem.Code != "revision_conflict" || problem.Revision != "1" {
		t.Fatal(conflict.Body.String())
	}
}

type analyticsAfterQuery struct {
	service.AnalyticsQueryStore
	after func()
}

func (q analyticsAfterQuery) Execute(ctx context.Context, a domain.AnalyticsAccess, p domain.AnalyticsPlan, pin domain.AnalyticsExecutionPin, page domain.AnalyticsQueryPage) (domain.AnalyticsQueryBatch, error) {
	out, err := q.AnalyticsQueryStore.Execute(ctx, a, p, pin, page)
	if q.after != nil {
		q.after()
	}
	return out, err
}
func TestAnalyticsScopeShrinkDuringIOAndReplayHTTP(t *testing.T) {
	app, h, access, admin, tech, _, pool := analyticsHTTPFixture(t)
	authRequest(t, h, "POST", "/api/v1/wells", `{"ngdu":0,"department":0}`, admin, 201)
	def := service.NewAnalyticsDashboard(uuid.NewString())
	in := domain.AnalyticsCreateRequest{RequestID: uuid.NewString(), Definition: def}
	raw, _ := json.Marshal(in)
	created := authRequest(t, h, "POST", "/api/v1/analytics/boards", string(raw), tech, 201)
	var receipt domain.AnalyticsMutationReceipt
	_ = json.Unmarshal(created.Body.Bytes(), &receipt)
	path := "/api/v1/analytics/boards/" + receipt.BoardID
	read := authRequest(t, h, "GET", path, "", tech, 200)
	var board domain.AnalyticsBoardResponse
	_ = json.Unmarshal(read.Body.Bytes(), &board)
	tokens, _ := service.NewAnalyticsTokens([]byte("12345678901234567890123456789012"))
	query := analyticsAfterQuery{AnalyticsQueryStore: postgres.NewAnalyticsQueryStore(pool), after: func() {
		if _, err := pool.Exec(context.Background(), `UPDATE auth_user SET scope='{"funds":["operational"],"ngdus":[]}' WHERE login='anatechnologist'`); err != nil {
			t.Fatal(err)
		}
	}}
	app.http.AnalyticsBoards = service.NewAnalyticsBoards(postgres.NewAnalyticsBoardStore(pool), query, service.AnalyticsCatalog{}, service.AnalyticsPolicy{Enabled: true}, tokens)
	body, _ := json.Marshal(domain.AnalyticsSavedQueryRequest{DefinitionRevision: receipt.Revision, ContextToken: board.ExecutionContext.Token, Page: domain.AnalyticsPage{Size: 50}})
	qpath := path + "/widgets/" + def.Widgets[0].ID + "/query"
	result := authRequest(t, h, "POST", qpath, string(body), tech, 403)
	var problem struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(result.Body.Bytes(), &problem)
	if problem.Code != "scope_changed" {
		t.Fatal(result.Body.String())
	}
	if _, err := pool.Exec(context.Background(), `UPDATE auth_user SET scope='{"funds":["operational"]}' WHERE login='anatechnologist'`); err != nil {
		t.Fatal(err)
	}
	query.after = func() {
		if err := access.Logout(context.Background(), tech.Value); err != nil {
			t.Fatal(err)
		}
	}
	app.http.AnalyticsBoards = service.NewAnalyticsBoards(postgres.NewAnalyticsBoardStore(pool), query, service.AnalyticsCatalog{}, service.AnalyticsPolicy{Enabled: true}, tokens)
	authRequest(t, h, "POST", qpath, string(body), tech, 401)
	authRequest(t, h, "POST", "/api/v1/analytics/boards", string(raw), tech, 401)
}
func TestAnalyticsExecutionContextRejectsMixedRunAndRevisionHTTP(t *testing.T) {
	app, h, _, admin, _, _, pool := analyticsHTTPFixture(t)
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		u := int64(-900000 - i)
		if _, err := app.store.CreateWell(ctx, domain.Well{UnitekID: &u, NGDU: -900, Department: -900, FundType: "presentation", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.store.CaptureCohort(ctx, "aq-test"); err != nil {
		t.Fatal(err)
	}
	scope, err := service.NewFundScope(ctx, app.store, "aq-test")
	if err != nil {
		t.Fatal(err)
	}
	aqSnapshot(t, pool, 100, `[{"app_well_id":1,"status":"error","reason_code":"input_error","result":null}]`)
	tokens, _ := service.NewAnalyticsTokens([]byte("12345678901234567890123456789012"))
	app.http.AnalyticsBoards = service.NewAnalyticsBoards(postgres.NewAnalyticsBoardStore(pool), postgres.NewAnalyticsQueryStore(pool), service.AnalyticsCatalog{CohortProfile: true}, service.AnalyticsPolicy{Enabled: true, Scope: scope}, tokens)
	def := service.NewAnalyticsDashboard(uuid.NewString())
	def.Widgets[0].Query = domain.AnalyticsQueryDefinition{DatasetID: "cohort_outcomes", Mode: "rows", Columns: []string{"cohort.run_id", "cohort.status"}}
	def.Widgets[0].DefaultSort = nil
	second := def.Widgets[0]
	second.ID = uuid.NewString()
	def.Widgets = append(def.Widgets, second)
	def.Layouts = domain.AnalyticsLayouts{LG: []domain.AnalyticsGridItem{{WidgetID: def.Widgets[0].ID, W: 6, H: 8}, {WidgetID: second.ID, X: 6, W: 6, H: 8}}}
	raw, _ := json.Marshal(domain.AnalyticsCreateRequest{RequestID: uuid.NewString(), Definition: def})
	created := authRequest(t, h, "POST", "/api/v1/analytics/boards", string(raw), admin, 201)
	var receipt domain.AnalyticsMutationReceipt
	_ = json.Unmarshal(created.Body.Bytes(), &receipt)
	path := "/api/v1/analytics/boards/" + receipt.BoardID
	read := authRequest(t, h, "GET", path, "", admin, 200)
	var board domain.AnalyticsBoardResponse
	_ = json.Unmarshal(read.Body.Bytes(), &board)
	if board.ExecutionContext.CohortRunID == nil || *board.ExecutionContext.CohortRunID != "100" {
		t.Fatal(read.Body.String())
	}
	aqSnapshot(t, pool, 102, `[{"app_well_id":1,"status":"insufficient","reason_code":"new","result":null}]`)
	query := domain.AnalyticsSavedQueryRequest{DefinitionRevision: "1", ContextToken: board.ExecutionContext.Token, Page: domain.AnalyticsPage{Size: 50}}
	for _, widget := range def.Widgets {
		body, _ := json.Marshal(query)
		result := authRequest(t, h, "POST", path+"/widgets/"+widget.ID+"/query", string(body), admin, 200)
		var got domain.AnalyticsQueryResult
		_ = json.Unmarshal(result.Body.Bytes(), &got)
		if len(got.Rows) != 1 || string(got.Rows[0][0]) != `"100"` || got.Meta.CohortRunID == nil || *got.Meta.CohortRunID != "100" {
			t.Fatal(result.Body.String())
		}
	}
	read = authRequest(t, h, "GET", path, "", admin, 200)
	_ = json.Unmarshal(read.Body.Bytes(), &board)
	if board.ExecutionContext.CohortRunID == nil || *board.ExecutionContext.CohortRunID != "102" {
		t.Fatal(read.Body.String())
	}
	query.ContextToken += "x"
	body, _ := json.Marshal(query)
	authRequest(t, h, "POST", path+"/widgets/"+def.Widgets[0].ID+"/query", string(body), admin, 409)
	query.ContextToken = board.ExecutionContext.Token
	query.DefinitionRevision = "2"
	body, _ = json.Marshal(query)
	authRequest(t, h, "POST", path+"/widgets/"+def.Widgets[0].ID+"/query", string(body), admin, 409)
	// Scoped options are saved snapshots only, and hidden/missing batch returns no labels.
	authRequest(t, h, "POST", "/api/v1/analytics/catalog/options", `{"kind":"cohort_run","values":["100"]}`, admin, 200)
	authRequest(t, h, "POST", "/api/v1/analytics/catalog/options", `{"kind":"cohort_run","values":["100","999"]}`, admin, 404)
}
