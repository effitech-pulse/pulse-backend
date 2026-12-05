package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type OperatingOptions = PassportOptions
type OperatingReports struct {
	deviationEnricher DeviationReportEnricher
	store             OperatingStore
	encoder           OperatingReportEncoder
	opts              OperatingOptions
}

func NewOperatingReports(store OperatingStore, encoder OperatingReportEncoder, opts OperatingOptions) (*OperatingReports, error) {
	if store == nil || encoder == nil || opts.AppScope != "research" && opts.AppScope != "cohort" || opts.AppScope == "cohort" && (opts.Scope == nil || opts.CohortVersion == "") {
		return nil, fmt.Errorf("operating reports require store/encoder/current scope")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &OperatingReports{store: store, encoder: encoder, opts: opts}, nil
}
func (s *OperatingReports) policy() domain.OperatingPolicy {
	return domain.OperatingPolicy{AppScope: s.opts.AppScope, CohortVersion: s.opts.CohortVersion}
}
func operatingServiceError(e error) error {
	if e == nil {
		return nil
	}
	var de *domain.Error
	if errors.As(e, &de) {
		if de.Kind == domain.Forbidden {
			var pe *domain.PassportError
			if !errors.As(e, &pe) {
				return domain.OperatingError(domain.Forbidden, "permission_required")
			}
		}
		return e
	}
	return &domain.Error{Kind: domain.Unavailable, Message: "report_unavailable", Cause: e}
}
func operatingServiceAuthority(ctx context.Context, permission domain.Permission) error {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || !p.Authenticated || p.AccountID == nil || *p.AccountID <= 0 || p.Mechanism != "session" || p.Authorization == nil {
		return domain.OperatingError(domain.Unauthorized, "personal_session_required")
	}
	if !domain.RBACEnforced(ctx) {
		return domain.OperatingError(domain.Forbidden, "operating_require_enforce")
	}
	if permission != "" && p.Authorization.Require(permission) != nil {
		return domain.OperatingError(domain.Forbidden, "permission_required")
	}
	return nil
}
func operatingHash(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (s *OperatingReports) source(ctx context.Context) (string, error) {
	if s.opts.Scope == nil {
		return s.opts.AppScope + ":" + s.opts.CohortVersion, nil
	}
	c, w, e := s.opts.Scope.Members(ctx)
	if e != nil {
		return "", e
	}
	if c.Version != s.opts.CohortVersion {
		return "", domain.OperatingError(domain.Duplicate, "source_changed")
	}
	slices.SortFunc(w, func(a, b domain.Well) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return operatingHash(struct {
		Version string
		Wells   []domain.Well
	}{c.Version, w}), nil
}
func (s *OperatingReports) finalGuard(ctx context.Context, g domain.OperatingGuard, permissions ...domain.Permission) error {
	source, e := s.source(ctx)
	if e != nil {
		return operatingServiceError(e)
	}
	if source != g.ServiceSource {
		return domain.OperatingError(domain.Duplicate, "source_changed")
	}
	return operatingServiceError(s.store.RevalidateOperatingGuard(ctx, s.policy(), g, permissions...))
}
func (s *OperatingReports) Capabilities(ctx context.Context) (domain.OperatingCapabilities, error) {
	if e := operatingServiceAuthority(ctx, ""); e != nil {
		return domain.OperatingCapabilities{}, e
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v, e := s.store.OperatingCapabilities(ctx, s.policy())
	return v, operatingServiceError(e)
}
func (s *OperatingReports) fullReport(ctx context.Context, req domain.OperatingReportRequest) (domain.OperatingReport, error) {
	var zero domain.OperatingReport
	if e := operatingServiceAuthority(ctx, "operating_reports.read"); e != nil {
		return zero, e
	}
	q, e := domain.NormalizeOperatingQuery(req.OperatingQuery, s.opts.Now())
	if e != nil {
		return zero, e
	}
	if req.PageNumber != nil && (*req.PageNumber < 1 || req.Cursor != "") {
		return zero, domain.OperatingError(domain.Invalid, "validation_error")
	}
	if (req.Cursor != "" || req.PageNumber != nil && *req.PageNumber > 1) && req.ExpectedViewID == "" {
		return zero, domain.OperatingError(domain.Invalid, "cursor_restart_required")
	}
	source, e := s.source(ctx)
	if e != nil {
		return zero, operatingServiceError(e)
	}
	snapshot, e := s.store.ReadOperatingSnapshot(ctx, s.policy(), q)
	if e != nil {
		return zero, operatingServiceError(e)
	}
	snapshot.Guard.ServiceSource = source
	report, e := domain.CalculateOperatingReport(q, snapshot)
	if e != nil {
		return zero, e
	}
	canonical := report
	canonical.CapturedAt = domain.OperatingTime{}
	report.ViewID = "sha256:" + operatingHash(struct {
		Query         domain.OperatingQuery
		Guard, Source string
		Result        domain.OperatingReport
	}{q, snapshot.Guard.Fingerprint, source, canonical})
	if req.ExpectedViewID != "" && req.ExpectedViewID != report.ViewID {
		return zero, domain.OperatingError(domain.Duplicate, "report_changed")
	}
	return report, nil
}

type operatingCursor struct {
	ViewID   string `json:"view_id"`
	Offset   int    `json:"offset"`
	PageSize int    `json:"page_size"`
}

func operatingPage[T any](items []T, view string, size int, cursor string) ([]T, *string, error) {
	if size == 0 {
		size = 50
	}
	if size < 1 || size > 200 || len(cursor) > 4096 {
		return nil, nil, domain.OperatingError(domain.Invalid, "cursor_restart_required")
	}
	offset := 0
	if cursor != "" {
		var c operatingCursor
		raw, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil || json.Unmarshal(raw, &c) != nil || c.ViewID != view || c.PageSize != size || c.Offset <= 0 || c.Offset >= len(items) {
			return nil, nil, domain.OperatingError(domain.Invalid, "cursor_restart_required")
		}
		canonical, _ := json.Marshal(c)
		if base64.RawURLEncoding.EncodeToString(canonical) != cursor {
			return nil, nil, domain.OperatingError(domain.Invalid, "cursor_restart_required")
		}
		offset = c.Offset
	}
	end := min(offset+size, len(items))
	page := slices.Clone(items[offset:end])
	if page == nil {
		page = []T{}
	}
	var next *string
	if end < len(items) {
		raw, _ := json.Marshal(operatingCursor{view, end, size})
		v := base64.RawURLEncoding.EncodeToString(raw)
		next = &v
	}
	return page, next, nil
}
func (s *OperatingReports) Report(ctx context.Context, req domain.OperatingReportRequest) (domain.OperatingReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r, e := s.fullReport(ctx, req)
	if e != nil {
		return r, e
	}
	if req.PageNumber != nil {
		size := req.PageSize
		if size == 0 {
			size = 50
		}
		if size < 1 || size > 200 {
			return domain.OperatingReport{}, domain.OperatingError(domain.Invalid, "validation_error")
		}
		pages := max(1, (len(r.Items)+size-1)/size)
		if *req.PageNumber > pages {
			return domain.OperatingReport{}, domain.OperatingError(domain.Invalid, "validation_error")
		}
		// Bounds are checked before multiplication; page metadata is absent from the view hash.
		if *req.PageNumber > 1 {
			raw, _ := json.Marshal(operatingCursor{r.ViewID, (*req.PageNumber - 1) * size, size})
			req.Cursor = base64.RawURLEncoding.EncodeToString(raw)
		}
	}
	r.Items, r.NextCursor, e = operatingPage(r.Items, r.ViewID, req.PageSize, req.Cursor)
	if e != nil {
		return domain.OperatingReport{}, e
	}
	if e = s.finalGuard(ctx, r.Guard, "operating_reports.read"); e != nil {
		return domain.OperatingReport{}, e
	}
	return r, nil
}
func (s *OperatingReports) Export(ctx context.Context, req domain.OperatingExportRequest, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if e := operatingServiceAuthority(ctx, "operating_reports.export"); e != nil {
		return e
	}
	if req.ExpectedViewID == "" || req.Cursor != "" || req.PageSize != 0 || req.PageNumber != nil {
		return domain.OperatingError(domain.Invalid, "validation_error")
	}
	r, e := s.fullReport(ctx, req)
	if e != nil {
		return e
	}
	now := domain.OperatingTime{Time: s.opts.Now().UTC().Truncate(time.Microsecond)}
	document := domain.OperatingReportExport{Report: r, GeneratedAt: now, RevalidatedAt: now}
	var buffer bytes.Buffer
	if e = s.encoder.EncodeOperatingReport(ctx, &buffer, document); e != nil {
		return operatingServiceError(e)
	}
	if e = s.finalGuard(ctx, r.Guard, "operating_reports.export"); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return operatingServiceError(e)
	}
	_, e = w.Write(buffer.Bytes())
	return e
}
func (s *OperatingReports) Timeline(ctx context.Context, id domain.PassportID, req domain.OperatingTimelineRequest) (domain.OperatingTimeline, error) {
	var zero domain.OperatingTimeline
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if e := operatingServiceAuthority(ctx, "operating_reports.read"); e != nil {
		return zero, e
	}
	q, e := domain.NormalizeOperatingQuery(domain.OperatingQuery{Mode: "period", From: &req.From, To: &req.To}, s.opts.Now())
	if e != nil {
		return zero, e
	}
	req.From = *q.From
	req.To = *q.To
	var reportGuard *domain.OperatingGuard
	if req.ReportContext != nil {
		if req.ReportContext.ExpectedViewID == "" {
			return zero, domain.OperatingError(domain.Invalid, "validation_error")
		}
		report, e := s.fullReport(ctx, domain.OperatingReportRequest{OperatingQuery: req.ReportContext.Query, ExpectedViewID: req.ReportContext.ExpectedViewID})
		if e != nil {
			return zero, e
		}
		found := slices.ContainsFunc(report.Items, func(r domain.OperatingRow) bool { return r.WellID == id })
		if !found {
			return zero, domain.OperatingError(domain.Missing, "not_found")
		}
		g := report.Guard
		reportGuard = &g
	}
	source, e := s.source(ctx)
	if e != nil {
		return zero, operatingServiceError(e)
	}
	snapshot, e := s.store.ReadOperatingTimeline(ctx, s.policy(), id, req)
	if e != nil {
		return zero, operatingServiceError(e)
	}
	snapshot.Snapshot.Guard.ServiceSource = source
	segments, e := domain.OperatingSegments(req.From, req.To, snapshot.Snapshot.Intervals, snapshot.Snapshot.CanReadWork)
	if e != nil {
		return zero, e
	}
	out := domain.OperatingTimeline{WellID: id, TimelineRevision: snapshot.Well.TimelineRevision, ArchivedAt: snapshot.Well.ArchivedAt, CurrentInterval: snapshot.CurrentInterval, Items: segments}
	out.TimelineViewID = "sha256:" + operatingHash(struct {
		Guard, Source string
		From, To      domain.OperatingTime
		Timeline      domain.OperatingTimeline
	}{snapshot.Snapshot.Guard.Fingerprint, source, req.From, req.To, out})
	out.Items, out.NextCursor, e = operatingPage(out.Items, out.TimelineViewID, req.PageSize, req.Cursor)
	if e != nil {
		return zero, e
	}
	if reportGuard != nil {
		if e = s.finalGuard(ctx, *reportGuard, "operating_reports.read"); e != nil {
			return zero, e
		}
	}
	if e = s.finalGuard(ctx, snapshot.Snapshot.Guard, "operating_reports.read"); e != nil {
		return zero, e
	}
	return out, nil
}
func (s *OperatingReports) History(ctx context.Context, well, id domain.PassportID, req domain.OperatingHistoryRequest) (domain.OperatingHistoryPage, error) {
	var zero domain.OperatingHistoryPage
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if e := operatingServiceAuthority(ctx, "operating_reports.read"); e != nil {
		return zero, e
	}
	source, e := s.source(ctx)
	if e != nil {
		return zero, operatingServiceError(e)
	}
	page, e := s.store.ReadOperatingHistory(ctx, s.policy(), well, id, req)
	if e != nil {
		return zero, operatingServiceError(e)
	}
	page.Guard.ServiceSource = source
	if e = s.finalGuard(ctx, page.Guard, "operating_reports.read"); e != nil {
		return zero, e
	}
	return page, nil
}
func (s *OperatingReports) Command(ctx context.Context, id domain.PassportID, c domain.OperatingCommand) (domain.OperatingReceipt, error) {
	var zero domain.OperatingReceipt
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if e := operatingServiceAuthority(ctx, "operating_states.update"); e != nil {
		return zero, e
	}
	source, e := s.source(ctx)
	if e != nil {
		return zero, operatingServiceError(e)
	}
	v, e := s.store.ApplyOperatingCommand(ctx, s.policy(), id, c)
	if e != nil {
		return zero, operatingServiceError(e)
	}
	now := domain.OperatingTime{Time: s.opts.Now().UTC().Truncate(time.Microsecond)}
	snapshot, e := s.store.ReadOperatingSnapshot(ctx, s.policy(), domain.OperatingQuery{Mode: "current", AsOf: &now, Selection: domain.OperatingSelection{WellIDs: []domain.PassportID{id}, IncludeArchived: true}})
	if e != nil {
		return zero, operatingServiceError(e)
	}
	snapshot.Guard.ServiceSource = source
	if e = s.finalGuard(ctx, snapshot.Guard, "operating_states.update"); e != nil {
		return zero, e
	}
	return v, nil
}
