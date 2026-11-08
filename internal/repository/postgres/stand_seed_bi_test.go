package postgres

import (
	"testing"
	"time"
)

func TestStandBIValidZeroAndMarkers(t *testing.T) {
	for _, tc := range []struct {
		channel string
		value   any
		want    string
	}{
		{"F_out", float64(0), "observed"}, {"Ia", float64(0), "observed"}, {"R_izol", float64(9999), "invalid_marker"}, {"F_out", float64(9999), "observed"}, {"Ia", nil, "null_value"},
	} {
		_, q := standBIValue(tc.channel, tc.value)
		if q != tc.want {
			t.Fatalf("%s %v: %s", tc.channel, tc.value, q)
		}
	}
}

func TestStandBIRegisteredQuarterHourGridDoesNotShrinkForGaps(t *testing.T) {
	epoch := time.Date(2026, 8, 10, 15, 45, 0, 0, time.UTC)
	cutoff := time.Date(2026, 11, 7, 15, 45, 0, 0, time.UTC)
	start := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	grid := standBIDayGrid(start, end, epoch, cutoff)
	if len(grid) != 90 || grid["2026-08-10"] != 9 || grid["2026-11-06"] != 24 || grid["2026-11-07"] != 510 {
		t.Fatalf("registered grid: first=%d regular=%d final=%d", grid["2026-08-10"], grid["2026-11-06"], grid["2026-11-07"])
	}
}
