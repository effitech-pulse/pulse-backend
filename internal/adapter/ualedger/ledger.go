// Package ualedger хранит независимый от БД append-only журнал удаления.
package ualedger

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// Ledger открывает отдельный файловый дескриптор для каждой операции. Файл и его
// родительский каталог управляются оператором и не должны заменяться извне.
type Ledger struct {
	readOnly  bool
	path      string
	identity  os.FileInfo
	mu        sync.Mutex
	observed  domain.UALedgerWatermark
	failed    bool
	syncFile  func(*os.File) error
	writeFile func(*os.File, []byte) (int, error)
}

// Open никогда не создаёт отсутствующий журнал и проверяет всю цепочку.
func Open(path string) (*Ledger, error) {
	f, err := openFile(path, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	l := &Ledger{path: path, identity: info, syncFile: (*os.File).Sync, writeFile: (*os.File).Write}
	_, err = l.Current(context.Background())
	if err != nil {
		return nil, err
	}
	return l, nil
}

// OpenReadOnly reads the same independent ledger through a readonly deployment mount.
func OpenReadOnly(path string) (*Ledger, error) {
	f, err := openLedgerFile(path, false, true)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	l := &Ledger{path: path, readOnly: true, identity: info, syncFile: (*os.File).Sync, writeFile: (*os.File).Write}
	_, err = l.Current(context.Background())
	if err != nil {
		return nil, err
	}
	return l, nil
}

// Create — явная инициализация нового журнала (O_EXCL), с fsync файла и каталога.
// При ошибке файл сохраняется; повторный bootstrap никогда не перезаписывает его.
func Create(path string) (*Ledger, error) {
	f, err := openFile(path, true)
	if err != nil {
		return nil, err
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err = dir.Sync(); err != nil {
		return nil, err
	}
	return Open(path)
}

func openFile(path string, create bool) (*os.File, error) { return openLedgerFile(path, create, false) }
func openLedgerFile(path string, create, readOnly bool) (*os.File, error) {
	flags := syscall.O_RDWR | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	if readOnly {
		flags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	}
	if create {
		flags |= syscall.O_CREAT | syscall.O_EXCL
	}
	fd, err := syscall.Open(path, flags, 0600)
	if err != nil {
		return nil, fmt.Errorf("open deletion ledger: %w", err)
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		f.Close()
		return nil, errors.New("deletion ledger requires a regular private 0600 file")
	}
	return f, nil
}

func lock(ctx context.Context, f *os.File) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Format v1 is canonical compact JSON followed by exactly one LF (max 4096
// bytes including LF). Fields, in order: payload{version,sequence,
// previous_digest,entry{subject_id,request_id,requested_at}},digest. Digest is
// lowercase SHA256 hex of the compact payload JSON alone. UUID is lowercase
// 8-4-4-4-12 hex, timestamp UTC RFC3339Nano, subject positive signed int64.
// Sequence starts at 1; initial previous_digest is empty. Noncanonical JSON,
// duplicate/missing/extra fields, partial lines and broken chains are rejected.
const maxRecordBytes = 4096

type diskEntry struct {
	SubjectID   int64  `json:"subject_id"`
	RequestID   string `json:"request_id"`
	RequestedAt string `json:"requested_at"`
}
type payload struct {
	Version        int       `json:"version"`
	Sequence       int64     `json:"sequence"`
	PreviousDigest string    `json:"previous_digest"`
	Entry          diskEntry `json:"entry"`
}
type record struct {
	Payload payload `json:"payload"`
	Digest  string  `json:"digest"`
}

var _ domain.UADeletionLedger = (*Ledger)(nil)

func canonicalEntry(e domain.UADeletionEntry) (diskEntry, error) {
	id := strings.ToLower(e.RequestID)
	if e.SubjectID <= 0 || len(id) != 36 || e.RequestedAt.IsZero() || e.RequestedAt.UTC().Year() < 1 || e.RequestedAt.UTC().Year() > 9999 {
		return diskEntry{}, errors.New("invalid deletion entry")
	}
	for i, c := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return diskEntry{}, errors.New("invalid deletion request UUID")
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return diskEntry{}, errors.New("invalid deletion request UUID")
		}
	}
	return diskEntry{e.SubjectID, id, e.RequestedAt.UTC().Format(time.RFC3339Nano)}, nil
}

func watermark(r record) domain.UALedgerWatermark {
	return domain.UALedgerWatermark{Sequence: r.Payload.Sequence, Digest: r.Digest}
}

func tip(records []record) domain.UALedgerWatermark {
	if len(records) == 0 {
		return domain.UALedgerWatermark{}
	}
	return watermark(records[len(records)-1])
}

func digest(p payload) string {
	b, _ := json.Marshal(p)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func scan(ctx context.Context, f *os.File) ([]record, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	reader := bufio.NewReaderSize(f, maxRecordBytes)
	records := make([]record, 0)
	seen := make(map[string]struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, err := reader.ReadSlice('\n')
		if err == io.EOF && len(line) == 0 {
			return records, nil
		}
		if err != nil {
			if err == io.EOF || errors.Is(err, bufio.ErrBufferFull) {
				return nil, errors.New("incomplete or oversized deletion ledger record")
			}
			return nil, fmt.Errorf("read deletion ledger: %w", err)
		}
		if len(line) > maxRecordBytes {
			return nil, errors.New("oversized deletion ledger record")
		}
		var r record
		decoder := json.NewDecoder(bytes.NewReader(line[:len(line)-1]))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&r); err != nil {
			return nil, errors.New("invalid deletion ledger schema")
		}
		canonical, err := json.Marshal(r)
		if err != nil || !bytes.Equal(canonical, line[:len(line)-1]) {
			return nil, errors.New("noncanonical deletion ledger record")
		}
		prior := tip(records)
		if r.Payload.Version != 1 || prior.Sequence == math.MaxInt64 || r.Payload.Sequence != prior.Sequence+1 || r.Payload.PreviousDigest != prior.Digest || r.Digest != digest(r.Payload) {
			return nil, errors.New("invalid deletion ledger chain")
		}
		e := r.Payload.Entry
		ts, err := time.Parse(time.RFC3339Nano, e.RequestedAt)
		if err != nil {
			return nil, errors.New("invalid deletion ledger timestamp")
		}
		want, err := canonicalEntry(domain.UADeletionEntry{SubjectID: e.SubjectID, RequestID: e.RequestID, RequestedAt: ts})
		if err != nil || want != e {
			return nil, errors.New("invalid deletion ledger entry")
		}
		if _, ok := seen[e.RequestID]; ok {
			return nil, errors.New("duplicate deletion ledger request")
		}
		seen[e.RequestID] = struct{}{}
		records = append(records, r)
	}
}

// withFile serializes through OS flock across handles and processes. Acquisition
// is capped at five seconds or caller deadline. Files must be on a filesystem
// supporting flock/fsync; the operator must protect parent directories from
// replacement. No repair/truncation is performed. An observed prefix is pinned
// for this instance; restore integrations must persist and check their watermark.
// I/O failures disable the instance. A fully written but unacknowledged record
// remains valid after reopen, where fsync is required before any success. Partial
// writes remain invalid; durable poison cannot be guaranteed on failing storage.
func (l *Ledger) withFile(ctx context.Context, fn func(*os.File, []record) error) error {
	f, err := openLedgerFile(l.path, false, l.readOnly)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = lock(ctx, f); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.withLockedFile(ctx, f, fn)
}

func (l *Ledger) withLockedFile(ctx context.Context, f *os.File, fn func(*os.File, []record) error) error {
	if l.failed {
		return errLedgerDisabled
	}
	records, err := l.scanFile(ctx, f)
	if err != nil {
		return err
	}
	if err = checkPrefix(records, l.observed); err != nil {
		return err
	}
	// Reads and deduplicated retries also establish durability. A previous process
	// may have written a complete record but failed before acknowledging fsync.
	if err = l.syncFile(f); err != nil {
		l.failed = true
		return fmt.Errorf("sync deletion ledger: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	l.observed = tip(records)
	return fn(f, records)
}

var errLedgerDisabled = errors.New("deletion ledger disabled after storage failure")

func (l *Ledger) scanFile(ctx context.Context, f *os.File) ([]record, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(l.identity, info) {
		return nil, errors.New("deletion ledger was replaced")
	}
	return scan(ctx, f)
}

func checkPrefix(records []record, w domain.UALedgerWatermark) error {
	if w.Sequence == 0 && w.Digest == "" {
		return nil
	}
	if w.Sequence <= 0 || w.Sequence > int64(len(records)) || watermark(records[w.Sequence-1]) != w {
		return errors.New("deletion ledger watermark does not match validated prefix")
	}
	return nil
}

func (l *Ledger) Current(ctx context.Context) (domain.UALedgerWatermark, error) {
	var result domain.UALedgerWatermark
	err := l.withFile(ctx, func(_ *os.File, records []record) error { result = tip(records); return nil })
	return result, err
}

func (l *Ledger) ReadSince(ctx context.Context, w domain.UALedgerWatermark) ([]domain.UADeletionEntry, error) {
	var result []domain.UADeletionEntry
	err := l.withFile(ctx, func(_ *os.File, records []record) error {
		if err := checkPrefix(records, w); err != nil {
			return err
		}
		result = make([]domain.UADeletionEntry, 0, int64(len(records))-w.Sequence)
		for _, r := range records[w.Sequence:] {
			e := r.Payload.Entry
			ts, _ := time.Parse(time.RFC3339Nano, e.RequestedAt)
			result = append(result, domain.UADeletionEntry{SubjectID: e.SubjectID, RequestID: e.RequestID, RequestedAt: ts})
		}
		return nil
	})
	return result, err
}

func (l *Ledger) Append(ctx context.Context, e domain.UADeletionEntry) (domain.UALedgerWatermark, error) {
	var result domain.UALedgerWatermark
	if l.readOnly {
		return result, errors.New("readonly deletion ledger")
	}
	entry, err := canonicalEntry(e)
	if err != nil {
		return result, err
	}
	err = l.withFile(ctx, func(f *os.File, records []record) error {
		for _, r := range records {
			if r.Payload.Entry.RequestID == entry.RequestID {
				if r.Payload.Entry.SubjectID != entry.SubjectID {
					return domain.NewError(domain.Duplicate, "deletion request conflicts with original subject")
				}
				result = watermark(r)
				return nil
			}
		}
		previous := tip(records)
		if previous.Sequence == math.MaxInt64 {
			return errors.New("deletion ledger sequence exhausted")
		}
		r := record{Payload: payload{Version: 1, Sequence: previous.Sequence + 1, PreviousDigest: previous.Digest, Entry: entry}}
		r.Digest = digest(r.Payload)
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		line = append(line, '\n')
		if len(line) > maxRecordBytes {
			return errors.New("oversized deletion ledger record")
		}
		if _, err = f.Seek(0, io.SeekEnd); err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		n, err := l.writeFile(f, line)
		if err != nil || n != len(line) {
			l.failed = true
			if err == nil {
				err = io.ErrShortWrite
			}
			return fmt.Errorf("write deletion ledger: %w", err)
		}
		if err = l.syncFile(f); err != nil {
			l.failed = true
			return fmt.Errorf("sync appended deletion ledger: %w", err)
		}
		l.observed = watermark(r)
		if err = ctx.Err(); err != nil {
			return err
		}
		result = l.observed
		return nil
	})
	return result, err
}

// WithCurrent validates the exact durable tip and holds its existing flock through commit.
// The callback must not re-enter the ledger or wait for a lock acquired before this call.
func (l *Ledger) WithCurrent(ctx context.Context, expected domain.UALedgerWatermark, commit func(context.Context) error) error {
	if commit == nil {
		return errors.New("missing ledger commit callback")
	}
	return l.withFile(ctx, func(_ *os.File, records []record) error {
		if tip(records) != expected {
			return errors.New("deletion ledger tip changed")
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		return commit(ctx)
	})
}

// TryCurrent shares a file lock with other readers and never waits for a writer,
// so callers may hold DB locks. The in-memory lock protects only state changes
// here: methods holding it during I/O already have an exclusive file lock.
func (l *Ledger) TryCurrent(ctx context.Context) (domain.UALedgerWatermark, error) {
	var out domain.UALedgerWatermark
	if e := ctx.Err(); e != nil {
		return out, e
	}
	f, e := openLedgerFile(l.path, false, l.readOnly)
	if e != nil {
		return out, e
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); e != nil {
		return out, errors.New("deletion ledger busy")
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)

	records, e := l.scanFile(ctx, f)
	if e != nil {
		return out, e
	}
	l.mu.Lock()
	e = checkPrefix(records, l.observed)
	if l.failed {
		e = errLedgerDisabled
	}
	l.mu.Unlock()
	if e != nil {
		return out, e
	}
	syncErr := l.syncFile(f)
	l.mu.Lock()
	defer l.mu.Unlock()
	if syncErr != nil {
		l.failed = true
		return out, fmt.Errorf("sync deletion ledger: %w", syncErr)
	}
	if l.failed {
		return out, errLedgerDisabled
	}
	if e = ctx.Err(); e != nil {
		return out, e
	}
	// All readers holding shared locks see the same tip; writers cannot
	// advance it between prefix validation and publication.
	l.observed = tip(records)
	return l.observed, nil
}
