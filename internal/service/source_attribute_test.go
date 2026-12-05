package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestMapTelemetryTypedAttributeOnlyAndSparse(t *testing.T) {
	source := domain.TelemetrySource{WellField: "well", TimeField: "time", Mappings: []domain.Mapping{
		{Field: "flag", Parameter: "flag", Scale: 1, ReportField: &domain.SourceFieldOptions{Name: "Флаг", Type: "boolean", Purpose: "attribute"}},
		{Field: "label", Parameter: "label", Scale: 1, ReportField: &domain.SourceFieldOptions{Name: "Имя", Type: "string", Purpose: "attribute"}},
		{Field: "date", Parameter: "date", Scale: 1, ReportField: &domain.SourceFieldOptions{Name: "Дата", Type: "datetime", Purpose: "attribute"}},
		{Field: "num", Parameter: "num", Scale: 1, ReportField: &domain.SourceFieldOptions{Name: "Число", Type: "number", Purpose: "attribute"}},
	}}
	rows := []map[string]any{{"well": "1", "time": "2026-01-01T00:00:00Z", "flag": false, "label": "Норма", "date": "2026-01-01T03:00:00+03:00", "num": json.Number("0")}, {"well": "1", "time": "2026-01-01T01:00:00Z", "flag": nil}}
	points, rejected := MapTelemetryAt(rows, source, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	if rejected != 0 || len(points) != 2 || len(points[0].Values) != 0 || len(points[0].Setpoints) != 0 || len(points[0].Attributes) != 4 {
		t.Fatal(points, rejected)
	}
	if string(points[0].Attributes["flag"].Value) != "false" || string(points[0].Attributes["num"].Value) != "0" || string(points[0].Attributes["date"].Value) != `"2026-01-01T00:00:00Z"` {
		t.Fatal(points[0].Attributes)
	}
	if len(points[1].Attributes) != 1 || string(points[1].Attributes["flag"].Value) != "null" {
		t.Fatal("sparse became null or explicit null lost", points[1].Attributes)
	}
}
