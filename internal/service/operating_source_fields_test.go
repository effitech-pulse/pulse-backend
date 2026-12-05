package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type operatingSourceTestStore struct {
	operatingTestStore
	source domain.OperatingSourceSnapshot
}

func (s *operatingSourceTestStore) ReadOperatingSnapshot(ctx context.Context, policy domain.OperatingPolicy, q domain.OperatingQuery) (domain.OperatingSnapshot, error) {
	snapshot, err := s.operatingTestStore.ReadOperatingSnapshot(ctx, policy, q)
	snapshot.SourceFields = s.source
	return snapshot, err
}
func TestOperatingSourcePaginationUsesFullFilteredSnapshot(t *testing.T) {
	store := &operatingSourceTestStore{operatingTestStore: operatingTestStore{wells: []domain.OperatingWell{{WellID: 1}, {WellID: 2}, {WellID: 3}}}, source: domain.OperatingSourceSnapshot{Fields: []domain.OperatingSourceColumn{{FieldID: "s:n", SourceID: "s", Type: "number", ColumnEnabled: true, FilterEnabled: true, SortEnabled: true, Operators: []string{"gt"}}}, Values: map[domain.PassportID]map[string]domain.OperatingSourceValue{1: {"s:n": {Value: json.RawMessage(`0`), Status: "present"}}, 2: {"s:n": {Value: json.RawMessage(`5`), Status: "present"}}, 3: {"s:n": {Value: json.RawMessage(`20`), Status: "present"}}}}}
	now := time.Now()
	svc, err := NewOperatingReports(store, operatingTestEncoder{}, OperatingOptions{AppScope: "research", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	req := domain.OperatingReportRequest{OperatingQuery: domain.OperatingQuery{Mode: "current", SourceFields: &domain.OperatingSourceQuery{Columns: []string{"s:n"}, Presence: []string{"s"}, Query: domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "s:n", Op: "gt", Values: []json.RawMessage{json.RawMessage(`0`)}}}, Sort: []domain.TableSort{{Field: "s:n", Direction: "desc"}}}}}, PageSize: 1}
	first, err := svc.Report(operatingServiceActor(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 1 || first.Items[0].WellID != 3 || first.Totals.WellCount != 2 || first.NextCursor == nil {
		t.Fatalf("first %+v", first)
	}
	req.OperatingQuery = first.NormalizedQuery
	req.ExpectedViewID = first.ViewID
	req.Cursor = *first.NextCursor
	second, err := svc.Report(operatingServiceActor(), req)
	if err != nil || len(second.Items) != 1 || second.Items[0].WellID != 2 || second.ViewID != first.ViewID {
		t.Fatalf("second %+v %v", second, err)
	}
	store.source.Values[3]["s:n"] = domain.OperatingSourceValue{Value: json.RawMessage(`21`), Status: "present"}
	if _, err = svc.Report(operatingServiceActor(), req); err == nil {
		t.Fatal("changed source snapshot accepted old view")
	}
}
