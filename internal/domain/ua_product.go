package domain

import (
	"math/bits"
	"slices"
	"strconv"
	"time"
)

// Existing UAFeature/UAOutcomeKind переиспользуются.
// Индексы windows: 0=7,1=28,2=90; features — UAFeatures().
// Все types ниже internal domain, не HTTP DTO.
const UAProductThreshold = 5
const UAProductMaxSubjects = 100

type UAContributorBitset [2]uint64 // биты 0..99; не account IDs
// UAContributorBands: [0] — авторы событий в [as_of-28d,as_of-7d),
// [1] — в [as_of-90d,as_of-28d); повторные авторы входят в обе полосы.
type UAContributorBands [2]UAContributorBitset

type UAProductMetricState string

const (
	UAProductExact        UAProductMetricState = "exact"
	UAProductSuppressed   UAProductMetricState = "suppressed"
	UAProductInsufficient UAProductMetricState = "insufficient"
)

type UAProductSuppressionReason string

const (
	UAProductSmallCell     UAProductSuppressionReason = "small_cell"
	UAProductComplementary UAProductSuppressionReason = "complementary"
)

type UAProductMetric struct {
	State  UAProductMetricState
	Value  *string                    // canonical nonnegative signed-int64 decimal; nil unless exact
	Reason UAProductSuppressionReason // "" unless suppressed
}
type UAProductRawCell struct {
	Count        int64
	Contributors UAContributorBitset
}
type UAProductCell struct {
	Raw    UAProductRawCell `json:"-"`
	Metric UAProductMetric
}
type UAProductOutcomeCells struct {
	DisplaySuccess  UAProductCell // existing UADisplaySuccess
	ExportGenerated UAProductCell
	PreviewReady    UAProductCell
	Committed       UAProductCell
	NoOp            UAProductCell
	Error           UAProductCell
	Cancelled       UAProductCell
	Waiting         UAProductCell
	Unknown         UAProductCell
}
type UAProductFeedbackCells struct {
	Missing   UAProductCell
	Difficult UAProductCell
	Remove    UAProductCell
}
type UAProductOutcomeBands struct {
	DisplaySuccess  UAContributorBands
	ExportGenerated UAContributorBands
	PreviewReady    UAContributorBands
	Committed       UAContributorBands
	NoOp            UAContributorBands
	Error           UAContributorBands
	Cancelled       UAContributorBands
	Waiting         UAContributorBands
	Unknown         UAContributorBands
}
type UAProductFeedbackBands struct {
	Missing   UAContributorBands
	Difficult UAContributorBands
	Remove    UAContributorBands
}
type UAProductFeatureBands struct {
	UseCount UAContributorBands
	Outcomes UAProductOutcomeBands
	Feedback UAProductFeedbackBands
}
type UAProductCoverage struct {
	StartedAt           *time.Time
	Complete            bool
	RevisedAfterErasure bool
	Reasons             []string // ровно frozen API coverage reason enum
}
type UAProductFeatureCells struct {
	Feature      UAFeature
	Availability string            // available | unavailable; server metadata
	Coverage     UAProductCoverage // feature/window collection completeness
	State        string            // OUTPUT: measured | low_use | insufficient
	Eligible     UAProductCell     // distinct eligible subjects
	ActiveUsers  UAProductCell     // distinct eligible subjects с use
	UseCount     UAProductCell     // event count, uses family.TimeBands
	UseShare     *float64          // OUTPUT: active_users/eligible only when safe
	Outcomes     UAProductOutcomeCells
	ShowOutcomes bool // OUTPUT false => wire outcomes=null
	Feedback     UAProductFeedbackCells
}
type UAProductWindow struct {
	Days     int // 7,28,90 соответственно индексу
	Coverage UAProductCoverage
	Eligible UAProductCell // distinct union feature.Eligible contributors
	Active   UAProductCell // distinct union feature.ActiveUsers contributors
	Features [8]UAProductFeatureCells
}
type UAProductFamily struct {
	AsOf         time.Time // единый UTC midnight из одного RR
	SubjectCount uint8     `json:"-"` // размер общей ephemeral mapping: 0..100
	Windows      [3]UAProductWindow
	TimeBands    [8]UAProductFeatureBands `json:"-"`
	Ready        bool                     `json:"-"` // OUTPUT; input значение игнорируется
}

const uaProductCellsPerFeature = 15
const uaProductMetricFamilies = 8*uaProductCellsPerFeature + 2

func uaProductPopcount(s UAContributorBitset) int {
	return bits.OnesCount64(s[0]) + bits.OnesCount64(s[1])
}

func uaProductUnion(a, b UAContributorBitset) UAContributorBitset {
	return UAContributorBitset{a[0] | b[0], a[1] | b[1]}
}

func uaProductDifference(a, b UAContributorBitset) UAContributorBitset {
	return UAContributorBitset{a[0] &^ b[0], a[1] &^ b[1]}
}

