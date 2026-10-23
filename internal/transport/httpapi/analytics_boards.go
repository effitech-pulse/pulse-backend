package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// Only these new paths enter the builder policy. Legacy embed/integration/raw
// telemetry permissions remain owned by their existing middleware and services.
func analyticsBuilderRoute(path, method string) bool {
	switch path {
	case "/analytics/capabilities", "/analytics/catalog":
		return method == "GET"
	case "/analytics/catalog/options", "/analytics/queries/preview", "/analytics/boards/:board_id/widgets/:widget_id/query":
		return method == "POST"
	case "/analytics/boards":
		return method == "GET" || method == "POST"
	case "/analytics/boards/:board_id":
		return method == "GET" || method == "PUT" || method == "DELETE"
	}
	return false
}
func (s *Server) builder(c *gin.Context) (*service.AnalyticsBoards, context.Context) {
	identity := func(ctx context.Context) (domain.Principal, error) {
		if s.Access.Enabled() {
			token, _ := c.Cookie(sessionCookie)
			return s.Access.Identify(ctx, token)
		}
		return domain.Principal{Role: "admin", Name: "Локальный сеанс", Mechanism: "legacy", Scope: domain.AccessScope{Funds: []string{"operational", "presentation"}}}, nil
	}
	ctx := service.WithAnalyticsIdentity(c.Request.Context(), identity)
	app := s.AnalyticsBoards
	if app == nil {
		app = service.NewAnalyticsBoards(nil, nil, service.AnalyticsCatalog{}, service.AnalyticsPolicy{Legacy: !s.Access.Enabled()}, nil)
	}
	c.Header("Cache-Control", "no-store")
	return app, ctx
}
func analyticsDecode(c *gin.Context, dest any) error {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10))
	dec.DisallowUnknownFields()
	if e := dec.Decode(dest); e != nil {
		return domain.NewError("malformed_request", "malformed_request")
	}
	var extra any
	if e := dec.Decode(&extra); e != io.EOF {
		return domain.NewError("malformed_request", "malformed_request")
	}
	return nil
}
func analyticsError(c *gin.Context, err error) error {
	if err == nil {
		return nil
	}
	var conflict *service.AnalyticsRevisionConflict
	if errors.As(err, &conflict) {
		return writeJSON(c, 409, struct {
			Code     string `json:"code"`
			Message  string `json:"message"`
			Revision string `json:"revision"`
		}{"revision_conflict", "revision_conflict", conflict.Revision})
	}
	code := "source_unavailable"
	status := 503
	var pgCancellation interface{ SQLState() string }
	var de *domain.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || (errors.As(err, &pgCancellation) && pgCancellation.SQLState() == "57014") {
		code = "query_timeout"
		status = 504
	} else if errors.As(err, &de) {
		switch string(de.Kind) {
		case "malformed_request":
			code = "malformed_request"
			status = 400
		case "context_expired", "revision_conflict", "idempotency_conflict", "catalog_changed":
			code = string(de.Kind)
			status = 409
		case "scope_changed":
			code = "scope_changed"
			status = 403
		case "limit_exceeded", "incomplete_source":
			code = string(de.Kind)
			status = 422
		case "capacity":
			code = "capacity"
			status = 429
		case string(domain.Unauthorized):
			code = "unauthorized"
			status = 401
		case string(domain.Forbidden):
			code = "forbidden"
			if de.Message == "scope_changed" {
				code = "scope_changed"
			}
			status = 403
		case string(domain.Missing):
			code = "not_found"
			status = 404
		case string(domain.Limited):
			code = "capacity"
			status = 429
		case string(domain.Duplicate):
			code = "revision_conflict"
			if de.Message == "analytics_idempotency_conflict" {
				code = "idempotency_conflict"
			}
			status = 409
		case string(domain.Invalid):
			code = "invalid_definition"
			status = 422
			switch strings.TrimPrefix(de.Message, "Некорректный запрос аналитики: ") {
			case "input_budget_exceeded", "output_budget_exceeded", "result_budget_exceeded":
				code = "limit_exceeded"
			case "incomplete_source":
				code = "incomplete_source"
			}
			if strings.HasPrefix(de.Message, "Некорректная аналитика: runtime") || strings.HasPrefix(de.Message, "Некорректная аналитика: filter") {
				code = "invalid_filter"
			}
			if strings.HasPrefix(de.Message, "Некорректная аналитика: sort") {
				code = "invalid_sort"
			}
		}
	}
	if status == 429 {
		c.Header("Retry-After", "1")
	}
	return writeJSON(c, status, struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code, code})
}
func analyticsRespond[T any](c *gin.Context, status int, v T, e error) error {
	if e != nil {
		return analyticsError(c, e)
	}
	raw, e := json.Marshal(v)
	if e != nil {
		return analyticsError(c, e)
	}
	if len(raw)+1 > 2<<20 {
		return analyticsError(c, domain.NewError("limit_exceeded", "limit_exceeded"))
	}
	c.Data(status, "application/json", append(raw, '\n'))
	return nil
}
func (s *Server) builderCapabilities(c *gin.Context) error {
	a, ctx := s.builder(c)
	v, e := a.Capabilities(ctx)
	return analyticsRespond(c, 200, v, e)
}
func (s *Server) builderCatalog(c *gin.Context) error {
	a, ctx := s.builder(c)
	v, e := a.Catalog(ctx)
	return analyticsRespond(c, 200, v, e)
}
func (s *Server) builderOptions(c *gin.Context) error {
	var in domain.AnalyticsOptionRequest
	if e := analyticsDecode(c, &in); e != nil {
		return analyticsError(c, e)
	}
	a, ctx := s.builder(c)
	v, e := a.Options(ctx, in)
	return analyticsRespond(c, 200, v, e)
}
func (s *Server) builderList(c *gin.Context) error {
	n, e := limit(c, 20, 100)
	if e != nil {
		return analyticsError(c, e)
	}
	a, ctx := s.builder(c)
	v, e := a.List(ctx, domain.AnalyticsPage{Size: n, Cursor: c.Query("cursor")})
	return analyticsRespond(c, 200, v, e)
}
func (s *Server) builderRead(c *gin.Context) error {
	a, ctx := s.builder(c)
	v, e := a.Read(ctx, c.Param("board_id"))
	return analyticsRespond(c, 200, v, e)
}
func (s *Server) builderCreate(c *gin.Context) error {
	var in domain.AnalyticsCreateRequest
	if e := analyticsDecode(c, &in); e != nil {
		return analyticsError(c, e)
	}
	a, ctx := s.builder(c)
	v, e := a.Create(ctx, in)
	return analyticsRespond(c, 201, v, e)
}
func (s *Server) builderUpdate(c *gin.Context) error {
	var in domain.AnalyticsUpdateRequest
	if e := analyticsDecode(c, &in); e != nil {
		return analyticsError(c, e)
	}
	a, ctx := s.builder(c)
	v, e := a.Update(ctx, c.Param("board_id"), in)
	return analyticsRespond(c, 200, v, e)
}
func (s *Server) builderDelete(c *gin.Context) error {
	var in domain.AnalyticsDeleteRequest
	if e := analyticsDecode(c, &in); e != nil {
		return analyticsError(c, e)
	}
	a, ctx := s.builder(c)
	v, e := a.Delete(ctx, c.Param("board_id"), in)
	return analyticsRespond(c, 200, v, e)
}
func (s *Server) builderPreview(c *gin.Context) error {
	var in domain.AnalyticsPreviewRequest
	if e := analyticsDecode(c, &in); e != nil {
		return analyticsError(c, e)
	}
	a, ctx := s.builder(c)
	v, e := a.Preview(ctx, in)
	return analyticsRespond(c, 200, v, e)
}
func (s *Server) builderQuery(c *gin.Context) error {
	var in domain.AnalyticsSavedQueryRequest
	if e := analyticsDecode(c, &in); e != nil {
		return analyticsError(c, e)
	}
	a, ctx := s.builder(c)
	v, e := a.QueryWidget(ctx, c.Param("board_id"), c.Param("widget_id"), in)
	return analyticsRespond(c, 200, v, e)
}
