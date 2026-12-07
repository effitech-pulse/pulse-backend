package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/workevents"
	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		_, _ = io.WriteString(os.Stderr, "Synthetic work event import failed\n")
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("work-events-import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	profile := fs.String("profile", "", "protected UA operator profile")
	database := fs.String("test-database", "", "exact test database name")
	input := fs.String("input", "", "JSONL input")
	mapping := fs.String("mapping", "", "JSON employee key to account ID mapping")
	synthetic := fs.Bool("synthetic", false, "acknowledge synthetic data")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *profile == "" || *database == "" || *input == "" || *mapping == "" || !*synthetic {
		return errors.New("synthetic import arguments required")
	}
	raw, err := os.ReadFile(*mapping)
	if err != nil {
		return err
	}
	if len(raw) > 64*1024 {
		return errors.New("mapping too large")
	}
	var employees map[string]int64
	if err = json.Unmarshal(raw, &employees); err != nil {
		return err
	}
	file, err := os.Open(*input)
	if err != nil {
		return err
	}
	defer file.Close()
	now := time.Now().UTC()
	events, err := workevents.Decode(file, employees, now)
	if err != nil {
		return err
	}
	h, err := bootstrap.OpenUAOperator(ctx, *profile, false)
	if err != nil {
		return err
	}
	defer h.Close()
	result, err := h.Repository.ImportSyntheticWorkEvents(h.Context, *database, h.Scope, events, now)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
