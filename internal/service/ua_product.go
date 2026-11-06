package service

import (
	"context"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *UAUsage) Product(ctx context.Context, days int) (domain.UAProductReport, error) {
	if days == 0 {
		days = 28
	}
	if days != 7 && days != 28 && days != 90 {
		return domain.UAProductReport{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if !s.access.policy.Approved {
		return domain.UAProductReport{}, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	scope, e := s.access.readScope(ctx)
	if e != nil {
		return domain.UAProductReport{}, e
	}
	now := scope.Now
	asOf := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	family, e := s.store.ReadUAProductFamily(ctx, scope, asOf)
	if e != nil {
		return domain.UAProductReport{}, e
	}
	if e = domain.ValidateUAProductFamily(family); e != nil {
		return domain.UAProductReport{}, e
	}
	return uaProductReport(domain.SuppressUAProduct(family), days, scope.PolicyVersion)
}
func uaProductCoverage(v domain.UAProductCoverage) domain.UACoverage {
	out := domain.UACoverage{Complete: v.Complete, RevisedAfterErasure: v.RevisedAfterErasure, Reasons: append([]string{}, v.Reasons...)}
	if v.StartedAt != nil {
		at := domain.UATimestamp(*v.StartedAt)
		out.StartedAt = &at
	}
	return out
}
func uaProductMetric(v domain.UAProductCell) domain.UAProductMetricView {
	return domain.UAProductMetricView{State: v.Metric.State, Value: v.Metric.Value, Reason: v.Metric.Reason}
}
func uaProductReport(f domain.UAProductFamily, days int, policy string) (domain.UAProductReport, error) {
	if !f.Ready {
		return domain.UAProductReport{}, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	idx := 0
	switch days {
	case 7:
	case 28:
		idx = 1
	case 90:
		idx = 2
	default:
		return domain.UAProductReport{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	w := f.Windows[idx]
	out := domain.UAProductReport{Window: domain.UAWindow{Days: days, From: domain.UATimestamp(f.AsOf.AddDate(0, 0, -days)), To: domain.UATimestamp(f.AsOf), AsOf: domain.UATimestamp(f.AsOf), Timezone: "UTC"}, Coverage: uaProductCoverage(w.Coverage), CatalogVersion: domain.UACatalogVersion, PolicyVersion: policy, CohortLabel: "Пилотная группа", Eligible: uaProductMetric(w.Eligible), Active: uaProductMetric(w.Active), Features: make([]domain.UAProductFeatureReport, 0, 8)}
	for _, v := range w.Features {
		item := domain.UAProductFeatureReport{Feature: v.Feature, Availability: v.Availability, State: v.State, Eligible: uaProductMetric(v.Eligible), ActiveUsers: uaProductMetric(v.ActiveUsers), UseCount: uaProductMetric(v.UseCount), UseShare: v.UseShare, FeedbackCounts: domain.UAProductFeedbackMetrics{Missing: uaProductMetric(v.Feedback.Missing), Difficult: uaProductMetric(v.Feedback.Difficult), Remove: uaProductMetric(v.Feedback.Remove)}}
		if v.ShowOutcomes {
			o := v.Outcomes
			item.Outcomes = &domain.UAProductOutcomeMetrics{DisplaySuccess: uaProductMetric(o.DisplaySuccess), ExportGenerated: uaProductMetric(o.ExportGenerated), PreviewReady: uaProductMetric(o.PreviewReady), Committed: uaProductMetric(o.Committed), NoOp: uaProductMetric(o.NoOp), Error: uaProductMetric(o.Error), Cancelled: uaProductMetric(o.Cancelled), Waiting: uaProductMetric(o.Waiting), Unknown: uaProductMetric(o.Unknown)}
		}
		out.Features = append(out.Features, item)
	}
	return out, nil
}
