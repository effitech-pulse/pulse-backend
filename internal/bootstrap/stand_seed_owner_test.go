package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestStandSeedOwnerProfileRequiresExplicitProtectedIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "owner.json")
	for _, raw := range []string{`{}`, `{"database_url":"postgres://secret@localhost/db","unknown":true}`} {
		if e := os.WriteFile(path, []byte(raw), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := readStandSeedOwnerProfile(context.Background(), path, false); e == nil {
			t.Fatal("incomplete owner identity accepted")
		}
	}
	if e := os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := readStandSeedOwnerProfile(context.Background(), path, false); e == nil {
		t.Fatal("nonprivate owner profile accepted")
	}
}
