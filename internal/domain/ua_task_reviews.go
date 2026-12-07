package domain

type UATaskSubmissionActions struct {
	Accept bool `json:"accept"`
	Return bool `json:"return"`
}
type UATaskSubmissionResolution struct {
	Kind       string      `json:"kind"`
	RecordedAt string      `json:"recorded_at"`
	Actor      *UAEmployee `json:"actor"`
	Reason     *string     `json:"reason"`
}
type UATaskSubmission struct {
	SubmissionID       int64                       `json:"submission_id,string"`
	TaskID             int64                       `json:"task_id,string"`
	CompletionRevision int64                       `json:"completion_revision,string"`
	AttemptNumber      *int64                      `json:"attempt_number,string"`
	SubmittedAt        string                      `json:"submitted_at"`
	SubmittedBy        *UAEmployee                 `json:"submitted_by"`
	Assignee           *UAEmployee                 `json:"assignee"`
	Completion         *UATaskCompletion           `json:"completion"`
	Links              []UAResultLink              `json:"links"`
	State              string                      `json:"state"`
	Resolution         *UATaskSubmissionResolution `json:"resolution"`
	Actions            UATaskSubmissionActions     `json:"actions"`
}
type UATaskResultReview struct {
	LatestSubmissionID  *int64 `json:"latest_submission_id,string"`
	PendingSubmissionID *int64 `json:"pending_submission_id,string"`
	CanReview           bool   `json:"can_review"`
}
type UATaskReviewCommand struct {
	RequestID        string
	ExpectedRevision int64
	SubmissionID     int64
	Verdict          string
	Reason           *string
}
type UATaskReviewResult struct {
	Receipt    UATaskReceipt    `json:"receipt"`
	Task       UATask           `json:"task"`
	Submission UATaskSubmission `json:"submission"`
	Replay     bool             `json:"-"`
}

type UATaskReviewActions = UATaskSubmissionActions
type UATaskReviewCommandResult = UATaskReviewResult
