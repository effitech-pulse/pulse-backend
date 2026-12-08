package httpapi

import (
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// Exact field lists also reject unexpected fields in additive endpoints.
type deviationCreateDTO domain.DeviationTaskCreate

func (*deviationCreateDTO) uaFields() []string {
	return []string{"request_id", "context_token", "assignee_id", "due_date", "title", "description"}
}
func (*deviationCreateDTO) validateUA() error { return nil }

type observationCreateDTO domain.TelemetryObservationCreate

func (*observationCreateDTO) uaFields() []string {
	return []string{"request_id", "well_id", "source_id", "channels", "from", "to", "comment", "label", "confidence", "supersedes_id"}
}
func (*observationCreateDTO) validateUA() error { return nil }

type observationCommandDTO domain.DeviationObservationCommand

func (*observationCommandDTO) uaFields() []string {
	return []string{"request_id", "expected_revision", "action", "observation_id", "reason"}
}
func (*observationCommandDTO) validateUA() error { return nil }
func (s *Server) uaDeviationCreate(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	var in deviationCreateDTO
	if e := decodeUAJSON(c, &in, 16384); e != nil {
		return e
	}
	out, e := s.UATasks.CreateDeviation(c.Request.Context(), domain.DeviationTaskCreate(in))
	status := 201
	if out.Disposition == "existing" || out.Replay {
		status = 200
	}
	return respond(c, status, out, e)
}
func (s *Server) uaDeviationObservation(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	id, e := uaTaskID(c)
	if e != nil {
		return e
	}
	var in observationCommandDTO
	if e = decodeUAJSON(c, &in, 16384); e != nil {
		return e
	}
	out, e := s.UATasks.LinkObservation(c.Request.Context(), id, domain.DeviationObservationCommand(in))
	return respond(c, 200, out, e)
}
func queryUAID(raw string) (int64, error) {
	var id uaID
	b, _ := json.Marshal(raw)
	if e := id.UnmarshalJSON(b); e != nil {
		return 0, e
	}
	return int64(id), nil
}
func (s *Server) uaDeviationResults(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, e := uaTaskQuery(c, "well_id", "measurement_field_id", "setpoint_field_id")
	if e != nil {
		return e
	}
	well, e := queryUAID(q.Get("well_id"))
	if e != nil {
		return e
	}
	out, e := s.UATasks.DeviationResults(c.Request.Context(), well, q.Get("measurement_field_id"), q.Get("setpoint_field_id"))
	return respond(c, 200, out, e)
}
func (s *Server) telemetryObservationCreate(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	var in observationCreateDTO
	if e := decodeUAJSON(c, &in, 16384); e != nil {
		return e
	}
	out, e := s.UATasks.CreateObservation(c.Request.Context(), domain.TelemetryObservationCreate(in))
	return respond(c, 201, out, e)
}
func (s *Server) telemetryObservationList(c *gin.Context) error {
	return s.telemetryObservationRead(c, false)
}
func (s *Server) telemetryObservationExport(c *gin.Context) error {
	return s.telemetryObservationRead(c, true)
}
func (s *Server) telemetryObservationRead(c *gin.Context, export bool) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, e := uaTaskQuery(c, "well_id", "source_id", "from", "to")
	if e != nil {
		return e
	}
	well, e := queryUAID(q.Get("well_id"))
	if e != nil {
		return e
	}
	period := []domain.ObservationPeriod{}
	if q.Has("from") || q.Has("to") {
		from, fromErr := time.Parse(time.RFC3339Nano, q.Get("from"))
		to, toErr := time.Parse(time.RFC3339Nano, q.Get("to"))
		if fromErr != nil || toErr != nil {
			return domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		period = append(period, domain.ObservationPeriod{From: from, To: to})
	}
	out, e := s.UATasks.Observations(c.Request.Context(), well, 0, q.Get("source_id"), export, period...)
	if export {
		c.Header("Content-Disposition", `attachment; filename="telemetry-observations.json"`)
	}
	return respond(c, 200, out, e)
}
func (s *Server) telemetryObservationWithdraw(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	if e := uaReadRequest(c); e != nil {
		return e
	}
	id, e := queryUAID(c.Param("observation_id"))
	if e != nil {
		return e
	}
	out, e := s.UATasks.WithdrawObservation(c.Request.Context(), id)
	return respond(c, 200, out, e)
}
func (s *Server) telemetryObservationGet(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	if e := uaReadRequest(c); e != nil {
		return e
	}
	id, e := queryUAID(c.Param("observation_id"))
	if e != nil {
		return e
	}
	out, e := s.UATasks.Observations(c.Request.Context(), 0, id, "", false)
	if e != nil {
		return e
	}
	return respond(c, 200, out.Items[0], nil)
}
