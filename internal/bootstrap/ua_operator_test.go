package bootstrap

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestUAOperatorProtectedProfileFixtureTrust(t *testing.T) {
	root := t.TempDir()
	if e := os.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "profile.json")
	ledger := filepath.Join(root, "ledger")
	p := uaOperatorProfile{DatabaseURL: "postgres://synthetic-only", Database: "fixture", Schema: "fixture", Role: "maintenance", AppRole: "app", AccountID: 1, LedgerPath: ledger, AppScope: "research", PolicyVersion: "p1"}
	raw, _ := json.Marshal(p)
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	// Injected fixture root/UID only, never a production CLI bypass or root-profile claim.
	trust := uaProfileTrust{uid: uint32(os.Getuid()), root: root}
	if _, e := readUAOperatorProfile(context.Background(), path, trust); e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := readUAOperatorProfile(context.Background(), path, trust); e == nil {
		t.Fatal("public profile")
	}
	if e := os.Chmod(path, 0600); e != nil {
		t.Fatal(e)
	}
	link := filepath.Join(root, "link")
	if e := os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	if _, e := readUAOperatorProfile(context.Background(), link, trust); e == nil {
		t.Fatal("symlink profile")
	}
	if e := os.Chmod(root, 0777); e != nil {
		t.Fatal(e)
	}
	if _, e := readUAOperatorProfile(context.Background(), path, trust); e == nil {
		t.Fatal("replaceable profile parent")
	}
}
