package service

import (
	"math"
	"testing"
)

func TestAnalyticsHistogramUsesFullInput(t *testing.T) {
	values := make([]float64, 1000)
	for i := range values {
		values[i] = float64(i)
	}
	bins, e := BuildHistogram(values, 20)
	if e != nil {
		t.Fatal(e)
	}
	var count int64
	for _, b := range bins {
		count += b.Count
	}
	if count != 1000 || len(bins) != 20 || bins[0].Lower != 0 || bins[19].Upper != 999 {
		t.Fatal(bins, count)
	}
}
func TestAnalyticsHistogramEmptyConstantAndNulls(t *testing.T) {
	bins, e := BuildHistogram(nil, 20)
	if e != nil || len(bins) != 0 {
		t.Fatal(bins, e)
	}
	bins, e = BuildHistogram([]float64{0, 0, 0}, 20)
	if e != nil || len(bins) != 1 || bins[0].Count != 3 || !bins[0].Degenerate {
		t.Fatal(bins, e)
	}
	for _, v := range []float64{math.NaN(), math.Inf(1)} {
		if _, e = BuildHistogram([]float64{v}, 20); e == nil {
			t.Fatal("nonfinite accepted")
		}
	}
	if _, e = BuildHistogram([]float64{1, 2}, 1); e == nil {
		t.Fatal("invalid bin count")
	}
}
