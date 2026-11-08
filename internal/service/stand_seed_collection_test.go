package service

import (
	"context"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type standCollectionFixture struct {
	progress domain.StandSeedCollectionProgress
	advance  bool
}

func (f *standCollectionFixture) StandSeedCollectionProgress(context.Context, string) (domain.StandSeedCollectionProgress, error) {
	return f.progress, nil
}
func (f *standCollectionFixture) Collect(_ context.Context, _ string, due bool) (domain.CollectionLog, error) {
	if due {
		panic("operator backfill must use manual ordinary claim")
	}
	if f.advance {
		f.progress.Accepted += 3000
		at := f.progress.AvailableUntil
		f.progress.Cursor = &at
		f.progress.Backlog = false
	}
	return domain.CollectionLog{}, nil
}
func TestStandSeedCollectionBoundsAndNoProgress(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	for _, advance := range []bool{false, true} {
		f := &standCollectionFixture{progress: domain.StandSeedCollectionProgress{SourceID: "source", AvailableUntil: now, Backlog: true, HistoryReady: true}, advance: advance}
		s := NewStandSeedCollection(f, f)
		report, e := s.CollectStandSeed(internalFixtureContext(), "target", 100, time.Minute)
		if e != nil {
			t.Fatal(e)
		}
		if advance {
			if report.Status != "caught_up" || report.Cycles != 1 || report.Accepted != 3000 {
				t.Fatal(report)
			}
		} else if report.Status != "stopped" || report.Reason != "no_progress" || report.Cycles != 3 {
			t.Fatal(report)
		}
	}
	f := &standCollectionFixture{}
	s := NewStandSeedCollection(f, f)
	for _, cycles := range []int{0, 101} {
		if _, e := s.CollectStandSeed(internalFixtureContext(), "target", cycles, time.Minute); e == nil {
			t.Fatal("unbounded cycles accepted")
		}
	}
	if _, e := s.CollectStandSeed(internalFixtureContext(), "target", 1, 31*time.Minute); e == nil {
		t.Fatal("unbounded deadline accepted")
	}
	if _, e := s.CollectStandSeed(context.Background(), "target", 1, time.Minute); e == nil {
		t.Fatal("missing authority accepted")
	}
	report, e := s.CollectStandSeed(internalFixtureContext(), "target", 1, time.Minute)
	if e != nil || report.Status != "waiting_upstream" {
		t.Fatal("unproduced history reported caught up", report, e)
	}
}
