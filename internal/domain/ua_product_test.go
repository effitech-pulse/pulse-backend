package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func uaProductSet(ids ...int) UAContributorBitset {
	var out UAContributorBitset
	for _, id := range ids {
		out[id/64] |= uint64(1) << uint(id%64)
	}
	return out
}
func uaProductRaw(count int64, ids ...int) UAProductCell {
	return UAProductCell{Raw: UAProductRawCell{Count: count, Contributors: uaProductSet(ids...)}}
}

// Repeated authors appear in each older band, making event differences safe.
// Distinct eligibility/active are unchanged, making their window differences unsafe.
func uaProductValidFamily() UAProductFamily {
	var f UAProductFamily
	f.AsOf = time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	f.SubjectCount = 5
	for w, days := range []int{7, 28, 90} {
		win := &f.Windows[w]
		win.Days = days
		win.Coverage.Complete = true
		win.Eligible = uaProductRaw(5, 0, 1, 2, 3, 4)
		win.Active = uaProductRaw(5, 0, 1, 2, 3, 4)
		for i, feature := range UAFeatures() {
			row := &win.Features[i]
			row.Feature = feature
			row.Availability = "available"
			row.Coverage.Complete = true
			row.Eligible = uaProductRaw(5, 0, 1, 2, 3, 4)
			row.ActiveUsers = uaProductRaw(5, 0, 1, 2, 3, 4)
			row.UseCount = uaProductRaw(int64(10+5*w), 0, 1, 2, 3, 4)
			f.TimeBands[i].UseCount = UAContributorBands{uaProductSet(0, 1, 2, 3, 4), uaProductSet(0, 1, 2, 3, 4)}
		}
	}
	return f
}
func assertUAProductMetric(t *testing.T, got UAProductMetric, state UAProductMetricState, value string, reason UAProductSuppressionReason) {
	t.Helper()
	if got.State != state || got.Reason != reason {
		t.Fatalf("metric %+v want %s/%s", got, state, reason)
	}
	if state == UAProductExact {
		if got.Value == nil || *got.Value != value {
			t.Fatalf("value %+v want %s", got, value)
		}
	} else if got.Value != nil {
		t.Fatalf("hidden count exposed: %s", *got.Value)
	}
}
func TestUAProductThresholdAndPriority(t *testing.T) {
	f := uaProductValidFamily()
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	}
	got := SuppressUAProduct(f)
	if !got.Ready {
		t.Fatal("valid family not ready")
	}
	middle := got.Windows[1].Features[0]
	if middle.State != "measured" || !middle.ShowOutcomes || middle.UseShare == nil || *middle.UseShare != 1 {
		t.Fatalf("measured: %+v", middle)
	}
	assertUAProductMetric(t, middle.Eligible.Metric, UAProductExact, "5", "")
	assertUAProductMetric(t, middle.ActiveUsers.Metric, UAProductExact, "5", "")
	assertUAProductMetric(t, middle.UseCount.Metric, UAProductExact, "15", "")
	assertUAProductMetric(t, middle.Outcomes.Error.Metric, UAProductSuppressed, "", UAProductSmallCell)
	assertUAProductMetric(t, got.Windows[0].Features[0].ActiveUsers.Metric, UAProductSuppressed, "", UAProductComplementary)
	assertUAProductMetric(t, got.Windows[2].Features[0].ActiveUsers.Metric, UAProductSuppressed, "", UAProductComplementary)
	if got.Windows[0].Features[0].State != "measured" || got.Windows[0].Features[0].UseShare != nil {
		t.Fatal("complementary suppression changed measured state or exposed share")
	}
}

func uaProductAssertAllHidden(t *testing.T, f UAProductFamily) {
	t.Helper()
	var visit func(reflect.Value)
	cellType := reflect.TypeOf(UAProductCell{})
	visit = func(v reflect.Value) {
		if v.Type() == cellType {
			cell := v.Interface().(UAProductCell)
			assertUAProductMetric(t, cell.Metric, UAProductInsufficient, "", "")
			return
		}
		switch v.Kind() {
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if v.Type().Field(i).IsExported() {
					visit(v.Field(i))
				}
			}
		case reflect.Array:
			for i := 0; i < v.Len(); i++ {
				visit(v.Index(i))
			}
		}
	}
	visit(reflect.ValueOf(f.Windows))
	for _, win := range f.Windows {
		if win.Coverage.Complete {
			t.Fatal("invalid complete window")
		}
		for _, row := range win.Features {
			if row.Coverage.Complete || row.UseShare != nil || row.ShowOutcomes || row.State != "insufficient" {
				t.Fatal("invalid family exposed feature state")
			}
		}
	}
}

