package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStandBISessionFileRejectsSymlinkAndReadableOrOversizeSecret(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session")
	if e := os.WriteFile(path, []byte("private-session"), 0600); e != nil {
		t.Fatal(e)
	}
	if token, e := readSession(path); e != nil || string(token) != "private-session" {
		t.Fatal(e)
	}
	link := filepath.Join(dir, "link")
	if e := os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	if _, e := readSession(link); e == nil {
		t.Fatal("followed secret symlink")
	}
	if e := os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := readSession(path); e == nil {
		t.Fatal("accepted readable secret")
	}
	if e := os.Chmod(path, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, make([]byte, 129), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := readSession(path); e == nil {
		t.Fatal("accepted oversize secret")
	}
}
