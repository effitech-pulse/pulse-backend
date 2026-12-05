package service

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func mapSourceAttribute(value any, m domain.Mapping) domain.SourceAttributeValue {
	options := domain.SourceMappingOptions(m)
	out := domain.SourceAttributeValue{Type: options.Type, Value: json.RawMessage("null")}
	if value == nil {
		return out
	}
	var normalized any
	switch options.Type {
	case "number":
		normalized = cleanValue(value, m)
	case "string":
		if text, ok := value.(string); ok {
			normalized = text
		}
	case "boolean":
		switch v := value.(type) {
		case bool:
			normalized = v
		case string:
			if b, e := strconv.ParseBool(strings.TrimSpace(v)); e == nil {
				normalized = b
			}
		case json.Number:
			if v == "0" {
				normalized = false
			} else if v == "1" {
				normalized = true
			}
		case int64:
			if v == 0 || v == 1 {
				normalized = v == 1
			}
		case float64:
			if v == 0 || v == 1 {
				normalized = v == 1
			}
		}
	case "datetime":
		var stamp time.Time
		switch v := value.(type) {
		case time.Time:
			stamp = v
		case string:
			stamp, _ = time.Parse(time.RFC3339Nano, v)
		}
		if !stamp.IsZero() {
			normalized = stamp.UTC().Format(time.RFC3339Nano)
		}
	}
	if raw, e := json.Marshal(normalized); e == nil {
		out.Value = raw
	}
	return out
}