func TestUAProductValidationFailClosed(t *testing.T) {
	cases := map[string]func(*UAProductFamily){
		"population101": func(f *UAProductFamily) { f.SubjectCount = 101 },
		"bit100": func(f *UAProductFamily) {
			f.SubjectCount = 100
			f.Windows[2].Features[0].Outcomes.Error = uaProductRaw(1, 100)
		},
		"bitoutsidepopulation":  func(f *UAProductFamily) { f.Windows[2].Features[0].Outcomes.Error = uaProductRaw(1, 5) },
		"bandoutsidepopulation": func(f *UAProductFamily) { f.TimeBands[0].Outcomes.Error[1] = uaProductSet(5) },
		"negative":              func(f *UAProductFamily) { f.Windows[0].Features[0].UseCount.Raw.Count = -1 },
		"countbelowauthors":     func(f *UAProductFamily) { f.Windows[0].Features[0].UseCount.Raw.Count = 4 },
		"distinctcount":         func(f *UAProductFamily) { f.Windows[1].Features[0].Eligible.Raw.Count = 6 },
		"zeroauthorsnotempty":   func(f *UAProductFamily) { f.Windows[0].Features[0].Outcomes.Error = uaProductRaw(0, 0) },
		"countnotnested":        func(f *UAProductFamily) { f.Windows[1].Features[0].UseCount.Raw.Count = 9 },
		"missingband": func(f *UAProductFamily) {
			f.SubjectCount = 6
			f.Windows[1].Features[0].Outcomes.Error = uaProductRaw(1, 5)
			f.Windows[2].Features[0].Outcomes.Error = uaProductRaw(1, 5)
		},
		"bandcount":               func(f *UAProductFamily) { f.Windows[1].Features[0].UseCount.Raw.Count = 14 },
		"bandzeroCountDifference": func(f *UAProductFamily) { f.Windows[1].Features[0].UseCount.Raw.Count = 10 },
		"globalunion": func(f *UAProductFamily) {
			f.SubjectCount = 6
			f.Windows[2].Eligible = uaProductRaw(6, 0, 1, 2, 3, 4, 5)
		},
		"globalcount": func(f *UAProductFamily) { f.Windows[0].Eligible.Raw.Count = 6 },
		"activenoteligible": func(f *UAProductFamily) {
			f.SubjectCount = 6
			f.Windows[2].Features[0].ActiveUsers = uaProductRaw(6, 0, 1, 2, 3, 4, 5)
		},
		"usedifferentactive": func(f *UAProductFamily) {
			f.Windows[0].Features[0].UseCount.Raw.Contributors = uaProductSet(0, 1, 2, 3)
		},
		"featureorder":   func(f *UAProductFamily) { f.Windows[0].Features[0].Feature = "well_card" },
		"daysorder":      func(f *UAProductFamily) { f.Windows[1].Days = 7 },
		"nonmidnight":    func(f *UAProductFamily) { f.AsOf = f.AsOf.Add(time.Nanosecond) },
		"nonUTC":         func(f *UAProductFamily) { f.AsOf = time.Date(2026, 11, 4, 0, 0, 0, 0, time.FixedZone("east", 10800)) },
		"availability":   func(f *UAProductFamily) { f.Windows[0].Features[0].Availability = "unknown" },
		"coveragereason": func(f *UAProductFamily) { f.Windows[0].Coverage.Reasons = []string{"invented"} },
		"completegap":    func(f *UAProductFamily) { f.Windows[1].Features[0].Coverage.Reasons = []string{"collector_gap"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := uaProductValidFamily()
			mutate(&f)
			err := ValidateUAProductFamily(f)
			if err == nil {
				t.Fatal("malformed family validated")
			}
			var failure *UAError
			if !errors.As(err, &failure) || failure.Kind != Unavailable || failure.Detail != "ua_unavailable" {
				t.Fatalf("internal family must fail503 safely: %v", err)
			}
			f.Ready = true // input output flags cannot bypass validation
			got := SuppressUAProduct(f)
			if got.Ready {
				t.Fatal("invalid family ready")
			}
			uaProductAssertAllHidden(t, got)
		})
	}
}

