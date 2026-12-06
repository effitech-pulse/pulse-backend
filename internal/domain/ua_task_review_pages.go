package domain

type UATaskReviewQuery struct {
	EmployeeID *int64
	TaskID     int64
	Limit      int
	Cursor     string
	AfterID    int64
	AfterDate  string
}

type UATaskReviewQueueItem struct {
	TaskID       int64            `json:"task_id,string"`
	TaskRevision int64            `json:"task_revision,string"`
	Title        string           `json:"title"`
	DueDate      string           `json:"due_date"`
	Submission   UATaskSubmission `json:"submission"`
}
type UATaskReviewQueue struct {
	AsOf       string                  `json:"as_of"`
	Items      []UATaskReviewQueueItem `json:"items"`
	NextCursor *string                 `json:"next_cursor"`
	AfterID    int64                   `json:"-"`
	AfterDate  string                  `json:"-"`
}

type UATaskSubmissionPage struct {
	Items      []UATaskSubmission `json:"items"`
	NextCursor *string            `json:"next_cursor"`
	AfterID    int64              `json:"-"`
	AfterDate  string             `json:"-"`
}
