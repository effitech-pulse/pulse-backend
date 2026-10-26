package main

import (
	"bytes"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"os"
	"path/filepath"
	"testing"
)

func TestDryRunWithoutDBOrSecrets(t *testing.T) {
	t.Setenv("DEV_DATABASE_URL", "")
	var w bytes.Buffer
	if e := run(nil, &w); e != nil || !bytes.Contains(w.Bytes(), []byte("dev100-v1")) {
		t.Fatal(e)
	}
	if bytes.Contains(w.Bytes(), []byte("password")) {
		t.Fatal("secret")
	}
}
func TestCredentialsSymlinkAndPermissions(t *testing.T) {
	p, _ := service.PlanDevSeed(domain.DefaultDevSeedOptions())
	dir := t.TempDir()
	path := filepath.Join(dir, "creds.json")
	if e := os.Symlink(filepath.Join(dir, "absent"), path); e != nil {
		t.Fatal(e)
	}
	if _, e := credentials(path, p); e == nil {
		t.Fatal("symlink accepted")
	}
	os.Remove(path)
	a, e := credentials(path, p)
	if e != nil {
		t.Fatal(e)
	}
	b, e := credentials(path, p)
	if e != nil || a[0] != b[0] {
		t.Fatal(e)
	}
	s, _ := os.Stat(path)
	if s.Mode().Perm() != 0600 {
		t.Fatal(s.Mode())
	}
}
