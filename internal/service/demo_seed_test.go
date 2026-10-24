package service

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestDemoYearIsStreamingDeterministicAndPhysical(t *testing.T) {
	p, err := PlanDemoSeed(domain.DefaultDemoSeedOptions())
	if err != nil {
		t.Fatal(err)
	}
	if p.Wells != 60 || p.Hours != 8760 || p.Users != 10 || p.Departments != 6 || p.Start.Format(time.RFC3339) != "2025-10-24T00:00:00+03:00" {
		t.Fatal(p)
	}
	var count, zeros, gaps, flow int
	var first domain.DemoMeasurement
	err = StreamDemoTelemetry(context.Background(), p, 0, func(m domain.DemoMeasurement) error {
		if count == 0 {
			first = m
		}
		count++
		if m.Values["F_out"] != nil && *m.Values["F_out"] == 0 {
			zeros++
		}
		if m.Values["R_izol"] == nil {
			gaps++
		}
		if _, ok := m.Values["Flowrate for previously day"]; ok {
			flow++
		}
		for _, forbidden := range []string{"risk", "scenario", "failure_type", "label", "shap"} {
			if _, ok := m.Values[forbidden]; ok {
				t.Fatal("truth leakage", forbidden)
			}
		}
		return nil
	})
	if err != nil || count >= 8760 || count < 8600 || zeros == 0 || gaps == 0 || flow < 350 {
		t.Fatal(count, zeros, gaps, flow, err)
	}
	var repeated domain.DemoMeasurement
	_ = StreamDemoTelemetry(context.Background(), p, 0, func(m domain.DemoMeasurement) error { repeated = m; return context.Canceled })
	if !reflect.DeepEqual(first, repeated) {
		t.Fatal("not deterministic")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = StreamDemoTelemetry(ctx, p, 0, func(domain.DemoMeasurement) error { t.Fatal("callback after cancel"); return nil }); err == nil {
		t.Fatal("cancel ignored")
	}
}

func TestDemoPlanRejectsInvalidAndPinsParameters(t *testing.T) {
	o := domain.DefaultDemoSeedOptions()
	a, _ := PlanDemoSeed(o)
	o.Seed++
	b, _ := PlanDemoSeed(o)
	if a.Fingerprint == b.Fingerprint {
		t.Fatal("seed not pinned")
	}
	for _, mutate := range []func(*domain.DemoSeedOptions){func(o *domain.DemoSeedOptions) { o.EndDate = o.StartDate }, func(o *domain.DemoSeedOptions) { o.WellsPerDepartment = 0 }, func(o *domain.DemoSeedOptions) { o.StartDate = "bad" }} {
		o = domain.DefaultDemoSeedOptions()
		mutate(&o)
		if _, e := PlanDemoSeed(o); e == nil {
			t.Fatal("invalid accepted", o)
		}
	}
}

func TestDemoHasStableWellsAndCausalDailyProduction(t *testing.T) {
	p, _ := PlanDemoSeed(domain.DefaultDemoSeedOptions())
	var stops int
	var previousProduction bool
	err := StreamDemoTelemetry(context.Background(), p, 2, func(m domain.DemoMeasurement) error {
		if *m.Values["F_out"] == 0 {
			stops++
		}
		if _, ok := m.Values["Flowrate for current day"]; ok {
			t.Fatal("midnight current-day production looks ahead")
		}
		if value, ok := m.Values["Flowrate for previously day"]; ok && value != nil {
			previousProduction = true
		}
		return nil
	})
	if err != nil || stops != 0 || !previousProduction {
		t.Fatal(stops, previousProduction, err)
	}
}

func TestDemoDeclinesBeforeFailureAndRecovers(t *testing.T) {
	p, _ := PlanDemoSeed(domain.DefaultDemoSeedOptions())
	profile := DemoProfile(p, 0)
	fail := profile.FailureHours[0]
	points := map[int]domain.DemoMeasurement{}
	if err := StreamDemoTelemetry(context.Background(), p, 0, func(m domain.DemoMeasurement) error {
		hour := int(m.At.Sub(p.Start) / time.Hour)
		points[hour] = m
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	earlier := points[fail-12*24]
	later := points[fail-24]
	stopped := points[fail+1]
	recovered := points[fail+49]
	if *later.Values["Motor_winding_temperature"]-*earlier.Values["Motor_winding_temperature"] < 15 {
		t.Fatal("missing gradual decline")
	}
	if *stopped.Values["F_out"] != 0 || *stopped.Values["Ia"] != 0 || *recovered.Values["F_out"] <= 0 {
		t.Fatal("stop or recovery missing")
	}
	if len(DemoProfile(p, 2).FailureHours) != 0 {
		t.Fatal("stable well has incidents")
	}
}
