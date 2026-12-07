package domain

import (
	"strings"
	"time"
)

type WellTelemetrySources struct {
	Items []WellTelemetrySource `json:"items"`
}
type WellTelemetrySource struct {
	SourceID string                 `json:"source_id"`
	Name     string                 `json:"name"`
	Channels []WellTelemetryChannel `json:"channels"`
	From     time.Time              `json:"from"`
	To       time.Time              `json:"to"`
}
type WellTelemetryChannel struct {
	Channel string `json:"channel"`
	Label   string `json:"label"`
	Unit    string `json:"unit"`
}

// TelemetryMeasurementMapping отделяет текущие измерения от уставок и атрибутов.
func TelemetryMeasurementMapping(m Mapping) bool {
	o := SourceMappingOptions(m)
	return o.Type == "number" && o.Purpose == "measurement" && !m.IsSet && !strings.HasPrefix(m.Parameter, "set_")
}