func uaProductConfigureFeatureActivity(f *UAProductFamily, index, eligible, active int) {
	ids := make([]int, eligible)
	for i := range ids {
		ids[i] = i
	}
	authors := ids[:active]
	for wi := range f.Windows {
		row := &f.Windows[wi].Features[index]
		row.Eligible = uaProductRaw(int64(eligible), ids...)
		row.ActiveUsers = uaProductRaw(int64(active), authors...)
		row.UseCount = uaProductRaw(int64(active*(wi+1)), authors...)
	}
	f.TimeBands[index].UseCount = UAContributorBands{uaProductSet(authors...), uaProductSet(authors...)}
	// Other seven features retain all five authors, hence global unions remain5.
}

func TestUAProductKThresholdsAndIndependentFeedback(t *testing.T) {
	for _, tc := range []struct {
		name             string
		eligible, active int
		state            string
	}{{"zero", 5, 0, "low_use"}, {"four", 5, 4, "low_use"}, {"five", 5, 5, "measured"}, {"eligiblefour", 4, 4, "insufficient"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := uaProductValidFamily()
			uaProductConfigureFeatureActivity(&f, 0, tc.eligible, tc.active)
			for wi := range f.Windows {
				row := &f.Windows[wi].Features[0]
				row.Feedback.Missing = uaProductRaw(int64(5*(wi+1)), 0, 1, 2, 3, 4)
				row.Outcomes.Committed = uaProductRaw(int64(5*(wi+1)), 0, 1, 2, 3, 4)
				row.Outcomes.Error = uaProductRaw(int64(wi+1), 0)
			}
			f.TimeBands[0].Feedback.Missing = UAContributorBands{uaProductSet(0, 1, 2, 3, 4), uaProductSet(0, 1, 2, 3, 4)}
			f.TimeBands[0].Outcomes.Committed = UAContributorBands{uaProductSet(0, 1, 2, 3, 4), uaProductSet(0, 1, 2, 3, 4)}
			f.TimeBands[0].Outcomes.Error = UAContributorBands{uaProductSet(0), uaProductSet(0)}
			if err := ValidateUAProductFamily(f); err != nil {
				t.Fatal(err)
			}
			got := SuppressUAProduct(f).Windows[1].Features[0]
			if got.State != tc.state {
				t.Fatalf("state %s want %s", got.State, tc.state)
			}
			if tc.state == "insufficient" {
				assertUAProductMetric(t, got.Eligible.Metric, UAProductInsufficient, "", "")
				assertUAProductMetric(t, got.Feedback.Missing.Metric, UAProductInsufficient, "", "")
			} else {
				assertUAProductMetric(t, got.Feedback.Missing.Metric, UAProductExact, "10", "")
				assertUAProductMetric(t, got.Outcomes.Error.Metric, UAProductSuppressed, "", UAProductSmallCell)
			}
			if tc.state == "low_use" {
				assertUAProductMetric(t, got.ActiveUsers.Metric, UAProductSuppressed, "", UAProductSmallCell)
				assertUAProductMetric(t, got.UseCount.Metric, UAProductSuppressed, "", UAProductSmallCell)
				assertUAProductMetric(t, got.Outcomes.Committed.Metric, UAProductSuppressed, "", UAProductSmallCell)
			} else if tc.state == "measured" {
				assertUAProductMetric(t, got.Outcomes.Committed.Metric, UAProductExact, "10", "")
			}
			if tc.state != "measured" && (got.UseShare != nil || got.ShowOutcomes) {
				t.Fatal("hidden feature exposed share/outcomes")
			}
		})
	}
}

