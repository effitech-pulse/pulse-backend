package service

import (
	"context"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"testing"
	"time"
)

type standRetentionProbe struct {
	ready bool
	calls int
	actor domain.ExecutionActorKind
}

func (p *standRetentionProbe) StandSeedRetentionReady(context.Context, string) (bool, error) {
	return p.ready, nil
}
func (p *standRetentionProbe) RetainStandSeed(ctx context.Context, _ string, limit int) (domain.StandSeedRetentionReport, error) {
	p.calls++
	p.actor = domain.ExecutionActor(ctx)
	if limit != 1000 {
		panic("unbounded batch")
	}
	return domain.StandSeedRetentionReport{}, nil
}
func TestStandSeedRetentionScheduleRequiresReadyAndStops(t *testing.T) {
	probe := &standRetentionProbe{}
	scheduler := NewStandSeedRetention(probe, "00000000-0000-4000-8000-000000000001")
	ticks := make(chan time.Time, 2)
	ticks <- time.Now()
	ticks <- time.Now()
	close(ticks)
	scheduler.schedule(context.Background(), ticks)
	if probe.calls != 0 {
		t.Fatal("inactive target pruned")
	}
	probe.ready = true
	ticks = make(chan time.Time, 1)
	ticks <- time.Now()
	close(ticks)
	scheduler.schedule(context.Background(), ticks)
	if probe.calls != 1 || probe.actor != domain.ExecutionSystemCollect {
		t.Fatal("ordinary scheduler principal/bounded batch missing")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	scheduler.Schedule(canceled)
	if probe.calls != 1 {
		t.Fatal("canceled scheduler pruned")
	}
}
