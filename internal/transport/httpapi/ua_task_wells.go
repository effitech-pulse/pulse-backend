package httpapi

import (
	"encoding/json"
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *Server) uaTaskWells(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, e := uaTaskQuery(c, "visibility", "assignee_id", "search", "limit", "cursor")
	if e != nil {
		return uaBadRequest(e)
	}
	limit, e := uaPageLimit(q)
	if e != nil {
		return uaBadRequest(e)
	}
	var assignee *int64
	if q.Has("assignee_id") {
		var id uaID
		b, _ := json.Marshal(q.Get("assignee_id"))
		if e = id.UnmarshalJSON(b); e != nil {
			return uaBadRequest(e)
		}
		assignee = uaInt(&id)
	}
	out, e := s.UATasks.Wells(c.Request.Context(), domain.UATaskWellQuery{Visibility: q.Get("visibility"), AssigneeID: assignee, Search: q.Get("search"), Limit: limit, Cursor: q.Get("cursor")})
	return respond(c, 200, out, uaBadRequest(e))
}

type uaBadRequestError struct{ error }

func uaBadRequest(err error) error {
	if err == nil {
		return nil
	}
	var e *domain.UAError
	if errors.As(err, &e) && e.Kind == domain.Invalid && e.Detail != "body_too_large" {
		return &uaBadRequestError{err}
	}
	return err
}
func (e *uaBadRequestError) Unwrap() error { return e.error }
