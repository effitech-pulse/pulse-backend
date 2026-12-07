package service

import (
	"context"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type TeamReportStore interface {
	ReadTeamReport(context.Context, domain.UAScope, domain.TeamReportQuery) (domain.TeamReport, error)
	ReadTeamReportDetails(context.Context, domain.UAScope, domain.TeamReportQuery) (domain.TeamReportDetails, error)
}

func (s *UATasks) TeamReport(ctx context.Context, q domain.TeamReportQuery) (domain.TeamReport, error) {
	scope, e := s.scope(ctx)
	if e != nil {
		return domain.TeamReport{}, e
	}
	q, e = domain.NormalizeTeamReportQuery(q, scope.Now, false)
	if e != nil {
		return domain.TeamReport{}, e
	}
	store, ok := s.store.(TeamReportStore)
	if !ok {
		return domain.TeamReport{}, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return store.ReadTeamReport(ctx, scope, q)
}
func (s *UATasks) TeamReportDetails(ctx context.Context, q domain.TeamReportQuery) (domain.TeamReportDetails, error) {
	var out domain.TeamReportDetails
	var e error
	q.Limit, e = uaLimit(q.Limit)
	if e != nil {
		return out, e
	}
	raw := q.Cursor
	q.Cursor = ""
	q.AfterID = 0
	q.AfterKey = ""
	scope, cur, e := s.pageScope(ctx, "team-report", q, raw)
	if e != nil {
		return out, e
	}
	q, e = domain.NormalizeTeamReportQuery(q, scope.Now, true)
	if e != nil {
		return out, e
	}
	q.AfterKey = cur.Date
	store, ok := s.store.(TeamReportStore)
	if !ok {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	out, e = store.ReadTeamReportDetails(ctx, scope, q)
	if e != nil {
		return out, e
	}
	if out.AfterKey != "" {
		out.NextCursor, e = s.seal(cur, 1, out.AfterKey)
	}
	return out, e
}
