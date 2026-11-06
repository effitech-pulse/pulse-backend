package httpapi

import (
	"io"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaFeedbackDTO struct {
	RequestID    *string           `json:"request_id"`
	Category     *string           `json:"category"`
	Feature      *domain.UAFeature `json:"feature"`
	Description  *string           `json:"description"`
	AllowContact *bool             `json:"allow_contact"`
	ContactText  *string           `json:"contact_text"`
}

func (*uaFeedbackDTO) uaFields() []string {
	return []string{"request_id", "category", "feature", "description", "allow_contact", "contact_text"}
}
func (v *uaFeedbackDTO) validateUA() error {
	if v.RequestID == nil || v.Category == nil || v.Feature == nil || v.Description == nil || v.AllowContact == nil {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}

// Query readers reject request bodies as well as fields outside their closed family.
func uaProductReadBody(c *gin.Context) error {
	b, e := io.ReadAll(io.LimitReader(c.Request.Body, 1))
	if e != nil || len(b) != 0 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}
func uaProductWindow(c *gin.Context) (int, error) {
	q, e := uaTaskQuery(c, "window_days")
	if e != nil {
		return 0, e
	}
	if e = uaProductReadBody(c); e != nil {
		return 0, e
	}
	switch q.Get("window_days") {
	case "":
		return 28, nil
	case "7":
		return 7, nil
	case "28":
		return 28, nil
	case "90":
		return 90, nil
	}
	return 0, domain.UAErrorf(domain.Invalid, "invalid_request")
}
func (s *Server) uaUsageReady(c *gin.Context) error {
	if e := s.uaService(c); e != nil {
		return e
	}
	if s.UAUsage == nil {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return nil
}
func (s *Server) uaProduct(c *gin.Context) error {
	if e := s.uaUsageReady(c); e != nil {
		return e
	}
	days, e := uaProductWindow(c)
	if e != nil {
		return e
	}
	out, e := s.UAUsage.Product(c.Request.Context(), days)
	return respond(c, 200, out, e)
}
func (s *Server) uaFeedbackSubmit(c *gin.Context) error {
	if e := s.uaUsageReady(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	var v uaFeedbackDTO
	if e := decodeUAJSON(c, &v, 16384); e != nil {
		return e
	}
	out, e := s.UAUsage.SubmitFeedback(c.Request.Context(), domain.UAFeedbackInput{RequestID: *v.RequestID, Category: *v.Category, Feature: *v.Feature, Description: *v.Description, AllowContact: *v.AllowContact, ContactText: v.ContactText})
	status := 201
	if out.Replay {
		status = 200
	}
	return respond(c, status, out, e)
}
func (s *Server) uaFeedbackList(c *gin.Context) error {
	if e := s.uaUsageReady(c); e != nil {
		return e
	}
	q, e := uaTaskQuery(c, "limit", "cursor")
	if e != nil {
		return e
	}
	if e = uaProductReadBody(c); e != nil {
		return e
	}
	limit, e := uaPageLimit(q)
	if e != nil {
		return e
	}
	out, e := s.UAUsage.ListFeedback(c.Request.Context(), domain.UAFeedbackQuery{Limit: limit, Cursor: q.Get("cursor")})
	return respond(c, 200, out, e)
}

type uaFeedbackCloseDTO struct {
	RequestID *string `json:"request_id"`
}

func (*uaFeedbackCloseDTO) uaFields() []string { return []string{"request_id"} }
func (v *uaFeedbackCloseDTO) validateUA() error {
	if v.RequestID == nil {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}
func (s *Server) uaFeedbackClose(c *gin.Context) error {
	if e := s.uaUsageReady(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	raw := c.Param("feedback_id")
	id, e := strconv.ParseInt(raw, 10, 64)
	if e != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	var v uaFeedbackCloseDTO
	if e = decodeUAJSON(c, &v, 16384); e != nil {
		return e
	}
	out, e := s.UAUsage.CloseFeedback(c.Request.Context(), id, domain.UAFeedbackCloseInput{RequestID: *v.RequestID})
	return respond(c, 200, out, e)
}