func TestUASuppressionEventRepeatBandFourVsFive(t *testing.T) {
	for _, tc := range []struct {
		name   string
		middle int64
		band   UAContributorBitset
		want   UAProductMetricState
		reason UAProductSuppressionReason
	}{
		{"four repeat authors", 14, uaProductSet(0, 1, 2, 3), UAProductSuppressed, UAProductComplementary},
		{"five repeat authors", 15, uaProductSet(0, 1, 2, 3, 4), UAProductExact, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := uaProductValidFamily()
			f.Windows[1].Features[0].UseCount.Raw.Count = tc.middle
			f.Windows[2].Features[0].UseCount.Raw.Count = tc.middle + 5
			f.TimeBands[0].UseCount[0] = tc.band
			if err := ValidateUAProductFamily(f); err != nil {
				t.Fatal(err)
			}
			got := SuppressUAProduct(f)
			assertUAProductMetric(t, got.Windows[0].Features[0].UseCount.Metric, tc.want, "10", tc.reason)
			assertUAProductMetric(t, got.Windows[1].Features[0].UseCount.Metric, UAProductExact, fmt.Sprint(tc.middle), "")
		})
	}
}

func TestUASuppressionOuterBandUnionCountsRepeatedActorOnce(t *testing.T) {
	for _, tc := range []struct {
		name   string
		last   UAContributorBitset
		state  UAProductMetricState
		reason UAProductSuppressionReason
	}{
		{"union five", uaProductSet(2, 3, 4), UAProductExact, ""},
		{"union four despite six memberships", uaProductSet(1, 2, 3), UAProductSuppressed, UAProductComplementary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := uaProductValidFamily()
			f.Windows[1].Coverage.Complete = false
			f.Windows[1].Features[0].UseCount.Raw.Count = 13
			f.Windows[2].Features[0].UseCount.Raw.Count = 16
			f.TimeBands[0].UseCount = UAContributorBands{uaProductSet(0, 1, 2), tc.last}
			if err := ValidateUAProductFamily(f); err != nil {
				t.Fatal(err)
			}
			got := SuppressUAProduct(f)
			assertUAProductMetric(t, got.Windows[0].Features[0].UseCount.Metric, UAProductExact, "10", "")
			assertUAProductMetric(t, got.Windows[2].Features[0].UseCount.Metric, tc.state, "16", tc.reason)
		})
	}
}

func TestUASuppressionDistinctContributorDifference(t *testing.T) {
	for _, tc := range []struct {
		outer  int
		state  UAProductMetricState
		reason UAProductSuppressionReason
	}{
		{9, UAProductSuppressed, UAProductComplementary}, {10, UAProductExact, ""},
	} {
		t.Run(fmt.Sprint(tc.outer), func(t *testing.T) {
			f := uaProductValidFamily()
			f.SubjectCount = 10
			ids := make([]int, tc.outer)
			for i := range ids {
				ids[i] = i
			}
			for wi := 1; wi < 3; wi++ {
				f.Windows[wi].Features[0].Eligible = uaProductRaw(int64(tc.outer), ids...)
				f.Windows[wi].Eligible = uaProductRaw(int64(tc.outer), ids...)
			}
			if err := ValidateUAProductFamily(f); err != nil {
				t.Fatal(err)
			}
			got := SuppressUAProduct(f)
			assertUAProductMetric(t, got.Windows[0].Features[0].Eligible.Metric, tc.state, "5", tc.reason)
			assertUAProductMetric(t, got.Windows[1].Features[0].Eligible.Metric, UAProductExact, fmt.Sprint(tc.outer), "")
		})
	}
}

func TestUASuppressionGlobalUnionRelations(t *testing.T) {
	f := uaProductValidFamily()
	uaProductConfigureFeatureActivity(&f, 0, 5, 4)
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	} // union5, never sum39/40
	got := SuppressUAProduct(f)
	assertUAProductMetric(t, got.Windows[1].Eligible.Metric, UAProductExact, "5", "")
	assertUAProductMetric(t, got.Windows[1].Active.Metric, UAProductSuppressed, "", UAProductComplementary)
	assertUAProductMetric(t, got.Windows[1].Features[0].ActiveUsers.Metric, UAProductSuppressed, "", UAProductSmallCell)
	if got.Windows[1].Features[0].UseShare != nil {
		t.Fatal("share revealed hidden numerator")
	}
	f.Windows[1].Features[0].Coverage.Complete = false
	got = SuppressUAProduct(f)
	assertUAProductMetric(t, got.Windows[1].Eligible.Metric, UAProductSuppressed, "", UAProductComplementary)
	assertUAProductMetric(t, got.Windows[1].Features[0].Eligible.Metric, UAProductInsufficient, "", "")
}

