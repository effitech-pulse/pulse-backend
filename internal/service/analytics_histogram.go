package service

import (
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"math"
)

// BuildHistogram uses the complete finite input, preserving real zero values.
func BuildHistogram(values []float64, binCount int) ([]domain.AnalyticsHistogramBin, error) {
	if binCount < 2 || binCount > 100 {
		return nil, analyticsInvalid("histogram bins")
	}
	bins := []domain.AnalyticsHistogramBin{}
	if len(values) == 0 {
		return bins, nil
	}
	lo, hi := values[0], values[0]
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, analyticsInvalid("histogram finite input")
		}
		lo = math.Min(lo, v)
		hi = math.Max(hi, v)
	}
	if lo == hi {
		return []domain.AnalyticsHistogramBin{{Lower: lo, Upper: hi, Count: int64(len(values)), Degenerate: true}}, nil
	}
	width := (hi - lo) / float64(binCount)
	if math.IsInf(width, 0) || width == 0 {
		return nil, analyticsInvalid("histogram range")
	}
	bins = make([]domain.AnalyticsHistogramBin, binCount)
	for i := range bins {
		bins[i].Lower = lo + float64(i)*width
		bins[i].Upper = lo + float64(i+1)*width
	}
	bins[binCount-1].Upper = hi
	for _, v := range values {
		i := min(int((v-lo)/width), binCount-1)
		bins[i].Count++
	}
	return bins, nil
}
