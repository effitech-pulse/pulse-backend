package integration

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestUARestoreLedgerDBLockOrdering(t *testing.T) {
	p, r, ctx, _, _ := uaProductFixture(t)
	path := filepath.Join(t.TempDir(), "ledger")
	writer, e := ualedger.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	reader, e := ualedger.OpenReadOnly(path)
	if e != nil {
		t.Fatal(e)
	}
	r.WithUALedgerGuard(reader)
	listen, e := p.Acquire(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer listen.Release()
	gate, e := p.Acquire(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer gate.Release()
	if _, e = listen.Exec(ctx, `LISTEN ua_source_locked`); e != nil {
		t.Fatal(e)
	}
	if _, e = gate.Exec(ctx, `SELECT pg_advisory_lock(74019328,99)`); e != nil {
		t.Fatal(e)
	}
	defer gate.Exec(context.Background(), `SELECT pg_advisory_unlock(74019328,99)`)
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_test_source_pause()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN PERFORM pg_notify('ua_source_locked','locked');PERFORM pg_advisory_xact_lock(74019328,99);RETURN NEW;END$$;CREATE TRIGGER ua_test_source_pause AFTER UPDATE ON well FOR EACH ROW EXECUTE FUNCTION ua_test_source_pause()`); e != nil {
		t.Fatal(e)
	}
	sourceDone := make(chan error, 1)
	go func() {
		_, e := r.PatchWell(ctx, 1, domain.WellPatch{Responsible: domain.Field[string]{Present: true, Value: "Lock-order synthetic"}})
		sourceDone <- e
	}()
	// NOTIFY normally delivers on commit; the trigger instead advertises its lock through pg_locks below.
	check, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	for {
		var waiting bool
		if e = p.QueryRow(check, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND classid=74019328 AND objid=99 AND NOT granted)`).Scan(&waiting); e != nil {
			t.Fatal(e)
		}
		if waiting {
			break
		}
		select {
		case <-check.Done():
			t.Fatal("source did not reach real DB lock")
		case <-time.After(time.Millisecond * 5):
		}
	}
	entered := make(chan struct{})
	openDone := make(chan error, 1)
	go func() {
		openDone <- writer.WithCurrent(ctx, domain.UALedgerWatermark{}, func(ctx context.Context) error {
			close(entered)
			_, e := p.Exec(ctx, `UPDATE well SET responsible=responsible WHERE id=1`)
			return e
		})
	}()
	<-entered
	if _, e = gate.Exec(ctx, `SELECT pg_advisory_unlock(74019328,99)`); e != nil {
		t.Fatal(e)
	}
	for _, done := range []chan error{sourceDone, openDone} {
		select {
		case e := <-done:
			if e != nil {
				t.Fatal(e)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("DB→ledger lock inversion prevented progress")
		}
	}
	var primary, attributed int
	if e = p.QueryRow(ctx, `SELECT(SELECT count(*)FROM well_event),(SELECT count(*)FROM ua_outcome)`).Scan(&primary, &attributed); e != nil || primary != 1 || attributed != 0 {
		t.Fatal("source commit/capture fail-soft", primary, attributed, e)
	}
}
