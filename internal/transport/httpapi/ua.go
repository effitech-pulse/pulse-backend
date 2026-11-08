package httpapi

import (
	"errors"
	"io"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaHTTPStatus(err error) int {
	var bad *uaBadRequestError
	if errors.As(err, &bad) {
		return 400
	}
	var e *domain.UAError
	if !errors.As(err, &e) {
		return 503
	}
	if e.Detail == "body_too_large" {
		return 413
	}
	switch e.Kind {
	case domain.Unauthorized:
		return 401
	case domain.Forbidden:
		return 403
	case domain.Missing:
		return 404
	case domain.Duplicate:
		return 409
	case domain.Invalid:
		return 422
	case domain.Limited:
		return 429
	default:
		return 503
	}
}
func uaWriteError(c *gin.Context, err error) {
	var e *domain.UAError
	if !errors.As(err, &e) {
		var de *domain.Error
		if errors.As(err, &de) {
			switch de.Kind {
			case domain.Unauthorized:
				e = &domain.UAError{Kind: domain.Unauthorized, Detail: "session_expired"}
			case domain.Forbidden:
				e = &domain.UAError{Kind: domain.Forbidden, Detail: "permission_required"}
			}
		}
		if e == nil {
			e = &domain.UAError{Kind: domain.Unavailable, Detail: "ua_unavailable"}
		}
	}
	status := uaHTTPStatus(e)
	var bad *uaBadRequestError
	if errors.As(err, &bad) {
		status = 400
	}
	_ = writeJSON(c, status, struct {
		Code    domain.Kind `json:"code"`
		Message string      `json:"message"`
		Detail  string      `json:"detail"`
	}{e.Kind, string(e.Kind), e.Detail})
}
func (s *Server) uaHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, s.Config.Prefix+"/ua/") {
			c.Set("ua_private", true)
			c.Header("Cache-Control", "no-store")
		}
		c.Next()
	}
}
func (s *Server) uaService(c *gin.Context) error {
	p, ok := domain.CurrentPrincipal(c.Request.Context())
	if s.Config.AuthMode != "local" || !domain.RBACEnforced(c.Request.Context()) || !ok || !p.Authenticated || p.AccountID == nil || p.Mechanism != "session" {
		return domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if s.UAAccess == nil {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return nil
}
func uaNoQuery(c *gin.Context) error {
	if c.Request.URL.RawQuery != "" || len(c.Request.URL.EscapedPath()) > 4096 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}
func uaReadRequest(c *gin.Context) error {
	if e := uaNoQuery(c); e != nil {
		return e
	}
	b, e := io.ReadAll(io.LimitReader(c.Request.Body, 1))
	if e != nil || len(b) > 0 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}
func (s *Server) uaCapabilities(c *gin.Context) error {
	if e := s.uaService(c); e != nil {
		return e
	}
	if e := uaReadRequest(c); e != nil {
		return e
	}
	v, e := s.UAAccess.Capabilities(c.Request.Context())
	return respond(c, 200, v, e)
}
func (s *Server) uaPolicy(c *gin.Context) error {
	if e := s.uaService(c); e != nil {
		return e
	}
	if e := uaReadRequest(c); e != nil {
		return e
	}
	v, e := s.UAAccess.Policy(c.Request.Context())
	return respond(c, 200, v, e)
}
func (s *Server) uaNotice(c *gin.Context) error {
	if e := s.uaService(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	var v uaNoticeDTO
	if e := decodeUAJSON(c, &v, 16*1024); e != nil {
		return e
	}
	out, e := s.UAAccess.AcknowledgeNotice(c.Request.Context(), domain.UANoticeInput{RequestID: *v.RequestID, PolicyVersion: *v.PolicyVersion})
	return respond(c, 200, out, e)
}
