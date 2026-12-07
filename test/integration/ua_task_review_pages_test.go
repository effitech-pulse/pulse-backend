package integration

import (
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestTaskSubmissionsPersonalEmptyAndNoReviewQueue(t *testing.T) {
	_, svc, ctx, _ := uaTasksFixture(t)
	task, err := svc.Create(ctx, domain.UATaskCreate{RequestID: uaReq(9401), Visibility: "personal", Title: "Личное поручение", DueDate: "2026-12-10"})
	if err != nil {
		t.Fatal(err)
	}
	page, err := svc.Submissions(ctx, domain.UATaskReviewQuery{TaskID: task.Task.ID})
	if err != nil || page.Items == nil || len(page.Items) != 0 || page.NextCursor != nil {
		t.Fatalf("personal submissions: %+v %v", page, err)
	}
	if _, err = svc.ReviewQueue(ctx, domain.UATaskReviewQuery{}); err == nil {
		t.Fatal("employee without team permissions read queue")
	}
}
