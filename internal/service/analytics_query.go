package service

import (
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"time"
)

// ResolveAnalyticsRange anchors relative calendar days to the shared execution pin.
func ResolveAnalyticsRange(r domain.AnalyticsTimeRange, typ, timezone string, at time.Time) (string, string, error) {
	if r.Kind == "absolute" {
		return r.From, r.To, nil
	}
	if r.Kind != "relative_days" || r.Days < 1 || r.Days > 366 {
		return "", "", analyticsInvalid("relative range")
	}
	if timezone == "" {
		timezone = "Europe/Moscow"
	}
	loc, e := time.LoadLocation(timezone)
	if e != nil {
		return "", "", analyticsInvalid("timezone")
	}
	d := at.In(loc)
	end := time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc)
	start := end.AddDate(0, 0, -r.Days)
	if typ == "date" {
		return start.Format(time.DateOnly), end.Format(time.DateOnly), nil
	}
	return start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano), nil
}
