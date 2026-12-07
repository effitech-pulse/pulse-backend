package domain

import "time"

type TaskSourceKind string
type TaskPriority string
type TaskConclusion string

const (
	TaskSourceManual           TaskSourceKind = "manual"
	TaskSourceModelAlert       TaskSourceKind = "model_alert"
	TaskPriorityNormal         TaskPriority   = "normal"
	TaskPriorityHigh           TaskPriority   = "high"
	TaskConclusionConfirmed    TaskConclusion = "confirmed"
	TaskConclusionNotConfirmed TaskConclusion = "not_confirmed"
	TaskConclusionInconclusive TaskConclusion = "inconclusive"
)

type ModelTaskSource struct {
	Kind                TaskSourceKind `json:"kind"`
	Availability        string         `json:"availability"`
	FirstAlertID        *int64         `json:"first_alert_id,string"`
	LatestAlertID       *int64         `json:"latest_alert_id,string"`
	FirstRunID          *int64         `json:"first_run_id,string"`
	LatestRunID         *int64         `json:"latest_run_id,string"`
	SourceCohortVersion *string        `json:"source_cohort_version"`
	Verdict             *string        `json:"verdict"`
	AlertCount          int            `json:"alert_count"`
}

func ValidTaskConclusion(s string) bool {
	return s == string(TaskConclusionConfirmed) || s == string(TaskConclusionNotConfirmed) || s == string(TaskConclusionInconclusive)
}

// ModelTaskEscalation сохраняет высокий приоритет и более ранний срок.
func ModelTaskEscalation(priority TaskPriority, due, verdict string, now time.Time) (TaskPriority, string) {
	days := 3
	if verdict == "alert" {
		priority = TaskPriorityHigh
		days = 1
	} else if priority == "" {
		priority = TaskPriorityNormal
	}
	candidate := now.In(time.FixedZone(UATimezone, 10800)).AddDate(0, 0, days).Format("2006-01-02")
	if due == "" || verdict == "alert" && candidate < due {
		due = candidate
	}
	return priority, due
}
