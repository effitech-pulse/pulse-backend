package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestExpiredRunNeverStartsChild(t *testing.T) {
	target := filepath.Join(t.TempDir(), "executed")
	if code := run([]string{"/usr/bin/touch", target}, strconv.FormatInt(time.Now().Unix()-1, 10)); code != 78 {
		t.Fatalf("code=%d", code)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("expired run started a child")
	}
}
func TestActiveRunPreservesExitCode(t *testing.T) {
	if code := run([]string{"/bin/sh", "-c", "exit 17"}, strconv.FormatInt(time.Now().Unix()+10, 10)); code != 17 {
		t.Fatalf("code=%d", code)
	}
}
func TestFiniteDeadlineStopsChild(t *testing.T) {
	started := time.Now()
	if code := run([]string{"/bin/sleep", "30"}, strconv.FormatInt(time.Now().Unix()+2, 10)); code != 78 {
		t.Fatalf("code=%d", code)
	}
	if time.Since(started) > 4*time.Second {
		t.Fatal("child survived finite deadline")
	}
}
