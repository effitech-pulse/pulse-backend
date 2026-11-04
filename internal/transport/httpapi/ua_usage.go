package httpapi

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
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
	if kind, ok := uaPreparedKind(action); ok {
		var once sync.Once
		c.Set("ua_prepared_recorder", func() { once.Do(func() { s.UAUsage.RecordReadOutcome(c.Request.Context(), kind) }) })
	}
}
func (s *Server) uaOrigin(fn handler, actions ...domain.UAActionID) handler {
	return func(c *gin.Context) error { s.uaRequestOrigin(c, actions...); return fn(c) }
}

func uaPreparedKind(action domain.UAActionID) (domain.UAOutcomeKind, bool) {
	switch action {
	case "wells.apply_query", "wells.open_card", "well_card.open_tab", "telemetry.apply", "telemetry.compare", "risks.select_run", "risks.apply_query", "risks.open_explanation", "checks.open_saved", "equipment_passport.open_history":
		return domain.UADisplaySuccess, true
	case "wells.export", "risks.export", "equipment_passport.export":
		return domain.UAExportGenerated, true
	case "equipment_passport.preview_manual", "equipment_passport.preview_xlsx":
		return domain.UAPreviewReady, true
	}
	return "", false
}
func uaRecordPrepared(c *gin.Context) {
	if callback, ok := c.Get("ua_prepared_recorder"); ok {
		callback.(func())()
	}
}
func (s *Server) uaUsageSummary(c *gin.Context) error {
	if e := s.uaService(c); e != nil {
		return e
	}
	if s.UAUsage == nil {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	values, e := uaTaskQuery(c, "window_days")
	if e != nil {
		return e
	}
	q := domain.UAUsageQuery{}
	if values.Has("window_days") {
		q.WindowDays, e = strconv.Atoi(values.Get("window_days"))
		if e != nil {
			return domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	if c.Param("employee_id") != "" {
		id, e := strconv.ParseInt(c.Param("employee_id"), 10, 64)
		if e != nil || id <= 0 || strconv.FormatInt(id, 10) != c.Param("employee_id") {
			return domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		q.EmployeeID = &id
	}
	out, e := s.UAUsage.Summary(c.Request.Context(), q)
	return respond(c, 200, out, e)
}
