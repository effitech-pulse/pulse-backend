package bootstrap

import (
	"context"
	"log/slog"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func buildOperatingReports(ctx context.Context, c config.Config, store *postgres.Repository, scope service.FundScope) (*service.OperatingReports, error) {
	if e := store.ValidateOperatingReports(ctx); e != nil {
		slog.WarnContext(ctx, "operating reports unavailable", "error_code", "operating_unavailable")
		return nil, nil
	}
	return service.NewOperatingReports(store, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{Scope: scope, AppScope: c.AppScope, CohortVersion: c.CohortVersion})
}
