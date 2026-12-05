package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func operatingPath(path string) bool {
	return strings.Contains(path, "/operating-reports") || strings.Contains(path, "/operating-states")
}
func (s *Server) operatingHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		if operatingPath(c.Request.URL.Path) {
			c.Header("Cache-Control", "no-store")
			c.Header("X-Content-Type-Options", "nosniff")
		}
		c.Next()
	}
}
func (s *Server) operatingWrap(fn handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		p, ok := domain.CurrentPrincipal(c.Request.Context())
		var e error
		if !ok || !p.Authenticated || p.AccountID == nil || p.Mechanism != "session" {
			e = domain.OperatingError(domain.Unauthorized, "personal_session_required")
		} else if !domain.RBACEnforced(c.Request.Context()) {
			e = domain.OperatingError(domain.Forbidden, "operating_require_enforce")
		} else if s.OperatingReports == nil {
			e = domain.OperatingError(domain.Unavailable, "operating_unavailable")
		}
		if e == nil {
			_, cleanup := operatingRequestContext(c)
			defer cleanup()
			if token, _ := c.Cookie(sessionCookie); token != "" {
				sum := sha256.Sum256([]byte(token))
				ctx := domain.WithOperatingSessionHash(c.Request.Context(), hex.EncodeToString(sum[:]))
				c.Request = c.Request.WithContext(ctx)
			}
			e = fn(c)
		}
		if e != nil {
			writeOperatingError(c, e)
			c.Abort()
		}
	}
}
func writeOperatingError(c *gin.Context, e error) {
	status := 500
	code := "internal_error"
	var de *domain.Error
	var pe *domain.PassportError
	if errors.As(e, &de) {
		switch de.Kind {
		case domain.Invalid:
			status = 422
			code = "validation_error"
		case domain.Unauthorized:
			status = 401
			code = "personal_session_required"
		case domain.Forbidden:
			status = 403
			code = "permission_required"
		case domain.Missing:
			status = 404
			code = "not_found"
		case domain.Duplicate:
			status = 409
			code = "revision_conflict"
		case domain.Unavailable:
			status = 503
			code = "report_unavailable"
		}
		if errors.As(e, &pe) {
			code = pe.Code
		} else if de.Kind == domain.Unavailable && de.Message == "operating_unavailable" {
			code = de.Message
		}
	}
	if status == 404 {
		code = "not_found"
	}
	if code == "invalid_json" {
		status = 400
	}
	if code == "request_too_large" {
		status = 413
	}
	_ = writeJSON(c, status, operatingProblemDTO{Code: code, Message: code})
}
func (s *Server) registerOperatingRoutes(api *gin.RouterGroup) {
	api.GET("/operating-reports/source-fields/catalog", s.operatingWrap(s.operatingSourceFieldCatalog))
	api.POST("/operating-reports/deviations/export", s.operatingWrap(s.deviationExport))
	api.PUT("/operating-reports/deviations/pairs/:pair_id", s.operatingWrap(s.deviationSavePair))
	api.GET("/operating-reports/deviations/catalog", s.operatingWrap(s.deviationCatalog))
	api.POST("/operating-reports/deviations/query", s.operatingWrap(s.deviationReport))
	api.GET("/operating-reports/capabilities", s.operatingWrap(s.operatingCapabilities))
	api.POST("/operating-reports/query", s.operatingWrap(s.operatingReport))
	api.POST("/operating-reports/export", s.operatingWrap(s.operatingExport))
	api.POST("/wells/:well_id/operating-states/query", s.operatingWrap(s.operatingTimeline))
	api.POST("/wells/:well_id/operating-states/commands", s.operatingWrap(s.operatingCommand))
	api.GET("/wells/:well_id/operating-states/:interval_id/history", s.operatingWrap(s.operatingHistory))
}

