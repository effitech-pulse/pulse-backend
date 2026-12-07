package main

import (
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestSyntheticRawUsesAuthoritativeScale(t *testing.T) {
	schema := domain.TelemetrySchemaSnapshot{}
	for _, name := range []string{"F_out", "Ia", "Ib", "Ic", "Ped_load"} {
		schema.Channels = append(schema.Channels, domain.TelemetryChannel{Canonical: name, Scale: 0.1})
	}
	schema.Channels = append(schema.Channels, domain.TelemetryChannel{Canonical: "CosF", Scale: 0.001})
	raw, err := syntheticCSV(time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC), &schema)
	if err != nil {
		t.Fatal(err)
	}
	if row := strings.Split(raw, "\n")[1]; row != "2026-09-19T00:00:00Z,500,200,200,200,650,850" {
		t.Fatal(row)
	}
	canonical, err := syntheticCSV(time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC), nil)
	if err != nil {
		t.Fatal(err)
	}
	if row := strings.Split(canonical, "\n")[1]; row != "2026-09-19T00:00:00Z,50,20,20,20,65,0.85" {
		t.Fatal(row)
	}
}

func TestCohortCSVMatchesAcceptedSevenChannelRecipe(t *testing.T) {
	rows := strings.Split(cohortCSV(time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC)), "\n")
	if rows[0] != "timestamp,CosF,F_out,Ia,Motor_winding_temperature,Ped_load,Pump_intake_pressure_kgs,qg" {
		t.Fatal(rows[0])
	}
	if rows[1] != "2026-09-19T00:00:00Z,0.85,50,20,90,65,80,100" {
		t.Fatal(rows[1])
	}
	if rows[len(rows)-2] != "2026-10-20T00:00:00Z,0.85,50,20,90,65,80,100" || len(rows) != 747 {
		t.Fatal("31-day bounded recipe mismatch")
	}
}
