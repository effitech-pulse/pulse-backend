package domain

import (
	"context"
	"time"
)

// DemoSeedOptions фиксирует рецепт синтетического набора, а не результат модели.
type DemoSeedOptions struct {
	StartDate          string `json:"start_date"`
	EndDate            string `json:"end_date"`
	Seed               int64  `json:"seed"`
	WellsPerDepartment int    `json:"wells_per_department"`
}

func DefaultDemoSeedOptions() DemoSeedOptions {
	return DemoSeedOptions{StartDate: "2025-10-24", EndDate: "2026-10-24", Seed: 20261024, WellsPerDepartment: 10}
}

type DemoSeedPlan struct {
	Version             string          `json:"version"`
	Synthetic           bool            `json:"synthetic"`
	Options             DemoSeedOptions `json:"options"`
	Start               time.Time       `json:"start"`
	End                 time.Time       `json:"end"`
	Hours               int             `json:"hours_per_well"`
	Wells               int             `json:"wells"`
	Users               int             `json:"users"`
	Teams               int             `json:"teams"`
	Departments         int             `json:"departments"`
	MaximumMeasurements int             `json:"maximum_measurements"`
	Fingerprint         string          `json:"fingerprint"`
}

type DemoMeasurement struct {
	At     time.Time
	Values map[string]*float64
}

type DemoCredential struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

type DemoSeedResult struct {
	NoOp         bool  `json:"no_op"`
	Measurements int64 `json:"measurements"`
}

// DemoTelemetryStream передаёт в адаптер поток одного синтетического ряда.
type DemoTelemetryStream func(context.Context, int, func(DemoMeasurement) error) error

// DemoWellProfile — truth только генератора/реестра инцидентов, вне telemetry values.
type DemoWellProfile struct {
	Stable       bool
	CycleHours   int
	OffsetHours  int
	FailureType  string
	FailureHours []int
}