// operatingJSONValue отклоняет повторяющиеся ключи на любой глубине до типизированного декодирования.
func operatingJSONValue(d *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("depth")
	}
	token, e := d.Token()
	if e != nil {
		return e
	}
	if delimiter, ok := token.(json.Delim); ok {
		switch delimiter {
		case '{':
			keys := map[string]bool{}
			for d.More() {
				key, e := d.Token()
				if e != nil {
					return e
				}
				s, ok := key.(string)
				if !ok || keys[s] {
					return errors.New("duplicate key")
				}
				keys[s] = true
				if e = operatingJSONValue(d, depth+1); e != nil {
					return e
				}
			}
			end, e := d.Token()
			if e != nil || end != json.Delim('}') {
				return errors.New("object")
			}
		case '[':
			for d.More() {
				if e = operatingJSONValue(d, depth+1); e != nil {
					return e
				}
			}
			end, e := d.Token()
			if e != nil || end != json.Delim(']') {
				return errors.New("array")
			}
		default:
			return errors.New("delimiter")
		}
	}
	return nil
}
func decodeOperatingBody(c *gin.Context, v any, required []string) error {
	if media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type")); err != nil || media != "application/json" {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	raw, e := io.ReadAll(io.LimitReader(c.Request.Body, 65537))
	if c.Request.Context().Err() != nil {
		return domain.OperatingError(domain.Unavailable, "report_unavailable")
	}
	if e != nil {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	if len(raw) > 65536 {
		return domain.OperatingError(domain.Invalid, "request_too_large")
	}
	if !utf8.Valid(raw) {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || trim[0] != '{' {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	scanner := json.NewDecoder(bytes.NewReader(raw))
	scanner.UseNumber()
	if operatingJSONValue(scanner, 0) != nil {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	if _, e = scanner.Token(); e != io.EOF {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	if operatingExactJSONKeys(raw, reflect.TypeOf(v)) != nil {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	if value, ok := fields["page_number"]; ok {
		var page int
		if json.Unmarshal(value, &page) != nil || page < 1 || fields["cursor"] != nil {
			return domain.OperatingError(domain.Invalid, "validation_error")
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if e = decoder.Decode(v); e != nil {
		return domain.OperatingError(domain.Invalid, "invalid_json")
	}
	for _, key := range required {
		if fields[key] == nil || bytes.Equal(bytes.TrimSpace(fields[key]), []byte("null")) {
			return domain.OperatingError(domain.Invalid, "validation_error")
		}
	}
	if raw, ok := fields["mode"]; ok {
		var mode string
		_ = json.Unmarshal(raw, &mode)
		if mode == "current" && (fields["from"] != nil || fields["to"] != nil) || mode == "period" && fields["as_of"] != nil {
			return domain.OperatingError(domain.Invalid, "validation_error")
		}
		for _, key := range []string{"from", "to", "as_of"} {
			if value, ok := fields[key]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
				return domain.OperatingError(domain.Invalid, "validation_error")
			}
		}
	}
	if raw, ok := fields["page_size"]; ok {
		var size int
		if json.Unmarshal(raw, &size) != nil || size < 1 || size > 200 {
			return domain.OperatingError(domain.Invalid, "validation_error")
		}
	}
	if raw, ok := fields["query"]; ok {
		var query struct {
			Version int `json:"version"`
		}
		if json.Unmarshal(raw, &query) != nil || query.Version != 1 {
			return domain.OperatingError(domain.Invalid, "validation_error")
		}
	}
	c.Set("operating_body_keys", fields)
	return nil
}
func (s *Server) operatingCapabilities(c *gin.Context) error {
	v, e := s.OperatingReports.Capabilities(c.Request.Context())
	return respond(c, 200, v, e)
}
func (s *Server) operatingReport(c *gin.Context) error {
	var req domain.OperatingReportRequest
	if e := decodeOperatingBody(c, &req, []string{"mode"}); e != nil {
		return e
	}
	v, e := s.OperatingReports.Report(c.Request.Context(), req)
	return respond(c, 200, v, e)
}
func (s *Server) operatingExport(c *gin.Context) error {
	var req domain.OperatingExportRequest
	if e := decodeOperatingBody(c, &req, []string{"mode", "expected_view_id"}); e != nil {
		return e
	}
	fields, _ := c.Get("operating_body_keys")
	keys := fields.(map[string]json.RawMessage)
	if keys["page_size"] != nil || keys["cursor"] != nil || keys["page_number"] != nil {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	var b bytes.Buffer
	if e := s.OperatingReports.Export(c.Request.Context(), req, &b); e != nil {
		return e
	}
	c.Header("Content-Disposition", `attachment; filename="operating-report.xlsx"`)
	c.Data(200, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", b.Bytes())
	return nil
}
func (s *Server) operatingTimeline(c *gin.Context) error {
	id, e := passportPathID(c, "well_id")
	if e != nil {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	var req domain.OperatingTimelineRequest
	if e = decodeOperatingBody(c, &req, []string{"from", "to"}); e != nil {
		return e
	}
	v, e := s.OperatingReports.Timeline(c.Request.Context(), id, req)
	return respond(c, 200, v, e)
}
func (s *Server) operatingCommand(c *gin.Context) error {
	id, e := passportPathID(c, "well_id")
	if e != nil {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	var req domain.OperatingCommand
	if e = decodeOperatingBody(c, &req, []string{"action", "request_id", "expected_timeline_revision", "reason", "data"}); e != nil {
		return e
	}
	keys, _ := c.Get("operating_body_keys")
	fields := keys.(map[string]json.RawMessage)
	if (req.Action == "create" || req.Action == "transition") && (fields["interval_id"] != nil || fields["expected_interval_revision"] != nil) {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	v, e := s.OperatingReports.Command(c.Request.Context(), id, req)
	return respond(c, 200, v, e)
}
func (s *Server) operatingHistory(c *gin.Context) error {
	well, e := passportPathID(c, "well_id")
	if e != nil {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	id, e := passportPathID(c, "interval_id")
	if e != nil {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	query, e := url.ParseQuery(c.Request.URL.RawQuery)
	if e != nil {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	for key, values := range query {
		if len(values) != 1 || key != "page_size" && key != "cursor" {
			return domain.OperatingError(domain.Invalid, "validation_error")
		}
	}
	req := domain.OperatingHistoryRequest{PageSize: 50, Cursor: query.Get("cursor")}
	if query.Has("page_size") {
		req.PageSize, e = strconv.Atoi(query.Get("page_size"))
		if e != nil {
			return domain.OperatingError(domain.Invalid, "validation_error")
		}
	}
	if len(req.Cursor) > 4096 {
		return domain.OperatingError(domain.Invalid, "cursor_restart_required")
	}
	v, e := s.OperatingReports.History(c.Request.Context(), well, id, req)
	return respond(c, 200, v, e)
}

func operatingRequestContext(c *gin.Context) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	controller := http.NewResponseController(c.Writer)
	deadline, _ := ctx.Deadline()
	_ = controller.SetReadDeadline(deadline)
	stopped := make(chan struct{})
	body := c.Request.Body
	stop := context.AfterFunc(ctx, func() {
		_ = controller.SetReadDeadline(time.Now())
		if body != nil {
			_ = body.Close()
		}
		close(stopped)
	})
	cleanup := func() {
		if !stop() {
			<-stopped
		}
		cancel()
		_ = controller.SetReadDeadline(time.Time{})
	}
	c.Request = c.Request.WithContext(ctx)
	return ctx, cleanup
}

// encoding/json matches struct keys case-insensitively; the wire contract requires exact names.
func operatingExactJSONKeys(raw json.RawMessage, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("empty value")
	}
	if t.Kind() == reflect.Slice && trimmed[0] == '[' && t.Elem().Kind() != reflect.Uint8 {
		var values []json.RawMessage
		if e := json.Unmarshal(raw, &values); e != nil {
			return e
		}
		for _, v := range values {
			if e := operatingExactJSONKeys(v, t.Elem()); e != nil {
				return e
			}
		}
		return nil
	}
	if t.Kind() != reflect.Struct || trimmed[0] != '{' {
		return nil
	}
	fields := map[string]reflect.Type{}
	var collect func(reflect.Type)
	collect = func(t reflect.Type) {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			if f.Anonymous {
				collect(f.Type)
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name != "" && name != "-" {
				fields[name] = f.Type
			}
		}
	}
	collect(t)
	var values map[string]json.RawMessage
	if e := json.Unmarshal(raw, &values); e != nil {
		return e
	}
	for key, value := range values {
		field, ok := fields[key]
		if !ok {
			return errors.New("unknown key")
		}
		if e := operatingExactJSONKeys(value, field); e != nil {
			return e
		}
	}
	return nil
}
