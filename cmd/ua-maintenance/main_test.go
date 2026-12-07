package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestUAMaintenanceNoProductionClockOrProfileBypass(t *testing.T) {
	for _, args := range [][]string{{"sweep", "--now=2026-11-05"}, {"sweep", "--test-profile"}, {"sweep", "--operator-account-id=1"}, {"sweep", "--batch-size=1001"}, {"sweep", "--max-batches=0"}, {"sweep", "--batch-size=1", "--batch-size=2"}, {"sweep", "leftover"}} {
		var out bytes.Buffer
		if e := run(context.Background(), args, &out); e == nil || out.Len() != 0 {
			t.Fatal("invalid command acknowledged", args, e)
		}
	}
}

type uaSweepFixture struct{ calls int }

func (s *uaSweepFixture) SweepUA(context.Context, time.Time, int) (domain.UASweepProgress, error) {
	s.calls++
	if s.calls == 1 {
		return domain.UASweepProgress{Changed: 3, More: true, PendingLedger: 2}, nil
	}
	return domain.UASweepProgress{Changed: 4, More: false, PendingLedger: 1}, nil
}
func TestUAMaintenanceJSONReportsPendingLedgerAfterBatches(t *testing.T) {
	var output bytes.Buffer
	store := &uaSweepFixture{}
	if e := sweepUABatches(context.Background(), &output, store, time.Now, 1000, 10); e != nil {
		t.Fatal(e)
	}
	var progress domain.UASweepProgress
	if e := json.Unmarshal(output.Bytes(), &progress); e != nil || progress.Changed != 7 || progress.PendingLedger != 1 || progress.More || store.calls != 2 {
		t.Fatal("misleading maintenance progress", output.String(), e)
	}
}
