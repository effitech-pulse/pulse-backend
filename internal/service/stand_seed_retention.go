package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type StandSeedRetentionStore interface {
	StandSeedRetentionReady(context.Context, string) (bool, error)
	RetainStandSeed(context.Context, string, int) (domain.StandSeedRetentionReport, error)
}
type StandSeedRetention struct {
	store  StandSeedRetentionStore
	target string
}

func NewStandSeedRetention(store StandSeedRetentionStore, target string) *StandSeedRetention {
	return &StandSeedRetention{store: store, target: target}
}

// Schedule выполняет один прежний bounded retention batch в минуту, без owner credentials.
func (s *StandSeedRetention) Schedule(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	s.schedule(ctx, ticker.C)
}
func (s *StandSeedRetention) schedule(ctx context.Context, ticks <-chan time.Time) {
	if s == nil || s.store == nil || s.target == "" {
		return
	}
	ctx = domain.WithSchedulerPrincipal(ctx, domain.ExecutionSystemCollect, domain.AccessScope{Funds: []string{"operational", "presentation"}})
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok || ctx.Err() != nil {
				return
			}
			run, cancel := context.WithTimeout(ctx, 5*time.Second)
			ready, e := s.store.StandSeedRetentionReady(run, s.target)
			if e == nil && ready {
				var report domain.StandSeedRetentionReport
				report, e = s.store.RetainStandSeed(run, s.target, 1000)
				if e == nil {
					slog.Info("stand retention batch", "target", s.target, "report", report)
				}
			}
			cancel()
			if e != nil && ctx.Err() == nil {
				slog.Warn("stand retention stopped batch", "target", s.target, "error", e)
			}
		}
	}
}
