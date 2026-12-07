package domain

import (
	"testing"
	"time"
)

func TestDeviationStrictDirectionAndHistoricalSetpoint(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		fact, set, threshold    float64
		direction, mode, status string
	}{{98, 80, 15, "above", "absolute", "deviation"}, {98, 95, 15, "above", "absolute", "normal"}, {95, 80, 15, "above", "absolute", "normal"}, {116, 100, 15, "above", "percent", "deviation"}, {50, 65, 10, "below", "absolute", "deviation"}, {55, 65, 10, "below", "absolute", "normal"}, {0, 65, 10, "below", "absolute", "deviation"}} {
		q := DeviationQuery{AsOf: now, Direction: tc.direction, Mode: tc.mode, Threshold: tc.threshold}
		p := DeviationPair{Unit: "%", SetpointUnit: "%", MaxAgeSeconds: 3600, RelativeAllowed: true}
		input := DeviationInput{Fact: &tc.fact, MeasuredAt: now, Running: boolPtrDeviation(true), Setpoints: []DeviationSetpoint{{Value: &tc.set, ValidFrom: now.Add(-time.Hour)}}}
		got := EvaluateDeviation(q, p, input)
		if got.Status != tc.status {
			t.Fatalf("%+v: %+v", tc, got)
		}
	}
}
func boolPtrDeviation(v bool) *bool { return &v }
func TestDeviationUnavailableReasons(t *testing.T) {
	now := time.Now()
	f, s := 50., 65.
	base := DeviationInput{Fact: &f, MeasuredAt: now, Running: boolPtrDeviation(true), Setpoints: []DeviationSetpoint{{Value: &s, ValidFrom: now.Add(-time.Hour)}}}
	for _, tc := range []struct {
		name   string
		change func(*DeviationInput, *DeviationPair)
	}{
		{"idle", func(i *DeviationInput, p *DeviationPair) { i.Running = boolPtrDeviation(false) }}, {"unknown_state", func(i *DeviationInput, p *DeviationPair) { i.Running = nil }},
		{"missing_measurement", func(i *DeviationInput, p *DeviationPair) { i.Fact = nil }}, {"stale_measurement", func(i *DeviationInput, p *DeviationPair) { i.MeasuredAt = now.Add(-2 * time.Hour) }},
		{"bad_quality", func(i *DeviationInput, p *DeviationPair) { i.Quality = "bad" }}, {"missing_setpoint", func(i *DeviationInput, p *DeviationPair) { i.Setpoints = nil }},
		{"ambiguous_setpoint", func(i *DeviationInput, p *DeviationPair) { i.Setpoints = append(i.Setpoints, i.Setpoints[0]) }}, {"incompatible_units", func(i *DeviationInput, p *DeviationPair) { p.SetpointUnit = "C" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := base
			i.Setpoints = append([]DeviationSetpoint(nil), base.Setpoints...)
			p := DeviationPair{Unit: "%", SetpointUnit: "%", MaxAgeSeconds: 3600}
			tc.change(&i, &p)
			got := EvaluateDeviation(DeviationQuery{AsOf: now, Direction: "below", Mode: "absolute", Threshold: 10}, p, i)
			if got.Reason != tc.name {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestDeviationPercentZeroAndHistoryBoundary(t *testing.T) {
	now := time.Now()
	f, zero, old, newValue := 116., 0., 100., 120.
	p := DeviationPair{Unit: "%", SetpointUnit: "%", RelativeAllowed: true, MaxAgeSeconds: 3600}
	q := DeviationQuery{AsOf: now, Direction: "above", Mode: "percent", Threshold: 15}
	input := DeviationInput{Fact: &f, MeasuredAt: now, Running: boolPtrDeviation(true), Setpoints: []DeviationSetpoint{{Value: &zero, ValidFrom: now.Add(-time.Hour)}}}
	if got := EvaluateDeviation(q, p, input); got.Reason != "invalid_percent_base" {
		t.Fatalf("zero: %+v", got)
	}
	input.Setpoints = []DeviationSetpoint{{Value: &old, ValidFrom: now.Add(-time.Hour), ValidTo: &now}, {Value: &newValue, ValidFrom: now}}
	if got := EvaluateDeviation(q, p, input); got.Status != "normal" || got.Setpoint.Value != &newValue {
		t.Fatalf("boundary %+v", got)
	}
}

func TestDeviationAbsentSampleIsMissingMeasurement(t *testing.T) {
	got := EvaluateDeviation(DeviationQuery{AsOf: time.Now()}, DeviationPair{MaxAgeSeconds: 3600}, DeviationInput{})
	if got.Reason != "missing_measurement" {
		t.Fatalf("got %+v", got)
	}
}
