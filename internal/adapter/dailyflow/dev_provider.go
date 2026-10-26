package dailyflow

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"time"
)

//go:embed profiles/dev100-v1.json
var devManifest []byte

const DevManifestSHA256 = "0c330c44ba25e30d1c048dcfe7a0544fb5a35f2e1239e4a81e8a53dcbb256ef1"

// NewDev строит отдельный годовой профиль, сохраняя PREP рецепт неизменным.
func NewDev(now time.Time) (*Provider, error) {
	if digest(devManifest) != DevManifestSHA256 {
		return nil, fmt.Errorf("dev daily manifest mismatch")
	}
	var profile domain.DailyFlowProfile
	if e := json.Unmarshal(devManifest, &profile); e != nil {
		return nil, e
	}
	end, _ := time.Parse(time.DateOnly, profile.EndDate)
	if now.Before(end.AddDate(0, 0, 1)) {
		return nil, fmt.Errorf("dev daily contains unclosed day")
	}
	p := &Provider{profile: profile, rows: map[int64][]domain.DailyFlowSourceRow{}}
	p.profile.ManifestSHA256 = digest(devManifest)
	start, _ := time.Parse(time.DateOnly, profile.StartDate)
	for _, m := range profile.Members {
		for day := 0; day < 365; day++ {
			r, e := generate(profile.Seed, m, day, start.AddDate(0, 0, day).Format(time.DateOnly))
			if e != nil {
				return nil, e
			}
			if r.ActualHundredths != nil && *r.ActualHundredths < 0 {
				v := int64(0)
				r.ActualHundredths = &v
			}
			p.rows[m.WellID] = append(p.rows[m.WellID], r)
		}
	}
	raw, e := json.Marshal(p.rows)
	if e != nil {
		return nil, e
	}
	p.profile.DatasetSHA256 = digest(raw)
	return p, nil
}
