package httpapi

import (
	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *Server) deviationCatalog(c *gin.Context) error {
	v, e := s.OperatingReports.DeviationCatalog(c.Request.Context())
	return respond(c, 200, struct {
		Items []domain.DeviationPair `json:"items"`
	}{v}, e)
}
func (s *Server) deviationReport(c *gin.Context) error {
	var req domain.DeviationReportRequest
	if e := decodeOperatingBody(c, &req, []string{"as_of", "pair_id", "direction", "mode", "threshold", "view"}); e != nil {
		return e
	}
	v, e := s.OperatingReports.Deviations(c.Request.Context(), req)
	return respond(c, 200, v, e)
}
func (s *Server) deviationSavePair(c *gin.Context) error {
	var p domain.DeviationPair
	if e := decodeOperatingBody(c, &p, []string{"pair_id", "source_id", "measurement_field_id", "setpoint_field_id", "mapping_version"}); e != nil {
		return e
	}
	if p.PairID != c.Param("pair_id") {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	v, e := s.OperatingReports.SaveDeviationPair(c.Request.Context(), p)
	return respond(c, 200, v, e)
}

func (s *Server) deviationExport(c *gin.Context) error {
	var req domain.DeviationReportRequest
	if e := decodeOperatingBody(c, &req, []string{"as_of", "pair_id", "direction", "mode", "threshold", "view", "expected_view_id"}); e != nil {
		return e
	}
	v, e := s.OperatingReports.ExportDeviations(c.Request.Context(), req)
	if e != nil {
		return e
	}
	c.Header("Content-Disposition", `attachment; filename="deviations.json"`)
	return writeJSON(c, 200, v)
}
