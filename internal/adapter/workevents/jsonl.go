// Package workevents нормализует журнал действий демонстрационного источника.
package workevents

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type sourceEvent struct {
	Source      string    `json:"source"`
	EventID     string    `json:"event_id"`
	OccurredAt  time.Time `json:"occurred_at"`
	EmployeeKey string    `json:"employee_key"`
	Action      string    `json:"action"`
	ObjectID    string    `json:"object_id"`
}

// Decode проверяет всю пачку до записи и связывает сотрудников по явному mapping.
func Decode(r io.Reader, employees map[string]int64, now time.Time) ([]domain.EmployeeWorkEventV1, error) {
	scanner := bufio.NewScanner(io.LimitReader(r, 4*1024*1024+1))
	scanner.Buffer(make([]byte, 4096), 64*1024)
	out := make([]domain.EmployeeWorkEventV1, 0)
	size := 0
	for scanner.Scan() {
		size += len(scanner.Bytes()) + 1
		if size > 4*1024*1024 || len(out) >= 1000 {
			return nil, fmt.Errorf("event batch limit exceeded")
		}
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var row sourceEvent
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&row); err != nil {
			return nil, fmt.Errorf("invalid event at line %d: %w", len(out)+1, err)
		}
		if decoder.Decode(new(any)) != io.EOF {
			return nil, fmt.Errorf("trailing event JSON")
		}
		actor := employees[row.EmployeeKey]
		if row.Source != "demo-work-journal" || row.EventID == "" || len(row.EventID) > 160 || strings.TrimSpace(row.EventID) != row.EventID || row.ObjectID == "" || len(row.ObjectID) > 500 || actor <= 0 || row.OccurredAt.IsZero() || row.OccurredAt.After(now) || row.OccurredAt.Before(now.AddDate(0, 0, -90)) {
			return nil, fmt.Errorf("invalid or unmapped event")
		}
		switch row.Action {
		case "create", "start", "complete", "cancel", "reopen", "reassign", "edit", "link", "unlink":
		default:
			return nil, fmt.Errorf("unsupported event action")
		}
		row.OccurredAt = row.OccurredAt.UTC().Truncate(time.Microsecond)
		event := domain.EmployeeWorkEventV1{SourceID: row.Source, EventID: row.EventID, OccurredAt: row.OccurredAt, RecordedAt: now.UTC(), ActorAccountID: actor, ActorKind: "personal", Action: row.Action, ObjectID: row.ObjectID}
		event.PayloadHash = domain.WorkEventFingerprint(event)
		out = append(out, event)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty event batch")
	}
	return out, nil
}
