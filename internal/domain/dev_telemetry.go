package domain

import (
	"context"
	"fmt"
	"math"
	"time"
)

// StreamDevTelemetry сохраняет максимум один слот в памяти; truth не входит в channels.
func StreamDevTelemetry(ctx context.Context, p DevSeedPlan, ordinal int, emit func(DevMeasurement) error) error {
	if ordinal < 0 || ordinal >= 100 {
		return fmt.Errorf("invalid dev ordinal")
	}
	var frozen map[string]*float64
	for h := 0; h < p.Options.Days*24; h++ {
		if e := ctx.Err(); e != nil {
			return e
		}
		if (h+ordinal*7)%552 >= 201 && (h+ordinal*7)%552 < 207 {
			continue
		}
		v := map[string]*float64{}
		put := func(k string, x float64) { v[k] = &x }
		drift := math.Max(0, math.Sin(float64(h+ordinal*13)/240))
		noise := math.Sin(float64(h*17+ordinal*11+int(p.Options.Seed)%100)) * .15
		f := 50.0 + float64(ordinal%4)
		a := 25 + float64(ordinal%11) + drift*4 + noise
		load := 60 + drift*10
		if h%720 >= 672 {
			f, a, load = 0, 0, 0
		}
		put("F_out", f)
		put("Ia", a)
		put("Ib", a*1.01)
		put("Ic", a*.99)
		put("Ped_load", load)
		put("CosF", .82-drift*.12)
		put("R_izol", 600-drift*180)
		put("Motor_winding_temperature", 70+drift*18+noise)
		put("Pump_intake_pressure_kgs", 25-drift*3)
		put("Annulus_pressure", 5+float64(ordinal%3))
		for _, k := range []string{"Vibration_X", "Vibration_Y", "Vibration_Z"} {
			put(k, 1+drift*2+noise)
		}
		if h%127 == 0 {
			v["R_izol"] = nil
		}
		if h%300 >= 290 && frozen != nil {
			v = frozen
		} else {
			frozen = v
		}
		if e := emit(DevMeasurement{At: p.Start.Add(time.Duration(h) * time.Hour), Values: v}); e != nil {
			return e
		}
	}
	return nil
}
