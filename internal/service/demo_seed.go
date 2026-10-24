package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"time"
	_ "time/tzdata"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// PlanDemoSeed валидирует пределы до открытия БД или файлов секретов.
func PlanDemoSeed(o domain.DemoSeedOptions) (domain.DemoSeedPlan, error) {
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		return domain.DemoSeedPlan{}, err
	}
	start, e1 := time.ParseInLocation(time.DateOnly, o.StartDate, loc)
	end, e2 := time.ParseInLocation(time.DateOnly, o.EndDate, loc)
	if e1 != nil || e2 != nil || !end.After(start) || end.Sub(start) > 2*366*24*time.Hour || o.WellsPerDepartment < 1 || o.WellsPerDepartment > 100 {
		return domain.DemoSeedPlan{}, fmt.Errorf("dates must define 1..732 days; wells-per-department must be 1..100")
	}
	p := domain.DemoSeedPlan{Version: "demo_year_v1", Synthetic: true, Options: o, Start: start, End: end, Hours: int(end.Sub(start) / time.Hour), Wells: 6 * o.WellsPerDepartment, Users: 10, Teams: 2, Departments: 6}
	p.MaximumMeasurements = p.Wells * p.Hours
	raw, _ := json.Marshal(p)
	hash := sha256.Sum256(raw)
	p.Fingerprint = hex.EncodeToString(hash[:])
	return p, nil
}

// StreamDemoTelemetry держит один час в памяти; callback задаёт backpressure.
// Truth (тип сценария/момент отказа) не является входным каналом.
func StreamDemoTelemetry(ctx context.Context, p domain.DemoSeedPlan, well int, emit func(domain.DemoMeasurement) error) error {
	random := rand.New(rand.NewSource(p.Options.Seed + int64(well)*1000003))
	pointer := func(v float64) *float64 { return &v }
	profile := DemoProfile(p, well)
	previousDay, dayProduction := 0.0, 0.0
	for h := 0; h < p.Hours; h++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Короткий обрыв связи каждые 23 дня. DHS_state отдельно не выдумывается.
		phase := (h + well*7) % (23 * 24)
		gap := phase >= 201 && phase < 207
		at := p.Start.Add(time.Duration(h) * time.Hour)
		// Постепенное ухудшение за 12 суток до остановки, восстановление после 48 ч.
		cycle := (h + profile.OffsetHours) % profile.CycleHours
		progress := math.Max(0, float64(cycle-(profile.CycleHours-14*24))/(12*24))
		progress = math.Min(1, progress)
		stopped := cycle >= profile.CycleHours-48
		if profile.Stable {
			progress = 0
			stopped = false
		}
		season := math.Sin(float64(h) * 2 * math.Pi / (365 * 24))
		noise := random.NormFloat64() * .25
		frequency := 50 + float64(well%4)
		current := 25 + float64(well%11) + noise + progress*5
		load := 55 + float64(well%9) + progress*12
		if well%4 == 2 {
			current -= progress * 12
			load -= progress * 25
		}
		rate := 85 + float64(well%17)*3 + season*4 - progress*30
		if stopped {
			frequency = 0
			current = 0
			load = 0
			rate = 0
		}
		values := map[string]*float64{
			"F_out": pointer(frequency), "Ia": pointer(current), "Ib": pointer(current * 1.01), "Ic": pointer(current * .99),
			"Ped_load": pointer(load), "Motor_winding_temperature": pointer(70 + season*2 + progress*20 + noise),
			"Pump_intake_pressure_kgs": pointer(25 + float64(well%6) - progress*3 + noise*.1),
			"Annulus_pressure":         pointer(5 + float64(well%3) + noise*.1), "CosF": pointer(.82 - progress*.15),
			"Vibration_X": pointer(1 + progress*2 + math.Abs(noise)*.1), "R_izol": pointer(600 - progress*180),
			"DHS_state": pointer(1),
		}
		if h%127 == 0 {
			values["R_izol"] = nil
		}
		if at.Hour() == 0 {
			previousDay = dayProduction
			dayProduction = 0
			if h > 0 {
				values["Flowrate for previously day"] = pointer(previousDay)
			}
		}
		dayProduction += math.Max(0, rate) / 24
		if gap {
			continue
		}
		if err := emit(domain.DemoMeasurement{At: at, Values: values}); err != nil {
			return err
		}
	}
	return nil
}

func DemoLogins() []string {
	return []string{"demo.admin", "demo.leader.a", "demo.tech.a1", "demo.tech.a2", "demo.tech.a3", "demo.tech.a4", "demo.leader.b", "demo.tech.b1", "demo.viewer.b1", "demo.tech.b2"}
}

type DemoSeedStore interface {
	ApplyDemoSeed(context.Context, domain.DemoSeedPlan, []domain.DemoCredential, []domain.DemoWellProfile, domain.DemoTelemetryStream) (domain.DemoSeedResult, error)
}

func ApplyDemoSeed(ctx context.Context, store DemoSeedStore, p domain.DemoSeedPlan, credentials []domain.DemoCredential) (domain.DemoSeedResult, error) {
	actual, err := PlanDemoSeed(p.Options)
	if err != nil {
		return domain.DemoSeedResult{}, err
	}
	actualJSON, _ := json.Marshal(actual)
	providedJSON, _ := json.Marshal(p)
	if !bytes.Equal(actualJSON, providedJSON) {
		return domain.DemoSeedResult{}, fmt.Errorf("demo plan does not match recipe")
	}
	logins := DemoLogins()
	if len(credentials) != len(logins) {
		return domain.DemoSeedResult{}, fmt.Errorf("exactly ten demo credentials required")
	}
	for i, c := range credentials {
		if c.Login != logins[i] || len(c.Password) < 20 || len(c.Password) > 72 {
			return domain.DemoSeedResult{}, fmt.Errorf("invalid demo credentials")
		}
	}
	profiles := make([]domain.DemoWellProfile, p.Wells)
	for i := range profiles {
		profiles[i] = DemoProfile(p, i)
	}
	return store.ApplyDemoSeed(ctx, p, credentials, profiles, func(ctx context.Context, well int, emit func(domain.DemoMeasurement) error) error {
		return StreamDemoTelemetry(ctx, p, well, emit)
	})
}

// DemoProfile задаёт стабильную треть фонда и разные периоды отказов остальных.
func DemoProfile(p domain.DemoSeedPlan, well int) domain.DemoWellProfile {
	types := []string{"Механическое засорение/отложения (#2/#8/#9)", "Парафин в НКТ", "ВНЭ (эмульсии)", "Износ РК"}
	v := domain.DemoWellProfile{Stable: well%3 == 2, CycleHours: (90 + well%3*14) * 24, FailureType: types[well%4]}
	v.OffsetHours = (well * 37) % v.CycleHours
	if !v.Stable {
		for h := v.CycleHours - 48 - v.OffsetHours; h < p.Hours; h += v.CycleHours {
			if h >= 0 {
				v.FailureHours = append(v.FailureHours, h)
			}
		}
	}
	return v
}
