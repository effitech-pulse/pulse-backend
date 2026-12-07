package domain

import (
	"context"
	"strings"
	"time"
)

type UAFeature string
type UAActionID string
type UAStage string

const (
	UAView UAStage = "view"
	UAUse  UAStage = "use"
)

var uaFeatures = [...]UAFeature{"wells", "well_card", "telemetry", "risks", "checks", "reviews", "equipment_passport", "ua_tasks"}
var uaUseActions = [...]UAActionID{"wells.apply_query", "wells.open_card", "wells.export", "well_card.open_tab", "well_card.save_metadata", "well_card.archive", "well_card.restore", "telemetry.apply", "telemetry.compare", "risks.select_run", "risks.apply_query", "risks.open_explanation", "risks.export", "checks.submit_period", "checks.submit_file", "checks.open_saved", "reviews.save_check", "reviews.save_alert", "reviews.save_file", "equipment_passport.open_history", "equipment_passport.preview_manual", "equipment_passport.preview_xlsx", "equipment_passport.commit", "equipment_passport.export", "ua_tasks.create", "ua_tasks.start", "ua_tasks.complete", "ua_tasks.cancel", "ua_tasks.reopen", "ua_tasks.reassign", "ua_tasks.edit", "ua_tasks.link", "ua_tasks.unlink"}

func UAFeatures() []UAFeature    { return append([]UAFeature(nil), uaFeatures[:]...) }
func UAUseActions() []UAActionID { return append([]UAActionID(nil), uaUseActions[:]...) }
func ValidateUAAction(action UAActionID, stage UAStage) error {
	if stage == UAView {
		for _, feature := range uaFeatures {
			if string(action) == string(feature)+".view" {
				return nil
			}
		}
	}
	if stage == UAUse {
		for _, known := range uaUseActions {
			if action == known {
				return nil
			}
		}
	}
	return UAErrorf(Invalid, "invalid_request")
}
func UAActionFeature(action UAActionID, stage UAStage) (UAFeature, error) {
	if e := ValidateUAAction(action, stage); e != nil {
		return "", e
	}
	return UAFeature(strings.SplitN(string(action), ".", 2)[0]), nil
}

type UAIntentEvent struct {
	EventID  string     `json:"event_id"`
	IntentID string     `json:"intent_id"`
	ActionID UAActionID `json:"action_id"`
	Stage    UAStage    `json:"stage"`
}
type UAIntentBatch struct {
	CatalogVersion  string          `json:"catalog_version"`
	CollectionToken string          `json:"collection_token"`
	Events          []UAIntentEvent `json:"events"`
}
type UAIntentAccepted struct {
	EventID string `json:"event_id"`
	Replay  bool   `json:"replay"`
}
type UAIntentRejected struct {
	EventID string `json:"event_id"`
	Code    string `json:"code"`
}
type UAIngestResult struct {
	Accepted []UAIntentAccepted `json:"accepted"`
	Rejected []UAIntentRejected `json:"rejected"`
	Origins  []UARequestOrigin  `json:"-"`
}
type UAIngestLimits struct {
	AccountEventsPerDay   int
	AppEventsPerDay       int
	AccountPostsPerMinute int
	AppPostsPerMinute     int
}

func (l UAIngestLimits) Bounded() (UAIngestLimits, error) {
	values := []*int{&l.AccountEventsPerDay, &l.AppEventsPerDay, &l.AccountPostsPerMinute, &l.AppPostsPerMinute}
	for i, max := range []int{2000, 100000, 60, 1000} {
		if *values[i] == 0 {
			*values[i] = max
		}
		if *values[i] < 1 || *values[i] > max {
			return l, UAErrorf(Invalid, "invalid_request")
		}
	}
	return l, nil
}

type UACollectionToken struct {
	Purpose       string
	SubjectID     int64
	SessionDigest string
	Epoch         int64
	PolicyVersion string
	Generation    int64
	AppScope      string
	CohortVersion string
	CohortID      string
	IssuedAt      int64
	ExpiresAt     int64
}

// UARequestOrigin содержит только серверную acceptance identity; JSON/headers его не создают.
type UARequestOrigin struct {
	IntentID      string
	ActionID      UAActionID
	SubjectID     int64
	SessionDigest string
	AuthzEpoch    int64
	PolicyVersion string
	Generation    int64
	AppScope      string
	CohortVersion string
	CohortID      string
	AcceptedAt    time.Time
}
type uaOriginKey struct{}

func WithUARequestOrigin(ctx context.Context, v UARequestOrigin) context.Context {
	return context.WithValue(ctx, uaOriginKey{}, v)
}
func CurrentUARequestOrigin(ctx context.Context) (UARequestOrigin, bool) {
	v, ok := ctx.Value(uaOriginKey{}).(UARequestOrigin)
	return v, ok
}

type uaSessionKey struct{}

// WithUASessionDigest вызывается trusted HTTP auth после успешного SessionView; raw cookie не сохраняется.
func WithUASessionDigest(ctx context.Context, digest string) context.Context {
	return context.WithValue(ctx, uaSessionKey{}, digest)
}
func CurrentUASessionDigest(ctx context.Context) string {
	v, _ := ctx.Value(uaSessionKey{}).(string)
	return v
}

type UARateLimitError struct{ RetryAfterSeconds int }

func (e *UARateLimitError) Error() string { return "rate_limited: quota_exceeded" }
func (e *UARateLimitError) Unwrap() error { return UAErrorf(Limited, "quota_exceeded") }
