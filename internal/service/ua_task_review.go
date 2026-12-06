package service

import (
	"context"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type taskReviewWriter interface {
	ReviewTask(context.Context, domain.UAScope, int64, domain.UATaskReviewCommand) (domain.UATaskReviewResult, error)
}

func (s *UATasks) Review(ctx context.Context, taskID int64, cmd domain.UATaskReviewCommand) (domain.UATaskReviewResult, error) {
	var result domain.UATaskReviewResult
	if taskID <= 0 || cmd.SubmissionID <= 0 || cmd.ExpectedRevision <= 0 || !uaUUID(cmd.RequestID) {
		return result, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	switch cmd.Verdict {
	case "accepted":
		if cmd.Reason != nil {
			return result, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	case "returned":
		if cmd.Reason == nil {
			return result, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		trimmed := strings.TrimSpace(*cmd.Reason)
		if !domain.UATaskText(trimmed, 1, 1000) {
			return result, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		cmd.Reason = &trimmed
	default:
		return result, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	scope, err := s.scope(ctx)
	if err != nil {
		return result, err
	}
	writer, ok := s.store.(taskReviewWriter)
	if !ok {
		return result, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return writer.ReviewTask(ctx, scope, taskID, cmd)
}

type taskReviewReader interface {
	ReadTaskReviewQueue(context.Context, domain.UAScope, domain.UATaskReviewQuery) (domain.UATaskReviewQueue, error)
	ReadTaskSubmissions(context.Context, domain.UAScope, domain.UATaskReviewQuery) (domain.UATaskSubmissionPage, error)
}

func (s *UATasks) reviewPage(ctx context.Context, purpose string, q *domain.UATaskReviewQuery) (domain.UAScope, uaTaskCursor, error) {
	var err error
	q.Limit, err = uaLimit(q.Limit)
	if err != nil {
		return domain.UAScope{}, uaTaskCursor{}, err
	}
	raw := q.Cursor
	q.Cursor = ""
	q.AfterDate = ""
	q.AfterID = 0
	scope, cur, err := s.pageScope(ctx, purpose, *q, raw)
	if err == nil {
		q.AfterDate = cur.Date
		q.AfterID = cur.ID
	}
	return scope, cur, err
}

func (s *UATasks) ReviewQueue(ctx context.Context, q domain.UATaskReviewQuery) (domain.UATaskReviewQueue, error) {
	var page domain.UATaskReviewQueue
	if q.TaskID != 0 || q.EmployeeID != nil && *q.EmployeeID <= 0 {
		return page, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	scope, cur, err := s.reviewPage(ctx, "task-review-queue", &q)
	if err != nil {
		return page, err
	}
	reader, ok := s.store.(taskReviewReader)
	if !ok {
		return page, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	page, err = reader.ReadTaskReviewQueue(ctx, scope, q)
	if err == nil {
		page.NextCursor, err = s.seal(cur, page.AfterID, page.AfterDate)
	}
	return page, err
}

func (s *UATasks) Submissions(ctx context.Context, q domain.UATaskReviewQuery) (domain.UATaskSubmissionPage, error) {
	var page domain.UATaskSubmissionPage
	if q.TaskID <= 0 || q.EmployeeID != nil {
		return page, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	scope, cur, err := s.reviewPage(ctx, "task-submissions", &q)
	if err != nil {
		return page, err
	}
	reader, ok := s.store.(taskReviewReader)
	if !ok {
		return page, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	page, err = reader.ReadTaskSubmissions(ctx, scope, q)
	if err == nil {
		page.NextCursor, err = s.seal(cur, page.AfterID, page.AfterDate)
	}
	return page, err
}
