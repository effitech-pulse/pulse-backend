package ualedger

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"os"
	"path/filepath"
	"testing"
)

func TestExplicitCreateAndMissing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger")
	if _, err := Open(p); err == nil {
		t.Fatal("missing ledger accepted")
	}
	l, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Create(p); err == nil {
		t.Fatal("existing ledger overwritten")
	}
	w, err := l.Current(context.Background())
	if err != nil || w.Sequence != 0 || w.Digest != "" {
		t.Fatalf("empty ledger: %+v %v", w, err)
	}
	info, err := os.Stat(p)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private mode: %v %v", info, err)
	}
	if _, err := Open(p); err != nil {
		t.Fatal(err)
	}
}

func entry(id int64) domain.UADeletionEntry {
	return domain.UADeletionEntry{SubjectID: id, RequestID: "A1234567-1234-1234-1234-123456789ABC", RequestedAt: time.Date(2026, 11, 4, 12, 0, 0, 123, time.FixedZone("local", 10800))}
}

func TestAppendPrefixAndIdempotency(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "ledger")
	l, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	e := entry(42)
	first, err := l.Append(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if first.Sequence != 1 || len(first.Digest) != 64 {
		t.Fatalf("watermark: %+v", first)
	}
	e.RequestedAt = e.RequestedAt.Add(time.Hour)
	retry, err := l.Append(ctx, e)
	if err != nil || retry != first {
		t.Fatalf("idempotent retry: %+v %v", retry, err)
	}
	e.SubjectID = 43
	if _, err = l.Append(ctx, e); err == nil {
		t.Fatal("conflicting request accepted")
	}
	e.RequestID = "b1234567-1234-1234-1234-123456789abc"
	second, err := l.Append(ctx, e)
	if err != nil || second.Sequence != 2 {
		t.Fatalf("append: %+v %v", second, err)
	}
	got, err := l.ReadSince(ctx, first)
	if err != nil || len(got) != 1 || got[0].SubjectID != 43 {
		t.Fatalf("strict suffix: %+v %v", got, err)
	}
	all, err := l.ReadSince(ctx, domain.UALedgerWatermark{})
	if err != nil || len(all) != 2 {
		t.Fatalf("all: %+v %v", all, err)
	}
	if all[0].RequestID != "a1234567-1234-1234-1234-123456789abc" || !all[0].RequestedAt.Equal(entry(42).RequestedAt) {
		t.Fatalf("canonical original changed: %+v", all[0])
	}
	for _, w := range []domain.UALedgerWatermark{{Sequence: 1, Digest: strings.Repeat("0", 64)}, {Sequence: 3, Digest: second.Digest}, {Sequence: 0, Digest: first.Digest}, {Sequence: -1}} {
		if _, err = l.ReadSince(ctx, w); err == nil {
			t.Fatalf("invalid prefix accepted: %+v", w)
		}
	}
	reopened, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reopened.Current(ctx); err != nil || got != second {
		t.Fatalf("reopen: %+v %v", got, err)
	}
}

