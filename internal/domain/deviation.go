package domain

import (
	"math"
	"time"
)

type DeviationPair struct {
	PairID             string  `json:"pair_id"`
	SourceID           string  `json:"source_id"`
	MeasurementFieldID string  `json:"measurement_field_id"`
	SetpointFieldID    string  `json:"setpoint_field_id"`
	MeasurementChannel string  `json:"measurement_channel"`
	SetpointChannel    string  `json:"setpoint_channel"`
	Unit               string  `json:"unit"`
	SetpointUnit       string  `json:"setpoint_unit"`
	AbsoluteUnit       string  `json:"absolute_unit"`
	Direction          string  `json:"direction"`
	RelativeAllowed    bool    `json:"relative_allowed"`
	MaxAgeSeconds      int     `json:"max_age_seconds"`
	RunningField       string  `json:"running_field"`
	RunningThreshold   float64 `json:"running_threshold"`
	MappingVersion     string  `json:"mapping_version"`
	Demo               bool    `json:"demo"`
}
type DeviationQuery struct {
	AsOf      time.Time          `json:"as_of"`
	Selection OperatingSelection `json:"selection"`
	PairID    string             `json:"pair_id"`
	Direction string             `json:"direction"`
	Mode      string             `json:"mode"`
	Threshold float64            `json:"threshold"`
	View      string             `json:"view"`
	Sort      string             `json:"sort,omitempty"`
}
type DeviationReportRequest struct {
	DeviationQuery
	PageSize       int    `json:"page_size,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
	ExpectedViewID string `json:"expected_view_id,omitempty"`
}
type DeviationSetpoint struct {
	ID        string     `json:"id"`
	Value     *float64   `json:"value"`
	ValidFrom time.Time  `json:"valid_from"`
	ValidTo   *time.Time `json:"valid_to"`
	Quality   string     `json:"quality"`
}
type DeviationInput struct {
	MappingChanged bool
	Fact           *float64
	MeasuredAt     time.Time
	Quality        string
	Running        *bool
	Setpoints      []DeviationSetpoint
}
type DeviationEvaluation struct {
	Status     string             `json:"status"`
	Reason     string             `json:"reason,omitempty"`
	Difference *float64           `json:"difference"`
	Setpoint   *DeviationSetpoint `json:"-"`
}
type DeviationContext struct {
	WellID             PassportID     `json:"well_id"`
	PairID             string         `json:"pair_id"`
	SourceID           string         `json:"source_id"`
	MeasurementFieldID string         `json:"measurement_field_id"`
	SetpointFieldID    string         `json:"setpoint_field_id"`
	MeasurementChannel string         `json:"measurement_channel"`
	SetpointChannel    string         `json:"setpoint_channel"`
	MappingVersion     string         `json:"mapping_version"`
	MeasurementID      string         `json:"measurement_id"`
	SetpointID         string         `json:"setpoint_id"`
	MeasuredAt         time.Time      `json:"measured_at"`
	SetpointValidFrom  time.Time      `json:"setpoint_valid_from"`
	SetpointValidTo    *time.Time     `json:"setpoint_valid_to"`
	Quality            string         `json:"quality"`
	Fact               float64        `json:"fact"`
	Setpoint           float64        `json:"setpoint"`
	Difference         float64        `json:"difference"`
	Unit               string         `json:"unit"`
	MeasurementUnit    string         `json:"measurement_unit"`
	DifferenceUnit     string         `json:"difference_unit"`
	Query              DeviationQuery `json:"query"`
	ViewID             string         `json:"view_id"`
	CapturedAt         time.Time      `json:"captured_at"`
	GraphFrom          time.Time      `json:"graph_from"`
	GraphTo            time.Time      `json:"graph_to"`
	Demo               bool           `json:"demo"`
}

// DeviationTaskSummary contains the fields displayed by a report row.
type DeviationTaskSummary struct {
	ID               int64                  `json:"task_id,string"`
	Revision         int64                  `json:"revision,string"`
	Status           string                 `json:"status"`
	Assignee         *UAEmployee            `json:"assignee"`
	DueDate          string                 `json:"due_date"`
	TerminalAt       *time.Time             `json:"terminal_at"`
	Completion       *UATaskCompletion      `json:"completion"`
	DeviationContext *DeviationContext      `json:"deviation_context"`
	Observations     []TelemetryObservation `json:"observations,omitempty"`
}
type DeviationRowResults struct {
	Open            *DeviationTaskSummary `json:"open"`
	LatestCompleted *DeviationTaskSummary `json:"latest_completed"`
}

type DeviationRow struct {
	WellID     PassportID           `json:"well_id"`
	WellNumber *string              `json:"well_number"`
	Results    *DeviationRowResults `json:"results,omitempty"`
	DeviationEvaluation
	ContextToken string            `json:"context_token,omitempty"`
	Context      *DeviationContext `json:"context,omitempty"`
}
type DeviationReport struct {
	ViewID          string         `json:"view_id"`
	CapturedAt      time.Time      `json:"captured_at"`
	NormalizedQuery DeviationQuery `json:"normalized_query"`
	Items           []DeviationRow `json:"items"`
	NextCursor      *string        `json:"next_cursor"`
}

func EvaluateDeviation(q DeviationQuery, p DeviationPair, i DeviationInput) DeviationEvaluation {
	fail := func(reason string) DeviationEvaluation {
		return DeviationEvaluation{Status: "unavailable", Reason: reason}
	}
	if i.MappingChanged {
		return fail("incompatible_mapping_history")
	}
	if i.Fact == nil || math.IsNaN(*i.Fact) || math.IsInf(*i.Fact, 0) {
		return fail("missing_measurement")
	}
	if i.Running == nil {
		return fail("unknown_state")
	}
	if !*i.Running {
		return fail("idle")
	}
	if i.MeasuredAt.After(q.AsOf) || q.AsOf.Sub(i.MeasuredAt) > time.Duration(p.MaxAgeSeconds)*time.Second {
		return fail("stale_measurement")
	}
	if i.Quality != "" && i.Quality != "good" {
		return fail("bad_quality")
	}
	if p.Unit != p.SetpointUnit {
		return fail("incompatible_units")
	}
	var found *DeviationSetpoint
	for n := range i.Setpoints {
		v := &i.Setpoints[n]
		if !v.ValidFrom.After(i.MeasuredAt) && (v.ValidTo == nil || i.MeasuredAt.Before(*v.ValidTo)) {
			if found != nil {
				return fail("ambiguous_setpoint")
			}
			found = v
		}
	}
	if found == nil || found.Value == nil {
		return fail("missing_setpoint")
	}
	if found.Quality != "" && found.Quality != "good" {
		return fail("bad_quality")
	}
	diff := *i.Fact - *found.Value
	if q.Direction == "below" {
		diff = -diff
	}
	if q.Mode == "percent" {
		if !p.RelativeAllowed || *found.Value <= 0 {
			return fail("invalid_percent_base")
		}
		diff = diff / *found.Value * 100
	}
	status := "normal"
	if diff > q.Threshold {
		status = "deviation"
	}
	return DeviationEvaluation{Status: status, Difference: &diff, Setpoint: found}
}
