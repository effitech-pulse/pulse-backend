package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// AnalyticsBoardStore accepts current server access and trusted decoded keys.
// The application reauthorizes explicit selectors before calling it and again
// before returning definitions or replay receipts after I/O.
type AnalyticsBoardStore interface {
	List(context.Context, domain.AnalyticsAccess, domain.AnalyticsBoardListPage) (domain.AnalyticsBoardListBatch, error)
	Get(context.Context, domain.AnalyticsAccess, string) (domain.AnalyticsBoard, error)
	Mutate(context.Context, domain.AnalyticsAccess, domain.AnalyticsMutation) (domain.AnalyticsMutationReceipt, error)
}

// PrepareAnalyticsMutation owns, normalizes and validates a complete write.
// Delete takes a nil definition; create takes empty boardID/expectedRevision.
func PrepareAnalyticsMutation(operation, boardID, requestID, expectedRevision string, definition *domain.DashboardDefinition, catalog domain.AnalyticsCatalog) (domain.AnalyticsMutation, error) {
	if !analyticsUUID.MatchString(requestID) {
		return domain.AnalyticsMutation{}, analyticsInvalid("request_id UUID")
	}
	switch operation {
	case "create":
		if boardID != "" || expectedRevision != "" || definition == nil {
			return domain.AnalyticsMutation{}, analyticsInvalid("create shape")
		}
	case "update", "delete":
		rev, err := strconv.ParseInt(expectedRevision, 10, 64)
		if !analyticsUUID.MatchString(boardID) || err != nil || rev <= 0 || strconv.FormatInt(rev, 10) != expectedRevision || (operation == "update") != (definition != nil) {
			return domain.AnalyticsMutation{}, analyticsInvalid("mutation shape")
		}
	default:
		return domain.AnalyticsMutation{}, analyticsInvalid("operation")
	}
	var normalized *domain.DashboardDefinition
	if definition != nil {
		// Own the nested slices/RawMessages: a caller editing its draft after prepare
		// cannot change the validated write while a transaction is in flight.
		raw, err := json.Marshal(definition)
		if err != nil || len(raw) > 256<<10 {
			return domain.AnalyticsMutation{}, analyticsInvalid("definition limit")
		}
		var def domain.DashboardDefinition
		if err = json.Unmarshal(raw, &def); err != nil {
			return domain.AnalyticsMutation{}, analyticsInvalid("definition JSON")
		}
		// Canonical empty optional collections keep JSON arrays stable for typed
		// clients and idempotency hashing. The caller draft is already deep-copied;
		// required widgets and LG layout are deliberately not synthesized here.
		for i := range def.Widgets {
			w := &def.Widgets[i]
			if w.Query.Columns == nil {
				w.Query.Columns = []string{}
			}
			if w.Query.GroupBy == nil {
				w.Query.GroupBy = []domain.AnalyticsDimension{}
			}
			if w.Query.Metrics == nil {
				w.Query.Metrics = []domain.AnalyticsMetric{}
			}
			if w.Query.Where == nil {
				w.Query.Where = []domain.AnalyticsPredicate{}
			}
			if w.Query.Having == nil {
				w.Query.Having = []domain.AnalyticsPredicate{}
			}
			if w.Interactions == nil {
				w.Interactions = []domain.AnalyticsInteraction{}
			}
			if w.DefaultSort == nil {
				w.DefaultSort = []domain.AnalyticsSort{}
			}
		}
		def = NormalizeAnalyticsLayouts(def)
		if err = ValidateDashboard(def, catalog); err != nil {
			return domain.AnalyticsMutation{}, err
		}
		normalized = &def
	}
	return domain.AnalyticsMutation{Operation: operation, BoardID: strings.ToLower(boardID), RequestID: strings.ToLower(requestID), ExpectedRevision: expectedRevision, Definition: normalized}, nil
}
