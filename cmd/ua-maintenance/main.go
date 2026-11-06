package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	if e := run(ctx, os.Args[1:], os.Stdout); e != nil {
		_, _ = io.WriteString(os.Stderr, "UA maintenance failed\n")
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "sweep" {
		return errors.New("invalid maintenance command")
	}
	fs := flag.NewFlagSet("ua-maintenance", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	batch := fs.Int("batch-size", 1000, "")
	max := fs.Int("max-batches", 1000, "")
	dry := fs.Bool("dry-run", false, "")
	budget := 16 * 1024
	seen := map[string]bool{}
	for _, arg := range args {
		if len(arg) >= budget {
			return errors.New("maintenance argument budget")
		}
		budget -= len(arg) + 1
		if strings.HasPrefix(arg, "-") {
			name := strings.SplitN(strings.TrimLeft(arg, "-"), "=", 2)[0]
			if fs.Lookup(name) == nil || seen[name] {
				return errors.New("invalid maintenance arguments")
			}
			seen[name] = true
		}
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || *batch < 1 || *batch > 1000 || *max < 1 || *max > 10000 {
		return errors.New("invalid maintenance arguments")
	}
	// No --now or --test-profile exists in production; tests inject clocks at service/store seams.
	profile := os.Getenv("UA_OPERATOR_PROFILE_PATH")
	if profile == "" {
		profile = "/etc/pulse/ua-operator.json"
	}
	h, e := bootstrap.OpenUAOperator(ctx, profile, false)
	if e != nil {
		return e
	}
	defer h.Close()
	if *dry {
		n, e := h.Repository.CountUAMaintenance(h.Context, time.Now().UTC())
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(struct {
			Remaining int64 `json:"remaining"`
		}{n})
	}
	return sweepUABatches(h.Context, out, h.Repository, time.Now, *batch, *max)
}

type uaSweepStore interface {
	SweepUA(context.Context, time.Time, int) (domain.UASweepProgress, error)
}

func sweepUABatches(ctx context.Context, out io.Writer, store uaSweepStore, now func() time.Time, batch, max int) error {
	total := domain.UASweepProgress{}
	for i := 0; i < max; i++ {
		if e := ctx.Err(); e != nil {
			return e
		}
		progress, e := store.SweepUA(ctx, now().UTC(), batch)
		if e != nil {
			return e
		}
		total.Changed += progress.Changed
		total.More = progress.More
		total.PendingLedger = progress.PendingLedger
		if !progress.More {
			break
		}
	}
	return json.NewEncoder(out).Encode(total)
}
