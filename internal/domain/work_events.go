package domain

import (
	"crypto/sha256"
	"encoding/json"
	"time"
)

// EmployeeWorkEventV1 представляет подтверждённое действие внешнего тестового источника.
type EmployeeWorkEventV1 struct {
	SourceID       string
	EventID        string
	OccurredAt     time.Time
	RecordedAt     time.Time
	ActorAccountID int64
	ActorKind      string
	Action         string
	ObjectID       string
	PayloadHash    [32]byte
}

type WorkEventImportResult struct {
	Inserted   int `json:"inserted"`
	Duplicates int `json:"duplicates"`
}

// WorkEventFingerprint связывает устойчивую идентичность с нормализованным содержимым.
func WorkEventFingerprint(event EmployeeWorkEventV1) [32]byte {
	canonical, _ := json.Marshal(struct {
		Source, EventID  string
		OccurredAt       time.Time
		Actor            int64
		Action, ObjectID string
	}{event.SourceID, event.EventID, event.OccurredAt.UTC().Truncate(time.Microsecond), event.ActorAccountID, event.Action, event.ObjectID})
	return sha256.Sum256(canonical)
}
