package service

import (
	"context"
	"encoding/json"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"os"
	"testing"
	"time"
)

func TestDevPlanAndBoundedTelemetry(t *testing.T) {
	p, e := PlanDevSeed(domain.DefaultDevSeedOptions())
	if e != nil {
		t.Fatal(e)
	}
	if len(p.Members) != 100 || len(p.Personas) != 10 || len(p.Channels) != 13 || p.MaximumMeasurements != 216000 {
		t.Fatal(p)
	}
	seen := map[int64]bool{}
	counts := map[int64]int{}
	for i, m := range p.Members {
		if m.WellID != int64(2001+i) || m.UnitekID != int64(-910000-i) || seen[m.UnitekID] {
			t.Fatal(m)
		}
		seen[m.UnitekID] = true
		counts[m.Department]++
	}
	for _, id := range []int64{9111, 9112, 9121, 9122} {
		if counts[id] != 17 {
			t.Fatal(counts)
		}
	}
	o := p.Options
	o.Seed++
	other, e := PlanDevSeed(o)
	if e != nil || other.Fingerprint == p.Fingerprint {
		t.Fatal(e)
	}
	o.Days = 366
	if _, e := PlanDevSeed(o); e == nil {
		t.Fatal("unbounded days")
	}
	n, zero, null := 0, false, false
	if e := StreamDevTelemetry(context.Background(), p, 0, func(m domain.DevMeasurement) error {
		n++
		if len(m.Values) != 13 {
			t.Fatal(m)
		}
		if m.Values["F_out"] != nil && *m.Values["F_out"] == 0 {
			zero = true
		}
		if m.Values["R_izol"] == nil {
			null = true
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if n > 2160 || n < 2100 || !zero || !null {
		t.Fatal(n, zero, null)
	}
}

func TestDevRawIngressMarkersAndValidZero(t *testing.T) {
	source := domain.TelemetrySource{WellField: "well_id", TimeField: "timestamp", Mappings: []domain.Mapping{{Field: "F_out", Parameter: "F_out", Scale: 1}, {Field: "R_izol", Parameter: "R_izol", Scale: 2}, {Field: "reactive", Parameter: "energy_Input_energy_reactive_total_kW", Scale: 2}, {Field: "set_pressure", Parameter: "Annulus_pressure", Scale: 1, IsSet: true}}}
	for _, name := range []string{"markers", "zero"} {
		raw, e := os.ReadFile("testdata/dev-ingress-" + name + ".json")
		if e != nil {
			t.Fatal(e)
		}
		var records []map[string]any
		if e = json.Unmarshal(raw, &records); e != nil {
			t.Fatal(e)
		}
		rows, rejected := MapTelemetryAt(records, source, time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC))
		if rejected != 0 || len(rows) != 1 {
			t.Fatal(rows, rejected)
		}
		v := rows[0].Values
		if _, ok := v["Annulus_pressure"]; ok {
			t.Fatal("setpoint leaked")
		}
		if name == "markers" {
			if v["R_izol"] != nil || v["energy_Input_energy_reactive_total_kW"] != nil {
				t.Fatal(v)
			}
		} else {
			for _, key := range []string{"F_out", "R_izol", "energy_Input_energy_reactive_total_kW"} {
				if v[key] == nil || *v[key] != 0 {
					t.Fatal(v)
				}
			}
		}
	}
}
