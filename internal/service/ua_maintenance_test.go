package service

import (
	"context"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"testing"
	"time"
)

type uaMaintenanceFake struct{ heartbeat, tick, project chan struct{} }

func (f *uaMaintenanceFake) WithUALeader(ctx context.Context, work func(context.Context) error) error {
	return work(ctx)
}
func (f *uaMaintenanceFake) UACaptureHeartbeat(context.Context) error {
	select {
	case f.heartbeat <- struct{}{}:
	default:
	}
	return nil
}
func (f *uaMaintenanceFake) UAMaintenanceTick(context.Context) error {
	select {
	case f.tick <- struct{}{}:
	default:
	}
	return nil
}
func (f *uaMaintenanceFake) ReconcileUASources(_ context.Context, limit int) (domain.UAReconcileProgress, error) {
	if limit != 100 {
		panic("unbounded batch")
	}
	select {
	case f.project <- struct{}{}:
	default:
	}
	return domain.UAReconcileProgress{}, nil
}
func TestUAOutcomeMaintenanceStartsBoundedAndStops(t *testing.T) {
	f := &uaMaintenanceFake{make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)}
	stop := StartUAMaintenance(context.Background(), f)
	for _, ch := range []chan struct{}{f.heartbeat, f.tick, f.project} {
		select {
		case <-ch:
		case <-time.After(time.Second):
			stop()
			t.Fatal("maintenance didn't start")
		}
	}
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("maintenance didn't release background workers")
	}
}