func TestUAProductCoverageAndHistoricalUnavailable(t *testing.T) {
	f := uaProductValidFamily()
	f.Windows[0].Coverage.Complete = false
	f.Windows[0].Coverage.Reasons = []string{"gate_gap"}
	f.Windows[1].Features[0].Availability = "unavailable"
	f.Windows[1].Coverage.RevisedAfterErasure = true
	f.Windows[1].Coverage.Reasons = []string{"erasure_revision"}
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	}
	got := SuppressUAProduct(f)
	for _, row := range got.Windows[0].Features {
		if row.State != "insufficient" || row.UseShare != nil || row.ShowOutcomes || row.Coverage.Complete {
			t.Fatal("incomplete window not propagated")
		}
		assertUAProductMetric(t, row.UseCount.Metric, UAProductInsufficient, "", "")
	}
	assertUAProductMetric(t, got.Windows[0].Eligible.Metric, UAProductInsufficient, "", "")
	if got.Windows[1].Features[0].Availability != "unavailable" || got.Windows[1].Features[0].State != "measured" || !got.Windows[1].Coverage.Complete {
		t.Fatal("current availability/erasure overrode retained history")
	}
	assertUAProductMetric(t, got.Windows[1].Features[0].Eligible.Metric, UAProductExact, "5", "")
}

func TestUAProductEveryOutcomeAndFeedbackUsesOwnAuthors(t *testing.T) {
	f := uaProductValidFamily()
	for wi := range f.Windows {
		for fi := range f.Windows[wi].Features {
			row := &f.Windows[wi].Features[fi]
			for _, group := range []struct {
				cells any
				bands any
			}{{&row.Outcomes, &f.TimeBands[fi].Outcomes}, {&row.Feedback, &f.TimeBands[fi].Feedback}} {
				cells, bands := reflect.ValueOf(group.cells).Elem(), reflect.ValueOf(group.bands).Elem()
				for ci := 0; ci < cells.NumField(); ci++ {
					cells.Field(ci).Set(reflect.ValueOf(uaProductRaw(int64(5*(wi+1)), 0, 1, 2, 3, 4)))
					bands.FieldByName(cells.Type().Field(ci).Name).Set(reflect.ValueOf(UAContributorBands{uaProductSet(0, 1, 2, 3, 4), uaProductSet(0, 1, 2, 3, 4)}))
				}
			}
		}
	}
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	}
	got := SuppressUAProduct(f)
	for _, win := range got.Windows {
		for _, row := range win.Features {
			for _, group := range []any{row.Outcomes, row.Feedback} {
				v := reflect.ValueOf(group)
				for ci := 0; ci < v.NumField(); ci++ {
					cell := v.Field(ci).Interface().(UAProductCell)
					assertUAProductMetric(t, cell.Metric, UAProductExact, fmt.Sprint(5*(map[int]int{7: 1, 28: 2, 90: 3}[win.Days])), "")
				}
			}
		}
	}
}

func TestUAProductPopulationBoundsAndRecordedAuthors(t *testing.T) {
	f := uaProductValidFamily()
	f.SubjectCount = 100
	for wi := range f.Windows {
		f.Windows[wi].Features[0].Outcomes.Unknown = uaProductRaw(int64(5*(wi+1)), 0, 1, 2, 64, 99)
	}
	f.TimeBands[0].Outcomes.Unknown = UAContributorBands{uaProductSet(0, 1, 2, 64, 99), uaProductSet(0, 1, 2, 64, 99)}
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	}
	assertUAProductMetric(t, SuppressUAProduct(f).Windows[1].Features[0].Outcomes.Unknown.Metric, UAProductExact, "10", "")
	// No represented subjects, but positive unattributable events, is allowed.
	empty := uaProductValidFamily()
	empty.SubjectCount = 0
	empty.TimeBands = [8]UAProductFeatureBands{}
	for wi := range empty.Windows {
		win := &empty.Windows[wi]
		win.Eligible = UAProductCell{}
		win.Active = UAProductCell{}
		for fi := range win.Features {
			row := &win.Features[fi]
			row.Eligible = UAProductCell{}
			row.ActiveUsers = UAProductCell{}
			row.UseCount = UAProductCell{}
			row.Outcomes.Error = uaProductRaw(math.MaxInt64)
		}
	}
	if err := ValidateUAProductFamily(empty); err != nil {
		t.Fatal(err)
	}
	got := SuppressUAProduct(empty)
	if !got.Ready || got.Windows[1].Features[0].State != "insufficient" {
		t.Fatal("empty universe rejected")
	}
}

