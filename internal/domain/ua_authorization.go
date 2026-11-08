package domain

import (
	"context"
	"time"
)

const (
	UATasksSelf           Permission = "ua.tasks.self"
	UAResultsSelfRead     Permission = "ua.results.self.read"
	UAUsageSelfRead       Permission = "ua.usage.self.read"
	UAFeedbackSubmit      Permission = "ua.feedback.submit"
	UAWorkEmployeeRead    Permission = "ua.work.employee.read"
	UATasksEmployeeManage Permission = "ua.tasks.employee.manage"
	UAUsageEmployeeRead   Permission = "ua.usage.employee.read"
	UAProductRead         Permission = "ua.product.read"
)

// UAScope выводится из проверенного персонального сеанса, никогда из JSON.
type UAScope struct {
	TokenKey            []byte
	CollectionToken     UACollectionToken
	IngestLimits        UAIngestLimits
	SessionDigest       string
	Now                 time.Time
	Generation          int64
	WellIDs             []int64
	Principal           Principal
	AppScope            string
	ActiveCohortVersion string
	CohortVersion       string
	PolicyVersion       string
}
type UAEmployeeAccess struct {
	SubjectID     int64
	Permission    Permission
	AllowInactive bool
}
type UAEmployeeAuthority struct {
	SubjectID    int64
	Active       bool
	Organization OrganizationScope
}
type UAGrantChange struct {
	RequestID        string
	ViewerID         int64
	SubjectID        int64
	Permission       Permission
	AppScope         string
	CohortVersion    string
	Organization     OrganizationScope
	ExpectedRevision int64
	Revoke           bool
}

func UAManagerPermission(p Permission) bool {
	return p == UAWorkEmployeeRead || p == UATasksEmployeeManage || p == UAUsageEmployeeRead
}

// UAOrganizationContains использует auth scope, а не сведения профиля/должность.
func UAOrganizationContains(viewer, subject OrganizationScope) bool { return viewer.contains(subject) }

// WithUAOperator задаётся только trusted maintenance entrypoint после проверки DB-профиля.
// HTTP и app admin не получают этот context marker.
type uaOperatorKey struct{}

func WithUAOperator(ctx context.Context, accountID int64) context.Context {
	return context.WithValue(ctx, uaOperatorKey{}, accountID)
}
func UAOperator(ctx context.Context) (int64, bool) {
	id, ok := ctx.Value(uaOperatorKey{}).(int64)
	return id, ok && id > 0
}

type UAGrantPreview struct {
	Digest   string
	Revision int64
}
type UAGrantReceipt struct {
	RequestID  string
	Revision   int64
	RecordedAt string
}
