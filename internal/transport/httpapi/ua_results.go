package httpapi

import (
	"encoding/json"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/gin-gonic/gin"
	"strconv"
)

func (s *Server) uaResultsReady(c *gin.Context) error {
	if e := s.uaService(c); e != nil {
		return e
	}
	if s.UAResults == nil {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return nil
}
func (s *Server) uaResultList(c *gin.Context) error {
	if e := s.uaResultsReady(c); e != nil {
		return e
	}
	q, e := uaTaskQuery(c, "view", "employee_id", "window_days", "task_id", "limit", "cursor")
	if e != nil {
		return e
	}
	limit, e := uaPageLimit(q)
	if e != nil {
		return e
	}
	in := domain.UAResultQuery{View: q.Get("view"), Limit: limit, Cursor: q.Get("cursor")}
	for _, field := range []string{"employee_id", "task_id"} {
		if q.Has(field) {
			var v uaID
			raw, _ := json.Marshal(q.Get(field))
			e := v.UnmarshalJSON(raw)
			id := int64(v)
			if e != nil {
				return e
			}
			if field == "employee_id" {
				in.EmployeeID = &id
			} else {
				in.TaskID = &id
			}
		}
	}
	if q.Has("window_days") {
		in.WindowDays, e = strconv.Atoi(q.Get("window_days"))
		if e != nil {
			return domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	out, e := s.UAResults.List(c.Request.Context(), in)
	return respond(c, 200, out, e)
}
func (s *Server) uaResultOpen(c *gin.Context) error {
	if e := s.uaResultsReady(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	var in uaResultOpenDTO
	if e := decodeUAJSON(c, &in, 16384); e != nil {
		return e
	}
	if in.OpenToken == nil {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	v, e := s.UAResults.Open(c.Request.Context(), domain.UAOpenInput{OpenToken: *in.OpenToken})
	return respond(c, 200, domain.UAOpenResponse{Target: v}, e)
}

type uaResultOpenDTO struct {
	OpenToken *string `json:"open_token"`
}

func (*uaResultOpenDTO) uaFields() []string { return []string{"open_token"} }
func (v *uaResultOpenDTO) validateUA() error {
	if v.OpenToken == nil || len(*v.OpenToken) == 0 || len(*v.OpenToken) > 2048 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}