// A lost UTC year boundary must not let Append acknowledge a record Open rejects.
func TestRejectTimestampOutsideUTCFormat(t *testing.T) {
	l, err := Create(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	e := entry(1)
	e.RequestedAt = time.Date(1, 1, 1, 0, 0, 0, 1, time.FixedZone("east", 3600))
	if _, err = l.Append(context.Background(), e); err == nil {
		t.Fatal("out-of-format UTC timestamp acknowledged")
	}
}

func TestUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "ledger")
	if err := os.WriteFile(p, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p); err == nil {
		t.Fatal("public ledger accepted")
	}
	if err := os.Chmod(p, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(link); err == nil {
		t.Fatal("symlink accepted")
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("directory accepted")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(fifo); err == nil {
		t.Fatal("FIFO accepted")
	}
}

func TestCorruptionFailsClosed(t *testing.T) {
	ctx := context.Background()
	transforms := map[string]func([]byte) []byte{
		"partial":  func(b []byte) []byte { return b[:len(b)-1] },
		"digest":   func(b []byte) []byte { return bytes.Replace(b, []byte(`"digest":"`), []byte(`"digest":"0`), 1) },
		"sequence": func(b []byte) []byte { return bytes.Replace(b, []byte(`"sequence":1`), []byte(`"sequence":2`), 1) },
		"previous": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"previous_digest":""`), []byte(`"previous_digest":"a"`), 1)
		},
		"version": func(b []byte) []byte { return bytes.Replace(b, []byte(`"version":1`), []byte(`"version":2`), 1) },
		"duplicate": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1)
		},
		"duplicate-entry": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"subject_id":42`), []byte(`"subject_id":42,"subject_id":42`), 1)
		},
		"unknown": func(b []byte) []byte { return append([]byte(`{"extra":0,`), b[1:]...) },
		"missing": func(b []byte) []byte { return bytes.Replace(b, []byte(`"previous_digest":"",`), nil, 1) },
		"null": func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"previous_digest":""`), []byte(`"previous_digest":null`), 1)
		},
		"trailing":  func(b []byte) []byte { return append(b[:len(b)-1], []byte("{}\n")...) },
		"blankline": func(b []byte) []byte { return append(b, '\n') },
		"oversized": func(b []byte) []byte { return append(bytes.Repeat([]byte(" "), 4096), b...) },
	}
	for name, change := range transforms {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "ledger")
			l, err := Create(p)
			if err != nil {
				t.Fatal(err)
			}
			w, err := l.Append(ctx, entry(42))
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			bad := change(before)
			if err = os.WriteFile(p, bad, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = Open(p); err == nil {
				t.Fatal("corrupt Open accepted")
			}
			if _, err = l.Current(ctx); err == nil {
				t.Fatal("corrupt Current accepted")
			}
			if _, err = l.ReadSince(ctx, w); err == nil {
				t.Fatal("corrupt suffix accepted")
			}
			if _, err = l.Append(ctx, entry(42)); err == nil {
				t.Fatal("corrupt retry accepted")
			}
			after, err := os.ReadFile(p)
			if err != nil || !bytes.Equal(after, bad) {
				t.Fatal("corrupt ledger repaired/mutated")
			}
		})
	}
}

func TestObservedTruncationAndReplacement(t *testing.T) {
	for _, kind := range []string{"truncated", "replaced", "missing"} {
		t.Run(kind, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "ledger")
			l, err := Create(p)
			if err != nil {
				t.Fatal(err)
			}
			w, err := l.Append(context.Background(), entry(42))
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "truncated":
				err = os.Truncate(p, 0)
			case "replaced":
				err = os.Rename(p, p+".old")
				if err == nil {
					err = os.WriteFile(p, nil, 0600)
				}
			case "missing":
				err = os.Remove(p)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.Current(context.Background()); err == nil {
				t.Fatal("lost ledger accepted")
			}
			if _, err = l.ReadSince(context.Background(), w); err == nil {
				t.Fatal("lost prefix accepted")
			}
		})
	}
}

func TestContextBoundedLockAcrossHandles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger")
	l, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = l.Append(ctx, entry(42))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("bounded acquisition: %v", err)
	}
	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err = l.Current(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestStorageFailuresNeverAcknowledged(t *testing.T) {
	for _, kind := range []string{"partial", "short", "sync"} {
		t.Run(kind, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "ledger")
			l, err := Create(p)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "sync" {
				calls := 0
				l.syncFile = func(f *os.File) error {
					calls++
					if calls == 2 {
						return syscall.EIO
					}
					return f.Sync()
				}
			} else {
				l.writeFile = func(f *os.File, b []byte) (int, error) {
					n, err := f.Write(b[:17])
					if err != nil {
						return n, err
					}
					if kind == "short" {
						return n, nil
					}
					return n, syscall.ENOSPC
				}
			}
			w, err := l.Append(context.Background(), entry(42))
			if err == nil || w.Sequence != 0 {
				t.Fatalf("failed storage acknowledged: %+v %v", w, err)
			}
			if _, err = l.Current(context.Background()); err == nil {
				t.Fatal("failed instance usable")
			}
			reopened, err := Open(p)
			if kind != "sync" {
				if err == nil {
					t.Fatal("partial write not fail-closed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			} // complete but unacknowledged record can be retried
			reopened.syncFile = func(*os.File) error { return syscall.EIO }
			if _, err = reopened.Append(context.Background(), entry(42)); err == nil {
				t.Fatal("retry acknowledged without durable sync")
			}
			durable, err := Open(p)
			if err != nil {
				t.Fatal(err)
			}
			w, err = durable.Append(context.Background(), entry(42))
			if err != nil || w.Sequence != 1 {
				t.Fatalf("durable retry: %+v %v", w, err)
			}
		})
	}
}

func TestConcurrentHandlesAndProcesses(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger")
	l, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	const count = 8
	var wg sync.WaitGroup
	errs := make(chan error, count*2)
	for i := 0; i < count; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			h, err := Open(p)
			if err == nil {
				e := entry(int64(i + 1))
				e.RequestID = fmt.Sprintf("%08x-1234-1234-1234-123456789abc", i)
				_, err = h.Append(context.Background(), e)
			}
			errs <- err
		}(i)
		go func(i int) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestLedgerProcessHelper$")
			cmd.Env = append(os.Environ(), "UA_LEDGER_HELPER_PATH="+p, fmt.Sprintf("UA_LEDGER_HELPER_ID=%d", i+100))
			out, err := cmd.CombinedOutput()
			if err != nil {
				err = fmt.Errorf("helper: %w: %s", err, out)
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	w, err := l.Current(context.Background())
	if err != nil || w.Sequence != count*2 {
		t.Fatalf("lost concurrent append: %+v %v", w, err)
	}
	all, err := l.ReadSince(context.Background(), domain.UALedgerWatermark{})
	if err != nil || len(all) != count*2 {
		t.Fatalf("lost entries: %d %v", len(all), err)
	}
}
func TestLedgerProcessHelper(t *testing.T) {
	p := os.Getenv("UA_LEDGER_HELPER_PATH")
	if p == "" {
		return
	}
	var id int
	_, err := fmt.Sscan(os.Getenv("UA_LEDGER_HELPER_ID"), &id)
	if err != nil {
		t.Fatal(err)
	}
	l, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	e := entry(int64(id))
	e.RequestID = fmt.Sprintf("%08x-1234-1234-1234-123456789abc", id)
	if _, err = l.Append(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidEntries(t *testing.T) {
	l, err := Create(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []domain.UADeletionEntry{{}, {SubjectID: -1, RequestID: entry(1).RequestID, RequestedAt: time.Now()}, {SubjectID: 1, RequestID: "not-uuid", RequestedAt: time.Now()}, {SubjectID: 1, RequestID: entry(1).RequestID}} {
		if _, err = l.Append(context.Background(), e); err == nil {
			t.Fatalf("invalid entry accepted: %+v", e)
		}
	}
}

// Hand-checked wire fixture freezes interoperability independent of adapter hashing.
func TestV1WireFixture(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger")
	const line = `{"payload":{"version":1,"sequence":1,"previous_digest":"","entry":{"subject_id":42,"request_id":"a1234567-1234-1234-1234-123456789abc","requested_at":"2026-11-04T09:00:00.000000123Z"}},"digest":"7a9019e62272355f70adaebea37ad491e711a3ac79080043725ae5e00bdb999d"}` + "\n"
	if err := os.WriteFile(p, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	l, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	all, err := l.ReadSince(context.Background(), domain.UALedgerWatermark{})
	if err != nil || len(all) != 1 || all[0].SubjectID != 42 {
		t.Fatalf("fixture: %+v %v", all, err)
	}
}

// All fixtures have valid independent SHA256 digests: these assertions exercise
// sequence/schema/entry invariants even if digest validation alone is retained.
func TestValidDigestCannotBypassSemanticValidation(t *testing.T) {
	cases := map[string]string{
		"sequence": `{"payload":{"version":1,"sequence":2,"previous_digest":"","entry":{"subject_id":42,"request_id":"a1234567-1234-1234-1234-123456789abc","requested_at":"2026-11-04T09:00:00.000000123Z"}},"digest":"c2251329e06711d4742f2a67fc5b726022ce46f1c34c5364b9ccb5d1fc528130"}`,
		"version":  `{"payload":{"version":2,"sequence":1,"previous_digest":"","entry":{"subject_id":42,"request_id":"a1234567-1234-1234-1234-123456789abc","requested_at":"2026-11-04T09:00:00.000000123Z"}},"digest":"8f46ffb56d24dba58a92464803eac4cf50c95dceab240edac160fb96676942e7"}`,
		"previous": `{"payload":{"version":1,"sequence":1,"previous_digest":"0000000000000000000000000000000000000000000000000000000000000000","entry":{"subject_id":42,"request_id":"a1234567-1234-1234-1234-123456789abc","requested_at":"2026-11-04T09:00:00.000000123Z"}},"digest":"4e019fc0f434c401297ba04aa758ba6d73800d97c6e9475ff7387bf113b4fd94"}`,
		"subject":  `{"payload":{"version":1,"sequence":1,"previous_digest":"","entry":{"subject_id":0,"request_id":"a1234567-1234-1234-1234-123456789abc","requested_at":"2026-11-04T09:00:00.000000123Z"}},"digest":"bc5c98ec4f58f54d156d2331cce1585b2989efa119dee854babce806b32572f8"}`,
		"uuid":     `{"payload":{"version":1,"sequence":1,"previous_digest":"","entry":{"subject_id":42,"request_id":"A1234567-1234-1234-1234-123456789ABC","requested_at":"2026-11-04T09:00:00.000000123Z"}},"digest":"d5a4c55d376acc82401d4f441ec1ded71c3cde0a20c0b89788ad5a71fd39e543"}`,
		"offset":   `{"payload":{"version":1,"sequence":1,"previous_digest":"","entry":{"subject_id":42,"request_id":"a1234567-1234-1234-1234-123456789abc","requested_at":"2026-11-04T12:00:00.000000123+03:00"}},"digest":"5866e519cabe66eefde382a1c15916646865ac5495dba1829b34235756ce010a"}`,
		"repeated_request": `{"payload":{"version":1,"sequence":1,"previous_digest":"","entry":{"subject_id":42,"request_id":"a1234567-1234-1234-1234-123456789abc","requested_at":"2026-11-04T09:00:00.000000123Z"}},"digest":"7a9019e62272355f70adaebea37ad491e711a3ac79080043725ae5e00bdb999d"}
{"payload":{"version":1,"sequence":2,"previous_digest":"7a9019e62272355f70adaebea37ad491e711a3ac79080043725ae5e00bdb999d","entry":{"subject_id":42,"request_id":"a1234567-1234-1234-1234-123456789abc","requested_at":"2026-11-04T09:00:00.000000123Z"}},"digest":"e8043703aaebabceff9604139d3c8c82226ad9467225e1d48c1fc8161c3ec0de"}`,
	}
	for name, wire := range cases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "ledger")
			if err := os.WriteFile(p, []byte(wire+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(p); err == nil {
				t.Fatal("invalid semantics accepted with valid digest")
			}
		})
	}
}

func TestConcurrentIdempotentRequests(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger")
	l, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	const count = 12
	results := make(chan domain.UALedgerWatermark, count)
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h, err := Open(p)
			if err != nil {
				errs <- err
				return
			}
			e := entry(42)
			e.RequestedAt = e.RequestedAt.Add(time.Duration(i) * time.Hour)
			w, err := h.Append(context.Background(), e)
			if err != nil {
				errs <- err
				return
			}
			results <- w
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	w, err := l.Current(context.Background())
	if err != nil || w.Sequence != 1 {
		t.Fatalf("dedup race: %+v %v", w, err)
	}
	for got := range results {
		if got != w {
			t.Fatalf("dedup watermark changed: %+v != %+v", got, w)
		}
	}
}

func TestDifferentRequestsForSameSubject(t *testing.T) {
	l, err := Create(filepath.Join(t.TempDir(), "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	e := entry(42)
	first, err := l.Append(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	e.RequestID = "b1234567-1234-1234-1234-123456789abc"
	second, err := l.Append(ctx, e)
	if err != nil || second.Sequence != 2 {
		t.Fatalf("subject incorrectly deduped: %+v %v", second, err)
	}
	retry, err := l.Append(ctx, entry(42))
	if err != nil || retry != first {
		t.Fatalf("original watermark after growth: %+v %v", retry, err)
	}
}

func TestReadOperationsRequireDurability(t *testing.T) {
	for _, op := range []string{"current", "read"} {
		t.Run(op, func(t *testing.T) {
			l, err := Create(filepath.Join(t.TempDir(), "ledger"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = l.Append(context.Background(), entry(42)); err != nil {
				t.Fatal(err)
			}
			l.syncFile = func(*os.File) error { return syscall.EIO }
			if op == "current" {
				_, err = l.Current(context.Background())
			} else {
				_, err = l.ReadSince(context.Background(), domain.UALedgerWatermark{})
			}
			if !errors.Is(err, syscall.EIO) {
				t.Fatalf("read confirmed unsynced watermark: %v", err)
			}
		})
	}
}

func TestCorruptTailCannotBeSkipped(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger")
	l, err := Create(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	w, err := l.Append(ctx, entry(42))
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("{}\n")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.ReadSince(ctx, w); err == nil {
		t.Fatal("corrupt tail skipped by latest prefix")
	}
}

func TestUALedgerWithCurrentPinsTipThroughCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	l, e := Create(path)
	if e != nil {
		t.Fatal(e)
	}
	other, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	entry := domain.UADeletionEntry{SubjectID: 1, RequestID: "00000000-0000-4000-8000-000000000001", RequestedAt: time.Now()}
	w, e := l.Append(ctx, entry)
	if e != nil {
		t.Fatal(e)
	}
	inside := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- l.WithCurrent(ctx, w, func(context.Context) error { close(inside); <-release; return nil })
	}()
	<-inside
	appendCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	entry.RequestID = "00000000-0000-4000-8000-000000000002"
	if _, e = other.Append(appendCtx, entry); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("append escaped pinned ledger", e)
	}
	close(release)
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if _, e = other.Append(ctx, entry); e != nil {
		t.Fatal(e)
	}
	called := false
	if e = l.WithCurrent(ctx, w, func(context.Context) error { called = true; return nil }); e == nil || called {
		t.Fatal("stale tip committed")
	}
}

func TestUALedgerTryCurrentNeverWaitsAndReadonly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger")
	l, e := Create(path)
	if e != nil {
		t.Fatal(e)
	}
	read, e := OpenReadOnly(path)
	if e != nil {
		t.Fatal(e)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- l.WithCurrent(context.Background(), domain.UALedgerWatermark{}, func(context.Context) error { close(entered); <-release; return nil })
	}()
	<-entered
	for _, candidate := range []*Ledger{l, read} {
		// No deadline can cause this result; the mutex/flock attempt itself must reject.
		complete := make(chan error, 1)
		go func(c *Ledger) { _, e := c.TryCurrent(context.Background()); complete <- e }(candidate)
		select {
		case e := <-complete:
			if e == nil {
				t.Fatal("busy ledger accepted")
			}
		case <-time.After(time.Second):
			t.Fatal("TryCurrent waited")
		}
	}
	close(release)
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if _, e = read.TryCurrent(context.Background()); e != nil {
		t.Fatal(e)
	}
	if _, e = read.Append(context.Background(), domain.UADeletionEntry{SubjectID: 1, RequestID: "00000000-0000-4000-8000-000000000001", RequestedAt: time.Now()}); e == nil {
		t.Fatal("readonly writer")
	}
}
