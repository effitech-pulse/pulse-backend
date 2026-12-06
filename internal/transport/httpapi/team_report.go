package httpapi

import (
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/gin-gonic/gin"
	"strconv"
)

func teamReportQuery(c *gin.Context, details bool) (domain.TeamReportQuery, error) {
	var out domain.TeamReportQuery
	allowed := []string{"from", "to", "employee_id"}
	if details {
		allowed = append(allowed, "metric", "expected_view_id", "limit", "cursor")
	}
	values, e := uaTaskQuery(c, allowed...)
	if e != nil {
		return out, e
	}
	out.From = values.Get("from")
	out.To = values.Get("to")
	if raw := values.Get("employee_id"); raw != "" {
		id, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
			return out, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		out.EmployeeID = &id
	}
	out.Metric = values.Get("metric")
	out.ExpectedViewID = values.Get("expected_view_id")
	out.Cursor = values.Get("cursor")
	if raw := values.Get("limit"); raw != "" {
		out.Limit, e = strconv.Atoi(raw)
		if e != nil || out.Limit < 1 {
			return out, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	return out, nil
}
func (s *Server) uaTeamReport(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, e := teamReportQuery(c, false)
	if e != nil {
		return e
	}
	out, e := s.UATasks.TeamReport(c.Request.Context(), q)
	return respond(c, 200, out, e)
}
func (s *Server) uaTeamReportDetails(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, e := teamReportQuery(c, true)
	if e != nil {
		return e
	}
	out, e := s.UATasks.TeamReportDetails(c.Request.Context(), q)
	return respond(c, 200, out, e)
}
