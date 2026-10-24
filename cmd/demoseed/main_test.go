package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestPreviewNeverUsesDatabaseOrCredentials(t *testing.T) {
	t.Setenv("DATABASE_URL", "invalid://do-not-open")
	t.Setenv("DEMO_DATABASE_URL", "invalid://also-do-not-open")
	var out bytes.Buffer
	if err := run(context.Background(), nil, &out); err != nil {
		t.Fatal(err)
	}
	var p domain.DemoSeedPlan
	if e := json.Unmarshal(out.Bytes(), &p); e != nil {
		t.Fatal(e)
	}
	if p.Wells != 60 || p.Hours != 8760 || p.MaximumMeasurements != 525600 {
		t.Fatal(p)
	}
}
func TestApplyRequiresDedicatedTargetAndExplicitSchema(t *testing.T) {
	t.Setenv("DEMO_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "postgres://must-not-use")
	for _, args := range [][]string{{"--apply"}, {"--apply", "--schema", "public"}, {"--start-date", "bad"}, {"--unknown"}} {
		var out bytes.Buffer
		if e := run(context.Background(), args, &out); e == nil {
			t.Fatal("accepted", args)
		}
	}
}
func TestCredentialsSecureAndNeverOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	credentials, created, e := credentialsFile(path)
	if e != nil || !created || len(credentials) != 10 {
		t.Fatal(e, created)
	}
	raw, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	again, created, e := credentialsFile(path)
	if e != nil || created || again[0] != credentials[0] {
		t.Fatal(e, created)
	}
	newer, _ := os.ReadFile(path)
	if !bytes.Equal(raw, newer) {
		t.Fatal("overwritten")
	}
	if strings.Contains(string(raw), "secure-demo-password") {
		t.Fatal("static password")
	}
	if e = os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, _, e = credentialsFile(path); e == nil {
		t.Fatal("world readable accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	if e = os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	if _, _, e = credentialsFile(link); e == nil {
		t.Fatal("symlink accepted")
	}
}
