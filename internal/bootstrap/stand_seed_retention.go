package bootstrap

import (
	"context"
	"sync"

	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// buildStandSeedRetention запускается API только после остальных успешных startup checks.
// Release Application сохраняет callback и вызывает его до закрытия app pool.
func buildStandSeedRetention(ctx context.Context, c config.Config, store *postgres.Repository) func() {
	if config.ValidateStandSeedRetention(c) != nil || c.StandSeedTargetID == "" || c.DailyFlowMode != "stand_synthetic" || store == nil {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); service.NewStandSeedRetention(store, c.StandSeedTargetID).Schedule(ctx) }()
	var once sync.Once
	return func() { once.Do(func() { cancel(); <-done }) }
}