func uaProductCells(f *UAProductFeatureCells) [uaProductCellsPerFeature]*UAProductCell {
	return [uaProductCellsPerFeature]*UAProductCell{&f.Eligible, &f.ActiveUsers, &f.UseCount,
		&f.Outcomes.DisplaySuccess, &f.Outcomes.ExportGenerated, &f.Outcomes.PreviewReady, &f.Outcomes.Committed, &f.Outcomes.NoOp, &f.Outcomes.Error, &f.Outcomes.Cancelled, &f.Outcomes.Waiting, &f.Outcomes.Unknown,
		&f.Feedback.Missing, &f.Feedback.Difficult, &f.Feedback.Remove}
}

func uaProductBands(b UAProductFeatureBands) [13]UAContributorBands {
	return [13]UAContributorBands{b.UseCount,
		b.Outcomes.DisplaySuccess, b.Outcomes.ExportGenerated, b.Outcomes.PreviewReady, b.Outcomes.Committed, b.Outcomes.NoOp, b.Outcomes.Error, b.Outcomes.Cancelled, b.Outcomes.Waiting, b.Outcomes.Unknown,
		b.Feedback.Missing, b.Feedback.Difficult, b.Feedback.Remove}
}

func uaProductCloneCoverage(c UAProductCoverage) UAProductCoverage {
	c.Reasons = slices.Clone(c.Reasons)
	if c.StartedAt != nil {
		v := *c.StartedAt
		c.StartedAt = &v
	}
	return c
}

func uaProductInitialMetric(c UAProductCell) UAProductMetric {
	if uaProductPopcount(c.Raw.Contributors) < UAProductThreshold {
		return UAProductMetric{State: UAProductSuppressed, Reason: UAProductSmallCell}
	}
	value := strconv.FormatInt(c.Raw.Count, 10)
	return UAProductMetric{State: UAProductExact, Value: &value}
}

func uaProductSuppressComplementary(c *UAProductCell) bool {
	if c.Metric.State != UAProductExact {
		return false
	}
	c.Metric = UAProductMetric{State: UAProductSuppressed, Reason: UAProductComplementary}
	return true
}

// ValidateUAProductFamily проверяет только согласованность закрытого RR input.
// Он не восстанавливает историю из текущей роли и не проверяет реальные SQL timestamps.
func ValidateUAProductFamily(family UAProductFamily) error {
	invalid := UAErrorf(Unavailable, "ua_unavailable")
	_, offset := family.AsOf.Zone()
	if offset != 0 || family.AsOf.Hour() != 0 || family.AsOf.Minute() != 0 || family.AsOf.Second() != 0 || family.AsOf.Nanosecond() != 0 || family.SubjectCount > UAProductMaxSubjects {
		return invalid
	}
	var allowed UAContributorBitset
	if family.SubjectCount >= 64 {
		allowed[0] = ^uint64(0)
		allowed[1] = (uint64(1) << uint(family.SubjectCount-64)) - 1
	} else {
		allowed[0] = (uint64(1) << uint(family.SubjectCount)) - 1
	}
	validBits := func(s UAContributorBitset) bool { return uaProductDifference(s, allowed) == (UAContributorBitset{}) }
	var refs [3][uaProductMetricFamilies]*UAProductCell
	features := UAFeatures()
	for wi, days := range [3]int{7, 28, 90} {
		win := &family.Windows[wi]
		if win.Days != days || !uaProductValidCoverage(win.Coverage) {
			return invalid
		}
		refs[wi][0] = &win.Eligible
		refs[wi][1] = &win.Active
		var eligible, active UAContributorBitset
		for fi := range win.Features {
			f := &win.Features[fi]
			if f.Feature != features[fi] || f.Availability != "available" && f.Availability != "unavailable" || !uaProductValidCoverage(f.Coverage) {
				return invalid
			}
			if uaProductDifference(f.ActiveUsers.Raw.Contributors, f.Eligible.Raw.Contributors) != (UAContributorBitset{}) || f.UseCount.Raw.Contributors != f.ActiveUsers.Raw.Contributors {
				return invalid
			}
			eligible = uaProductUnion(eligible, f.Eligible.Raw.Contributors)
			active = uaProductUnion(active, f.ActiveUsers.Raw.Contributors)
			for ci, c := range uaProductCells(f) {
				refs[wi][2+fi*uaProductCellsPerFeature+ci] = c
			}
		}
		if win.Eligible.Raw.Contributors != eligible || win.Active.Raw.Contributors != active || uaProductDifference(active, eligible) != (UAContributorBitset{}) {
			return invalid
		}
	}
	for mi := 0; mi < uaProductMetricFamilies; mi++ {
		distinct := mi < 2 || (mi-2)%uaProductCellsPerFeature < 2
		for wi := 0; wi < 3; wi++ {
			raw := refs[wi][mi].Raw
			authors := int64(uaProductPopcount(raw.Contributors))
			if raw.Count < 0 || authors > raw.Count || distinct && authors != raw.Count || !validBits(raw.Contributors) {
				return invalid
			}
			if wi > 0 {
				before := refs[wi-1][mi].Raw
				if raw.Count < before.Count || uaProductDifference(before.Contributors, raw.Contributors) != (UAContributorBitset{}) {
					return invalid
				}
			}
		}
		if !distinct {
			fi, ci := (mi-2)/uaProductCellsPerFeature, (mi-2)%uaProductCellsPerFeature
			bands := uaProductBands(family.TimeBands[fi])[ci-2]
			for bi, band := range bands {
				inner, outer := refs[bi][mi].Raw, refs[bi+1][mi].Raw
				if !validBits(band) || outer.Contributors != uaProductUnion(inner.Contributors, band) || outer.Count-inner.Count < int64(uaProductPopcount(band)) {
					return invalid
				}
			}
		}
	}
	return nil
}