func TestUAProductInt64CountsAndUnattributableEvents(t *testing.T) {
	f := uaProductValidFamily()
	f.Windows[0].Features[0].UseCount.Raw.Count = math.MaxInt64 - 5
	f.Windows[1].Features[0].UseCount.Raw.Count = math.MaxInt64
	f.Windows[2].Features[0].UseCount.Raw.Count = math.MaxInt64
	f.TimeBands[0].UseCount[1] = UAContributorBitset{}
	for wi := range f.Windows {
		f.Windows[wi].Features[0].Outcomes.Error = uaProductRaw(math.MaxInt64)
	}
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	}
	got := SuppressUAProduct(f)
	assertUAProductMetric(t, got.Windows[1].Features[0].UseCount.Metric, UAProductExact, "9223372036854775807", "")
	assertUAProductMetric(t, got.Windows[1].Features[0].Outcomes.Error.Metric, UAProductSuppressed, "", UAProductSmallCell)
}

func TestUAProductPurityCopiesIdempotenceAndSerialization(t *testing.T) {
	f := uaProductValidFamily()
	started := f.AsOf.Add(-90 * 24 * time.Hour)
	reasons := []string{"erasure_revision"}
	staleValue := "untrusted_previous_output"
	staleShare := 0.123
	for wi := range f.Windows {
		win := &f.Windows[wi]
		win.Coverage.StartedAt = &started
		win.Coverage.Reasons = reasons
		for fi := range win.Features {
			row := &win.Features[fi]
			row.Coverage.StartedAt = &started
			row.Coverage.Reasons = reasons
			row.Eligible.Metric = UAProductMetric{State: UAProductExact, Value: &staleValue}
			row.UseShare = &staleShare
			row.State = "untrusted"
		}
	}
	before := f // pointer/slice values are additionally asserted against literals below
	got := SuppressUAProduct(f)
	if !reflect.DeepEqual(f, before) || staleValue != "untrusted_previous_output" || staleShare != 0.123 || reasons[0] != "erasure_revision" || !started.Equal(f.AsOf.Add(-90*24*time.Hour)) {
		t.Fatal("input mutated")
	}
	if again := SuppressUAProduct(got); !reflect.DeepEqual(again, got) {
		t.Fatal("suppression not idempotent")
	}
	// Neither 7 nor90 projections can change the deterministic28 projection.
	baseline := SuppressUAProduct(f).Windows[1]
	for _, wi := range []int{0, 2, 0, 2} {
		_ = SuppressUAProduct(f).Windows[wi]
		if !reflect.DeepEqual(SuppressUAProduct(f).Windows[1], baseline) {
			t.Fatal("query order changed28")
		}
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"Raw", "Contributors", "TimeBands", "SubjectCount", "Ready"} {
		if strings.Contains(string(raw), `"`+forbidden+`":`) {
			t.Fatalf("internal JSON key serialized: %s", forbidden)
		}
	}
	if strings.Contains(string(raw), "untrusted_previous_output") {
		t.Fatal("stale output value reused")
	}

	if !strings.Contains(string(raw), `"Value":null`) {
		t.Fatal("hidden numeric cells are not null")
	}
	*got.Windows[1].Features[0].Eligible.Metric.Value = "changed"
	*got.Windows[1].Features[0].UseShare = 0
	*got.Windows[1].Features[0].Coverage.StartedAt = time.Time{}
	got.Windows[1].Features[0].Coverage.Reasons[0] = "changed"
	if *f.Windows[1].Features[0].Eligible.Metric.Value != "untrusted_previous_output" || *f.Windows[1].Features[0].UseShare != 0.123 || f.Windows[1].Features[0].Coverage.StartedAt.IsZero() || f.Windows[1].Features[0].Coverage.Reasons[0] != "erasure_revision" {
		t.Fatal("output aliases input")
	}
	if got.Windows[1].Features[1].Coverage.StartedAt.IsZero() || got.Windows[1].Features[1].Coverage.Reasons[0] != "erasure_revision" {
		t.Fatal("output features alias each other")
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out := SuppressUAProduct(f)
			if !reflect.DeepEqual(out.Windows[1], baseline) {
				t.Error("parallel nondeterministic mask")
			}
			*out.Windows[1].Features[0].Eligible.Metric.Value = "local"
			out.Windows[1].Coverage.Reasons[0] = "local"
		}()
	}
	wg.Wait()
}

