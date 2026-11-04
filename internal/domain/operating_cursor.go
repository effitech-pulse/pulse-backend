package domain

import (
	"encoding/base64"
	"encoding/json"
)

type operatingHistoryCursor struct {
	Fingerprint string `json:"fingerprint"`
	Offset      int    `json:"offset"`
}

// EncodeOperatingHistoryCursor кодирует server-only позицию неизменившейся истории.
func EncodeOperatingHistoryCursor(fingerprint string, offset int) string {
	raw, _ := json.Marshal(operatingHistoryCursor{Fingerprint: fingerprint, Offset: offset})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeOperatingHistoryCursor отклоняет произвольный OFFSET и неканоничные payloads.
// Каждая revision интервала имеет ровно одно audit-событие, поэтому head ограничивает offset.
func DecodeOperatingHistoryCursor(raw, fingerprint string, head PassportRevision) (int, error) {
	if raw == "" {
		return 0, nil
	}
	invalid := func() (int, error) { return 0, OperatingError(Invalid, "cursor_restart_required") }
	if len(raw) > 4096 {
		return invalid()
	}
	payload, e := base64.RawURLEncoding.DecodeString(raw)
	if e != nil {
		return invalid()
	}
	var cursor operatingHistoryCursor
	if json.Unmarshal(payload, &cursor) != nil || cursor.Fingerprint != fingerprint || cursor.Offset <= 0 || int64(cursor.Offset) >= int64(head) {
		return invalid()
	}
	if EncodeOperatingHistoryCursor(cursor.Fingerprint, cursor.Offset) != raw {
		return invalid()
	}
	return cursor.Offset, nil
}
