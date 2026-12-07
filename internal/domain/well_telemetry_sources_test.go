package domain

import "testing"

func TestTelemetryMeasurementMapping(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    Mapping
		want bool
	}{
		{"legacy", Mapping{Parameter: "F_out"}, true},
		{"set prefix", Mapping{Parameter: "set_F_out"}, false},
		{"is set", Mapping{Parameter: "F_out", IsSet: true}, false},
		{"attribute", Mapping{Parameter: "F_out", ReportField: &SourceFieldOptions{Type: "number", Purpose: "attribute"}}, false},
		{"string", Mapping{Parameter: "F_out", ReportField: &SourceFieldOptions{Type: "string", Purpose: "measurement"}}, false},
		{"measurement", Mapping{Parameter: "F_out", ReportField: &SourceFieldOptions{Type: "number", Purpose: "measurement"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TelemetryMeasurementMapping(tc.m); got != tc.want {
				t.Fatalf("got %t", got)
			}
		})
	}
}