func TestUAProductAllGapReasonsAndErasureCompatibility(t *testing.T) {
	for _, reason := range []string{"not_collected", "gate_gap", "eligibility_gap", "collector_gap", "source_cutoff", "retention_shortened"} {
		f := uaProductValidFamily()
		f.Windows[0].Coverage.Reasons = []string{reason}
		if err := ValidateUAProductFamily(f); err == nil {
			t.Fatalf("complete gap %s accepted", reason)
		}
		f.Windows[0].Coverage.Complete = false
		if err := ValidateUAProductFamily(f); err != nil {
			t.Fatalf("incomplete %s rejected: %v", reason, err)
		}
	}
	f := uaProductValidFamily()
	f.Windows[0].Coverage.Reasons = []string{"erasure_revision"}
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	}
}

func TestUAProductShareNeedsBothExactCells(t *testing.T) {
	f := uaProductValidFamily()
	f.SubjectCount = 10
	for wi := range f.Windows {
		f.Windows[wi].Features[0].Eligible = uaProductRaw(10, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
		f.Windows[wi].Eligible = uaProductRaw(10, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
	}
	got := SuppressUAProduct(f)
	if got.Windows[1].Features[0].UseShare == nil || *got.Windows[1].Features[0].UseShare != 0.5 {
		t.Fatal("safe fractional share missing")
	}
	for wi := 1; wi < 3; wi++ {
		f.Windows[wi].Features[0].ActiveUsers = uaProductRaw(10, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
		f.Windows[wi].Features[0].UseCount.Raw.Contributors = uaProductSet(0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
		f.Windows[wi].Active = uaProductRaw(10, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9)
	}
	f.TimeBands[0].UseCount[0] = uaProductSet(5, 6, 7, 8, 9)
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	}
	got = SuppressUAProduct(f)
	assertUAProductMetric(t, got.Windows[0].Features[0].ActiveUsers.Metric, UAProductExact, "5", "")
	assertUAProductMetric(t, got.Windows[0].Features[0].Eligible.Metric, UAProductSuppressed, "", UAProductComplementary)
	if got.Windows[0].Features[0].UseShare != nil {
		t.Fatal("share exposed hidden denominator")
	}
}

func TestUAProductLowUseHidesAllOutcomeKinds(t *testing.T) {
	f := uaProductValidFamily()
	uaProductConfigureFeatureActivity(&f, 0, 5, 0)
	for wi := range f.Windows {
		cells := reflect.ValueOf(&f.Windows[wi].Features[0].Outcomes).Elem()
		bands := reflect.ValueOf(&f.TimeBands[0].Outcomes).Elem()
		for i := 0; i < cells.NumField(); i++ {
			cells.Field(i).Set(reflect.ValueOf(uaProductRaw(int64(5*(wi+1)), 0, 1, 2, 3, 4)))
			bands.Field(i).Set(reflect.ValueOf(UAContributorBands{uaProductSet(0, 1, 2, 3, 4), uaProductSet(0, 1, 2, 3, 4)}))
		}
	}
	if err := ValidateUAProductFamily(f); err != nil {
		t.Fatal(err)
	}
	got := SuppressUAProduct(f).Windows[1].Features[0]
	v := reflect.ValueOf(got.Outcomes)
	for i := 0; i < v.NumField(); i++ {
		assertUAProductMetric(t, v.Field(i).Interface().(UAProductCell).Metric, UAProductSuppressed, "", UAProductSmallCell)
	}
	if got.ShowOutcomes {
		t.Fatal("low_use outcomes visible")
	}
}
