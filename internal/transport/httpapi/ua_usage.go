package httpapi

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaIntentEventDTO struct {
	EventID  *string            `json:"event_id"`
	IntentID *string            `json:"intent_id"`
	ActionID *domain.UAActionID `json:"action_id"`
	Stage    *domain.UAStage    `json:"stage"`
}
type uaIntentDTO struct {
	CatalogVersion  *string            `json:"catalog_version"`
	CollectionToken *string            `json:"collection_token"`
	Events          []uaIntentEventDTO `json:"events"`
}

func (*uaIntentDTO) uaFields() []string {
	return []string{"catalog_version", "collection_token", "events"}
}
func (v *uaIntentDTO) validateUA() error {
	if v.CatalogVersion == nil || v.CollectionToken == nil || len(*v.CollectionToken) == 0 || len(*v.CollectionToken) > 2048 || len(v.Events) < 1 || len(v.Events) > 20 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	for _, e := range v.Events {
		if e.EventID == nil || e.IntentID == nil || e.ActionID == nil || e.Stage == nil {
			return domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	return nil
}
func (s *Server) uaIntentIngest(c *gin.Context) error {
	if e := s.uaService(c); e != nil {
		return e
	}
	if s.UAUsage == nil {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	var v uaIntentDTO
	if e := decodeUAJSON(c, &v, 16384); e != nil {
		return e
	}
	in := domain.UAIntentBatch{CatalogVersion: *v.CatalogVersion, CollectionToken: *v.CollectionToken}
	for _, item := range v.Events {
		in.Events = append(in.Events, domain.UAIntentEvent{EventID: *item.EventID, IntentID: *item.IntentID, ActionID: *item.ActionID, Stage: *item.Stage})
	}
	out, e := s.UAUsage.Ingest(c.Request.Context(), in)
	var limited *domain.UARateLimitError
	if errors.As(e, &limited) {
		c.Header("Retry-After", strconv.Itoa(limited.RetryAfterSeconds))
	}
	return respond(c, 200, out, e)
}

// uaRequestOrigin is an explicit allowlisted route seam, never a generic HTTP audit recorder.
func (s *Server) uaRequestOrigin(c *gin.Context, actions ...domain.UAActionID) {
	if s.UAUsage == nil {
		return
	}
	intent := c.Request.Header.Values("X-Pulse-UA-Intent")
	token := c.Request.Header.Values("X-Pulse-UA-Token")
	selector := c.Request.Header.Values("X-Pulse-UA-Action")
	if len(intent) == 0 && len(token) == 0 && len(selector) == 0 {
		return
	}
	drop := func() { s.UAUsage.NoteHeaderDrop() }
	if len(intent) != 1 || len(token) != 1 || len(selector) > 1 || len(intent[0]) != 36 || len(token[0]) > 2048 || len(selector) == 1 && len(selector[0]) > 100 || len(actions) == 0 {
		drop()
		return
	}
	action := actions[0]
	if len(actions) > 1 {
		if len(selector) != 1 {
			drop()
			return
		}
		action = domain.UAActionID(selector[0])
	}
	if len(selector) == 1 && domain.UAActionID(selector[0]) != action || !slices.Contains(actions, action) {
		drop()
		return
	}
	headerCtx, cancel := context.WithTimeout(c.Request.Context(), 100*time.Millisecond)
	origin, e := s.UAUsage.ValidateRequestOrigin(headerCtx, token[0], intent[0], action)
	cancel()
	if e != nil {
		drop()
		return
	}
	c.Request = c.Request.WithContext(domain.WithUARequestOrigin(c.Request.Context(), origin))
}
func (s *Server) uaOrigin(fn handler, actions ...domain.UAActionID) handler {
	return func(c *gin.Context) error { s.uaRequestOrigin(c, actions...); return fn(c) }
}
