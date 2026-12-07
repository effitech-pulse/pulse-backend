package httpapi

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaTaskReviewDTO struct {
	RequestID        string  `json:"request_id"`
	ExpectedRevision uaID    `json:"expected_revision"`
	SubmissionID     uaID    `json:"submission_id"`
	Verdict          string  `json:"verdict"`
	Reason           *string `json:"reason"`
}

func (uaTaskReviewDTO) uaFields() []string {
	return []string{"request_id", "expected_revision", "submission_id", "verdict", "reason"}
}

func (v uaTaskReviewDTO) validateUA() error {
	if v.RequestID == "" || v.ExpectedRevision <= 0 || v.SubmissionID <= 0 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	switch v.Verdict {
	case "accepted":
		if v.Reason == nil {
			return nil
		}
	case "returned":
		if v.Reason != nil && domain.UATaskText(strings.TrimSpace(*v.Reason), 1, 1000) {
			return nil
		}
	}
	return domain.UAErrorf(domain.Invalid, "invalid_request")
}

func (s *Server) uaTaskReview(c *gin.Context) error {
	if err := s.uaTasksReady(c); err != nil {
		return err
	}
	if err := uaNoQuery(c); err != nil {
		return err
	}
	id, err := uaTaskID(c)
	if err != nil {
		return err
	}
	var dto uaTaskReviewDTO
	if err = decodeUAJSON(c, &dto, 16384); err != nil {
		return err
	}
	result, err := s.UATasks.Review(c.Request.Context(), id, domain.UATaskReviewCommand{
		RequestID: dto.RequestID, ExpectedRevision: int64(dto.ExpectedRevision), SubmissionID: int64(dto.SubmissionID), Verdict: dto.Verdict, Reason: dto.Reason,
	})
	return respond(c, 200, result, err)
}

func taskReviewPageQuery(c *gin.Context, queue bool) (domain.UATaskReviewQuery, error) {
	var out domain.UATaskReviewQuery
	if err := uaProductReadBody(c); err != nil {
		return out, err
	}
	keys := []string{"limit", "cursor"}
	if queue {
		keys = append(keys, "employee_id")
	}
	query, err := uaTaskQuery(c, keys...)
	if err != nil {
		return out, err
	}
	out.Limit, err = uaPageLimit(query)
	if err != nil {
		return out, err
	}
	out.Cursor = query.Get("cursor")
	if query.Has("employee_id") {
		var id uaID
		raw, _ := json.Marshal(query.Get("employee_id"))
		if err := id.UnmarshalJSON(raw); err != nil {
			return out, err
		}
		out.EmployeeID = uaInt(&id)
	}
	if !queue {
		out.TaskID, err = uaTaskID(c)
	}
	return out, err
}
func (s *Server) uaTaskReviewQueue(c *gin.Context) error {
	if err := s.uaTasksReady(c); err != nil {
		return err
	}
	q, err := taskReviewPageQuery(c, true)
	if err != nil {
		return err
	}
	out, err := s.UATasks.ReviewQueue(c.Request.Context(), q)
	return respond(c, 200, out, err)
}
func (s *Server) uaTaskSubmissions(c *gin.Context) error {
	if err := s.uaTasksReady(c); err != nil {
		return err
	}
	q, err := taskReviewPageQuery(c, false)
	if err != nil {
		return err
	}
	out, err := s.UATasks.Submissions(c.Request.Context(), q)
	return respond(c, 200, out, err)
}
