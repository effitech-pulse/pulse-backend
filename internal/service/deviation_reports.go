package service

import (
	"context"
	"errors"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type DeviationStore interface {
	DeviationCatalog(context.Context, domain.OperatingPolicy) ([]domain.DeviationPair, error)
	ReadDeviationReport(context.Context, domain.OperatingPolicy, domain.DeviationQuery, []domain.OperatingWell) (domain.DeviationReport, error)
}

func (s *OperatingReports) DeviationCatalog(ctx context.Context) ([]domain.DeviationPair, error) {
	if e := operatingServiceAuthority(ctx, ""); e != nil {
		return nil, e
	}
	store, ok := s.store.(DeviationStore)
	if !ok {
		return nil, domain.OperatingError(domain.Unavailable, "report_unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return store.DeviationCatalog(ctx, s.policy())
}
func (s *OperatingReports) Deviations(ctx context.Context, req domain.DeviationReportRequest) (domain.DeviationReport, error) {
	return s.deviations(ctx, req, true)
}
func (s *OperatingReports) deviations(ctx context.Context, req domain.DeviationReportRequest, paginate bool) (domain.DeviationReport, error) {
	var out domain.DeviationReport
	if e := operatingServiceAuthority(ctx, "operating_reports.read"); e != nil {
		return out, e
	}
	q := req.DeviationQuery
	if q.AsOf.IsZero() || q.AsOf.After(s.opts.Now().Add(time.Minute)) || q.PairID == "" || q.Threshold < 0 || (q.Direction != "above" && q.Direction != "below") || (q.Mode != "absolute" && q.Mode != "percent") || (q.View != "all" && q.View != "deviations" && q.View != "checks") || (q.Sort != "" && q.Sort != "difference_desc") || len(req.Cursor) > 4096 {
		return out, domain.OperatingError(domain.Invalid, "validation_error")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	asOf := domain.OperatingTime{Time: q.AsOf}
	normalized, e := domain.NormalizeOperatingQuery(domain.OperatingQuery{Mode: "current", AsOf: &asOf, Selection: q.Selection}, s.opts.Now())
	if e != nil {
		return out, e
	}
	q.Selection = normalized.Selection
	source, e := s.source(ctx)
	if e != nil {
		return out, e
	}
	snapshot, e := s.store.ReadOperatingSnapshot(ctx, s.policy(), normalized)
	if e != nil {
		return out, e
	}
	snapshot.Guard.ServiceSource = source
	store, ok := s.store.(DeviationStore)
	if !ok {
		return out, domain.OperatingError(domain.Unavailable, "report_unavailable")
	}
	out, e = store.ReadDeviationReport(ctx, s.policy(), q, snapshot.Wells)
	if e != nil {
		return out, operatingServiceError(e)
	}
	if s.deviationEnricher != nil {
		enriched, enrichErr := s.deviationEnricher(ctx, q, out.Items)
		var uaErr *domain.UAError
		switch {
		case enrichErr == nil:
			out.Items = enriched
		case q.View != "checks" && errors.As(enrichErr, &uaErr) && uaErr.Kind == domain.Forbidden && (uaErr.Detail == "feature_off" || uaErr.Detail == "notice_required"):
			// Operational data remains visible under its own checked permissions.
		default:
			return domain.DeviationReport{}, enrichErr
		}
	} else if q.View == "checks" {
		return domain.DeviationReport{}, domain.OperatingError(domain.Unavailable, "results_unavailable")
	}
	projections := make([]struct {
		WellID  domain.PassportID
		Results *domain.DeviationRowResults
	}, len(out.Items))
	for n, row := range out.Items {
		projections[n].WellID = row.WellID
		projections[n].Results = row.Results
	}
	out.ViewID = "sha256:" + operatingHash(struct {
		SourceView string
		Projection any
	}{out.ViewID, projections})
	for n := range out.Items {
		if out.Items[n].Context != nil {
			out.Items[n].Context.ViewID = out.ViewID
		}
	}
	if req.ExpectedViewID != "" && req.ExpectedViewID != out.ViewID {
		return domain.DeviationReport{}, domain.OperatingError(domain.Duplicate, "report_changed")
	}
	if paginate {
		out.Items, out.NextCursor, e = operatingPage(out.Items, out.ViewID, req.PageSize, req.Cursor)
		if e != nil {
			return domain.DeviationReport{}, e
		}
	}
	if paginate {
		issuer, ok := s.store.(interface {
			IssueDeviationTokens(context.Context, domain.OperatingPolicy, []domain.DeviationRow) error
		})
		if !ok {
			return domain.DeviationReport{}, domain.OperatingError(domain.Unavailable, "report_unavailable")
		}
		if e = issuer.IssueDeviationTokens(ctx, s.policy(), out.Items); e != nil {
			return domain.DeviationReport{}, e
		}
	}
	permissions := []domain.Permission{"operating_reports.read", "telemetry.read", "integrations.read"}
	if !paginate {
		permissions = append(permissions, "operating_reports.export")
	}
	if e = s.finalGuard(ctx, snapshot.Guard, permissions...); e != nil {
		return domain.DeviationReport{}, e
	}
	return out, nil
}
func (s *OperatingReports) SaveDeviationPair(ctx context.Context, p domain.DeviationPair) (domain.DeviationPair, error) {
	if e := requireFullApplicationScope(ctx, "integrations.update"); e != nil {
		return p, e
	}
	store, ok := s.store.(interface {
		SaveDeviationPair(context.Context, domain.DeviationPair) (domain.DeviationPair, error)
	})
	if !ok {
		return p, domain.OperatingError(domain.Unavailable, "report_unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return store.SaveDeviationPair(ctx, p)
}

// DeviationReportEnricher пересекает текущую UA ACL и добавляет результаты до пагинации.
type DeviationReportEnricher func(context.Context, domain.DeviationQuery, []domain.DeviationRow) ([]domain.DeviationRow, error)

func (s *OperatingReports) WithDeviationResults(enrich DeviationReportEnricher) *OperatingReports {
	s.deviationEnricher = enrich
	return s
}

func (s *OperatingReports) ExportDeviations(ctx context.Context, req domain.DeviationReportRequest) (domain.DeviationReport, error) {
	if e := operatingServiceAuthority(ctx, "operating_reports.export"); e != nil {
		return domain.DeviationReport{}, e
	}
	if req.ExpectedViewID == "" || req.Cursor != "" || req.PageSize != 0 {
		return domain.DeviationReport{}, domain.OperatingError(domain.Invalid, "validation_error")
	}
	out, e := s.deviations(ctx, req, false)
	if e != nil {
		return out, e
	}
	if e = operatingServiceAuthority(ctx, "operating_reports.export"); e != nil {
		return domain.DeviationReport{}, e
	}
	return out, nil
}
