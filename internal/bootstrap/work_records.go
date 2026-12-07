package bootstrap

import (
	"context"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func buildWorkRecords(ctx context.Context, c config.Config, store *postgres.Repository, scope service.FundScope) (*service.WorkRecords, func(), error) {
	if e := store.ValidateWorkRecords(ctx); e != nil {
		return nil, nil, e
	}
	s, e := service.NewWorkRecords(store, spreadsheet.WorkCodec{}, service.WorkOptions{Scope: scope, AppScope: c.AppScope, CohortVersion: c.CohortVersion, Location: c.Location})
	if e != nil {
		return nil, nil, e
	}
	closeGC, e := startPassportPurge(ctx, store.PurgeExpiredWorkPreviews, 5*time.Minute)
	if e != nil {
		return nil, nil, e
	}
	return s, closeGC, nil
}
