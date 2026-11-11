package ualedger

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestTryCurrentAllowsConcurrentReaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	writer, err := Create(path)
	if err != nil {
		t.Fatal(err)
	}
	want, err := writer.Append(t.Context(), entry(1))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var first atomic.Bool
	reader.syncFile = func(f *os.File) error {
		if first.CompareAndSwap(false, true) {
			close(started)
			<-release
		}
		return f.Sync()
	}
	type result struct {
		tip domain.UALedgerWatermark
		err error
	}
	read := func(out chan<- result) {
		tip, err := reader.TryCurrent(t.Context())
		out <- result{tip, err}
	}
	pending := make(chan result, 1)
	go read(pending)
	<-started
	defer func() {
		close(release)
		if r := <-pending; r.err != nil || r.tip != want {
			t.Errorf("first reader: %+v %v", r.tip, r.err)
		}
	}()
	second := make(chan result, 1)
	go read(second)
	select {
	case r := <-second:
		if r.err != nil || r.tip != want {
			t.Fatalf("second reader: %+v %v", r.tip, r.err)
		}
	case <-time.After(time.Second):
		t.Fatal("second reader waited for first")
	}
}
