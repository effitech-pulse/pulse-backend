package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type operatingTestStore struct {
	OperatingStore
	wells    []domain.OperatingWell
	reads    int
	revoked  bool
	revision domain.PassportRevision
}

func (s *operatingTestStore) ReadOperatingSnapshot(_ context.Context, _ domain.OperatingPolicy, q domain.OperatingQuery) (domain.OperatingSnapshot, error) {
	s.reads++
	wells := s.wells
	if wells == nil {
		wells = []domain.OperatingWell{{WellID: 9223372036854775807, TimelineRevision: s.revision}, {WellID: 2}}
	}
	return domain.OperatingSnapshot{Wells: wells, Guard: domain.OperatingGuard{Fingerprint: "stable", Query: q}}, nil
}
func (s *operatingTestStore) RevalidateOperatingGuard(context.Context, domain.OperatingPolicy, domain.OperatingGuard, ...domain.Permission) error {
	if s.revoked {
		return domain.OperatingError(domain.Forbidden, "permission_required")
	}
	return nil
}

type operatingTestEncoder struct{ after func() }

func (e operatingTestEncoder) EncodeOperatingReport(_ context.Context, w io.Writer, v domain.OperatingReportExport) error {
	_, err := w.Write([]byte("encoded workbook"))
	if e.after != nil {
		e.after()
	}
	return err
}
func operatingServiceActor() context.Context {
	id := int64(1)
	a := domain.AuthorizationSnapshot{AccountID: id, Active: true, Epoch: 1, Permissions: []domain.Permission{"wells.read", "operating_reports.read", "operating_reports.export", "operating_states.update"}}
	return domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{Authenticated: true, Mechanism: "session", AccountID: &id, Authorization: &a}), domain.RBACEnforce)
}
func TestOperatingNormalizedQueryAndCursor(t *testing.T) {
	store := &operatingTestStore{}
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	s, e := NewOperatingReports(store, operatingTestEncoder{}, OperatingOptions{AppScope: "research", Now: func() time.Time { return now }})
	if e != nil {
		t.Fatal(e)
	}
	ctx := operatingServiceActor()
	first, e := s.Report(ctx, domain.OperatingReportRequest{OperatingQuery: domain.OperatingQuery{Mode: "current"}, PageSize: 1})
	if e != nil {
		t.Fatal(e)
	}
	if len(first.Items) != 1 || first.Items[0].WellID != 2 || first.NextCursor == nil || first.Totals.WellCount != 2 {
		t.Fatalf("first %+v", first)
	}
	second, e := s.Report(ctx, domain.OperatingReportRequest{OperatingQuery: first.NormalizedQuery, PageSize: 1, Cursor: *first.NextCursor, ExpectedViewID: first.ViewID})
	if e != nil || len(second.Items) != 1 || second.Items[0].WellID != 9223372036854775807 || first.ViewID != second.ViewID {
		t.Fatalf("second %+v %v", second, e)
	}
}
func TestOperatingRevokedAfterEncoding(t *testing.T) {
	store := &operatingTestStore{}
	s, e := NewOperatingReports(store, operatingTestEncoder{after: func() { store.revoked = true }}, OperatingOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	ctx := operatingServiceActor()
	report, e := s.Report(ctx, domain.OperatingReportRequest{OperatingQuery: domain.OperatingQuery{Mode: "current"}})
	if e != nil {
		t.Fatal(e)
	}
	var dst bytes.Buffer
	e = s.Export(ctx, domain.OperatingExportRequest{OperatingQuery: report.NormalizedQuery, ExpectedViewID: report.ViewID}, &dst)
	if e == nil || dst.Len() != 0 {
		t.Fatalf("revoked bytes=%d err=%v", dst.Len(), e)
	}
}

func TestOperatingDirectPageUsesFrozenFullReport(t *testing.T) {
	store := &operatingTestStore{wells: []domain.OperatingWell{{WellID: 1}, {WellID: 2}, {WellID: 3}, {WellID: 4}, {WellID: 5}}}
	now := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	svc, e := NewOperatingReports(store, operatingTestEncoder{}, OperatingOptions{AppScope: "research", Now: func() time.Time { return now }})
	if e != nil {
		t.Fatal(e)
	}
	ctx := operatingServiceActor()
	first, e := svc.Report(ctx, domain.OperatingReportRequest{OperatingQuery: domain.OperatingQuery{Mode: "current"}, PageSize: 2})
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		page  string
		want  domain.PassportID
		count int
	}{{"1", 1, 2}, {"2", 3, 2}, {"3", 5, 1}} {
		var req domain.OperatingReportRequest
		if e := json.Unmarshal([]byte(`{"page_number":`+tc.page+`}`), &req); e != nil {
			t.Fatal(e)
		}
		req.OperatingQuery = first.NormalizedQuery
		req.ExpectedViewID = first.ViewID
		req.PageSize = 2
		before := store.reads
		page, e := svc.Report(ctx, req)
		if e != nil || len(page.Items) != tc.count || page.Items[0].WellID != tc.want || page.ViewID != first.ViewID || page.Totals.WellCount != 5 || store.reads != before+1 {
			t.Fatalf("page%s %+v %v reads%d", tc.page, page, e, store.reads-before)
		}
	}
	for _, tc := range []struct{ body, view, code string }{
		{`{"page_number":4}`, first.ViewID, "validation_error"},
		{`{"page_number":9223372036854775807}`, first.ViewID, "validation_error"},
		{`{"page_number":2}`, "", "cursor_restart_required"},
		{`{"page_number":4}`, "sha256:stale", "report_changed"},
	} {
		var req domain.OperatingReportRequest
		json.Unmarshal([]byte(tc.body), &req)
		req.OperatingQuery = first.NormalizedQuery
		req.PageSize = 2
		req.ExpectedViewID = tc.view
		if _, e := svc.Report(ctx, req); e == nil || !strings.Contains(e.Error(), tc.code) {
			t.Fatalf("accepted %s view%s: %v", tc.body, tc.view, e)
		}
	}
	// A different page size starts at page1 and does not alter the full view.
	one := 1
	resized, e := svc.Report(ctx, domain.OperatingReportRequest{OperatingQuery: first.NormalizedQuery, PageSize: 1, PageNumber: &one})
	if e != nil || len(resized.Items) != 1 || resized.Items[0].WellID != 1 || resized.ViewID != first.ViewID {
		t.Fatalf("resized %+v %v", resized, e)
	}
	if _, e := svc.Report(ctx, domain.OperatingReportRequest{OperatingQuery: first.NormalizedQuery, PageSize: 1, ExpectedViewID: first.ViewID, Cursor: *first.NextCursor}); e == nil {
		t.Fatal("legacy cursor reused across sizes")
	}
	defaultPage, e := svc.Report(ctx, domain.OperatingReportRequest{OperatingQuery: first.NormalizedQuery, PageNumber: &one})
	if e != nil || len(defaultPage.Items) != 5 {
		t.Fatal("default page size", e)
	}
	var req domain.OperatingReportRequest
	json.Unmarshal([]byte(`{"page_number":1}`), &req)
	req.OperatingQuery = first.NormalizedQuery
	req.ExpectedViewID = first.ViewID
	if e := svc.Export(ctx, req, &bytes.Buffer{}); e == nil {
		t.Fatal("export accepted page_number")
	}
	store.wells = []domain.OperatingWell{}
	req.ExpectedViewID = ""
	empty, e := svc.Report(ctx, req)
	if e != nil || empty.Totals.WellCount != 0 || len(empty.Items) != 0 {
		t.Fatalf("empty page1 %+v %v", empty, e)
	}
	json.Unmarshal([]byte(`{"page_number":2}`), &req)
	req.ExpectedViewID = empty.ViewID
	if _, e := svc.Report(ctx, req); e == nil {
		t.Fatal("empty page2 accepted")
	}
}
