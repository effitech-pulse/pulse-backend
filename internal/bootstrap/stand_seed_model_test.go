package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestStandCaptureArchiveImmutableCorruptionAndLimits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "archive")
	archive, e := OpenStandCaptureArchive(dir)
	if e != nil {
		t.Fatal(e)
	}
	raw := []byte("timestamp,F_out\n2026-11-07T00:00:00Z,0\n")
	entry := domain.StandSeedModelMember{Input: domain.PinnedInputIdentity{CanonicalSHA256: domain.FileSHA256(raw), CanonicalBytes: int64(len(raw))}, Rows: 1}
	entry.GzipSHA256, e = archive.Store(raw)
	if e != nil {
		t.Fatal(e)
	}
	got, e := archive.LoadStandSeedModelInput(context.Background(), entry)
	if e != nil || string(got.Canonical) != string(raw) {
		t.Fatalf("archive readback: %v", e)
	}
	same, e := archive.Store(raw)
	if e != nil || same != entry.GzipSHA256 {
		t.Fatal("same immutable capture not replayable")
	}
	path := archive.path(entry.Input.CanonicalSHA256)
	if e = os.WriteFile(path, []byte("corrupt"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = archive.LoadStandSeedModelInput(context.Background(), entry); e == nil {
		t.Fatal("corrupt archive accepted")
	}
	entry.Input.CanonicalSHA256 = "../../escape"
	if _, e = archive.LoadStandSeedModelInput(context.Background(), entry); e == nil {
		t.Fatal("unsafe artifact identity accepted")
	}
	if _, e = archive.Store(make([]byte, (8<<20)+1)); e == nil {
		t.Fatal("unbounded capture accepted")
	}
	if e = os.Chmod(dir, 0755); e != nil {
		t.Fatal(e)
	}
	if _, e = OpenStandCaptureArchive(dir); e == nil {
		t.Fatal("public archive accepted")
	}
}