func uaProductValidCoverage(c UAProductCoverage) bool {
	for _, reason := range c.Reasons {
		switch reason {
		case "erasure_revision":
		case "not_collected", "gate_gap", "eligibility_gap", "collector_gap", "source_cutoff", "retention_shortened":
			if c.Complete {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// SuppressUAProduct пересчитывает единую фиксированную family, без IO, текущих
// ролей, часов и состояния между вызовами. Raw и bands остаются только внутри domain.
func SuppressUAProduct(family UAProductFamily) UAProductFamily {
	valid := ValidateUAProductFamily(family) == nil
	family.Ready = valid
	var refs [3][uaProductMetricFamilies]*UAProductCell
	for wi := range family.Windows {
		win := &family.Windows[wi]
		win.Coverage = uaProductCloneCoverage(win.Coverage)
		if !valid {
			win.Coverage.Complete = false
		}
		refs[wi][0] = &win.Eligible
		refs[wi][1] = &win.Active
		for _, c := range refs[wi][:2] {
			c.Metric = uaProductInitialMetric(*c)
			if !win.Coverage.Complete {
				c.Metric = UAProductMetric{State: UAProductInsufficient}
			}
		}
		for fi := range win.Features {
			feature := &win.Features[fi]
			feature.Coverage = uaProductCloneCoverage(feature.Coverage)
			if !valid || !win.Coverage.Complete {
				feature.Coverage.Complete = false
			}
			feature.State = "measured"
			feature.UseShare = nil
			feature.ShowOutcomes = true
			insufficient := !feature.Coverage.Complete || feature.Eligible.Raw.Count < UAProductThreshold
			lowUse := uaProductPopcount(feature.ActiveUsers.Raw.Contributors) < UAProductThreshold
			if insufficient {
				feature.State = "insufficient"
				feature.ShowOutcomes = false
			} else if lowUse {
				feature.State = "low_use"
				feature.ShowOutcomes = false
			}
			for ci, c := range uaProductCells(feature) {
				refs[wi][2+fi*uaProductCellsPerFeature+ci] = c
				c.Metric = uaProductInitialMetric(*c)
				if insufficient {
					c.Metric = UAProductMetric{State: UAProductInsufficient}
				} else if lowUse && ci >= 1 && ci <= 11 {
					c.Metric = UAProductMetric{State: UAProductSuppressed, Reason: UAProductSmallCell}
				}
			}
		}
	}
	if !valid {
		return family
	}
	priority := [3]int{1, 0, 2} // preserve28, then7, then90
	for pass := 0; pass <= 3*uaProductMetricFamilies; pass++ {
		changed := false
		for mi := 0; mi < uaProductMetricFamilies; mi++ {
			for _, pair := range [3][2]int{{0, 1}, {1, 2}, {0, 2}} {
				inner, outer := pair[0], pair[1]
				a, b := refs[inner][mi], refs[outer][mi]
				if a.Metric.State != UAProductExact || b.Metric.State != UAProductExact {
					continue
				}
				difference := uaProductDifference(b.Raw.Contributors, a.Raw.Contributors)
				if mi >= 2 && (mi-2)%uaProductCellsPerFeature >= 2 {
					fi, ci := (mi-2)/uaProductCellsPerFeature, (mi-2)%uaProductCellsPerFeature
					bands := uaProductBands(family.TimeBands[fi])[ci-2]
					if inner == 0 && outer == 1 {
						difference = bands[0]
					} else if inner == 1 && outer == 2 {
						difference = bands[1]
					} else {
						difference = uaProductUnion(bands[0], bands[1])
					}
				}
				if uaProductPopcount(difference) < UAProductThreshold {
					victim := b
					if priority[inner] > priority[outer] {
						victim = a
					}
					changed = uaProductSuppressComplementary(victim) || changed
				}
			}
		}
		for wi := range family.Windows {
			for member := 0; member < 2; member++ {
				for fi := 0; fi < 8; fi++ {
					if refs[wi][2+fi*uaProductCellsPerFeature+member].Metric.State != UAProductExact {
						changed = uaProductSuppressComplementary(refs[wi][member]) || changed
						break
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	for wi := range family.Windows {
		for fi := range family.Windows[wi].Features {
			f := &family.Windows[wi].Features[fi]
			if f.Eligible.Metric.State == UAProductExact && f.ActiveUsers.Metric.State == UAProductExact && f.Eligible.Raw.Count > 0 {
				share := float64(f.ActiveUsers.Raw.Count) / float64(f.Eligible.Raw.Count)
				if share >= 0 && share <= 1 {
					f.UseShare = &share
				}
			}
		}
	}
	return family
}
