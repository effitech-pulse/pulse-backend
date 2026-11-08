package service

import (
	"context"
	"fmt"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type StandSeedCollectionStore interface {
	StandSeedCollectionProgress(context.Context, string) (domain.StandSeedCollectionProgress, error)
}
type StandSeedCollector interface {
	Collect(context.Context, string, bool) (domain.CollectionLog, error)
}
type StandSeedCollection struct {
	store     StandSeedCollectionStore
	collector StandSeedCollector
}

func NewStandSeedCollection(store StandSeedCollectionStore, collector StandSeedCollector) *StandSeedCollection {
	return &StandSeedCollection{store: store, collector: collector}
}

// CollectStandSeed invokes only ordinary lease/current-authority collection, sequentially.
func (s *StandSeedCollection) CollectStandSeed(ctx context.Context, target string, maxCycles int, deadline time.Duration) (out domain.StandSeedCollectionReport, err error) {
	out.Status = "stopped"
	if maxCycles < 1 || maxCycles > 100 || deadline <= 0 || deadline > 30*time.Minute || s.store == nil || s.collector == nil {
		return out, fmt.Errorf("bounded stand collection configuration required")
	}
	if e := requireFullApplicationScope(ctx, "integrations.collect"); e != nil {
		return out, e
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	before, e := s.store.StandSeedCollectionProgress(ctx, target)
	if e != nil {
		return out, e
	}
	initial := before.Accepted
	stalled := 0
	for {
		out.Watermark = before.Cursor
		out.Accepted = before.Accepted - initial
		if !before.Backlog {
			if before.HistoryReady {
				out.Status = "caught_up"
				out.Reason = ""
			} else {
				out.Status = "waiting_upstream"
				out.Reason = "history_not_published"
			}
			return out, nil
		}
		if out.Cycles == maxCycles {
			out.Reason = "cycle_limit"
			return out, nil
		}
		if e = ctx.Err(); e != nil {
			out.Reason = "deadline"
			return out, e
		}
		cycle, cancel := context.WithTimeout(ctx, 30*time.Second)
		log, e := s.collector.Collect(cycle, before.SourceID, false)
		cancel()
		if e != nil {
			out.Reason = "collection_failed"
			return out, e
		}
		out.Cycles++
		out.Duplicates += int64(log.Duplicates)
		after, e := s.store.StandSeedCollectionProgress(ctx, target)
		if e != nil {
			out.Reason = "readback_failed"
			return out, e
		}
		if after.SourceID != before.SourceID || after.Accepted < before.Accepted || before.Cursor != nil && (after.Cursor == nil || after.Cursor.Before(*before.Cursor)) {
			out.Reason = "readback_drift"
			return out, fmt.Errorf("stand collection readback drift")
		}
		advanced := after.Accepted > before.Accepted || after.Cursor != nil && (before.Cursor == nil || after.Cursor.After(*before.Cursor))
		if after.Backlog && !advanced {
			stalled++
		} else {
			stalled = 0
		}
		before = after
		if stalled >= 3 {
			out.Watermark = after.Cursor
			out.Accepted = after.Accepted - initial
			out.Reason = "no_progress"
			return out, nil
		}
	}
}
