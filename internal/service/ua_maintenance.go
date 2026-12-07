package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UAMaintenanceStore interface {
	WithUALeader(context.Context, func(context.Context) error) error
	UAMaintenanceTick(context.Context) error
	UACaptureHeartbeat(context.Context) error
	ReconcileUASources(context.Context, int) (domain.UAReconcileProgress, error)
}

func (s *UAAccess) MaintenanceEnabled() bool { return s.authMode == "local" && s.policy.Approved }

// StartUAMaintenance owns only the optional collector, never domain/source worker lifetime.
func StartUAMaintenance(parent context.Context, store UAMaintenanceStore) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	heartbeatsDone := make(chan struct{})
	go func() {
		defer close(heartbeatsDone)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			bounded, stop := context.WithTimeout(ctx, 5*time.Second)
			if e := store.UACaptureHeartbeat(bounded); e != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "UA capture heartbeat delayed", "error_code", "ua_unavailable")
			}
			stop()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	go func() {
		defer close(done)
		retry := time.NewTicker(time.Minute)
		defer retry.Stop()
		for {
			e := store.WithUALeader(ctx, func(ctx context.Context) error {
				tick := time.NewTicker(time.Minute)
				defer tick.Stop()
				for {
					iteration, stop := context.WithTimeout(ctx, 5*time.Second)
					e := store.UAMaintenanceTick(iteration)
					stop()
					if e != nil {
						slog.WarnContext(ctx, "UA collector degraded", "error_code", "ua_unavailable")
					}
					for i := 0; i < 10; i++ {
						batch, stop := context.WithTimeout(ctx, 5*time.Second)
						progress, e := store.ReconcileUASources(batch, 100)
						stop()
						if e != nil {
							slog.WarnContext(ctx, "UA reconciliation delayed", "error_code", "ua_unavailable")
							break
						}
						if progress.Claimed < 100 && progress.Recovered < 100 {
							break
						}
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-tick.C:
					}
				}
			})
			if e != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "UA maintenance leadership unavailable", "error_code", "ua_unavailable")
			}
			select {
			case <-ctx.Done():
				return
			case <-retry.C:
			}
		}
	}()
	return func() { cancel(); <-done; <-heartbeatsDone }
}
