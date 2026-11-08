// Command standseed планирует изолированный фонд; writes требуют явного --apply.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "standseed:", err)
		os.Exit(1)
	}
}
func decodeFile(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot open operator config")
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 4<<20))
	d.DisallowUnknownFields()
	if err = d.Decode(dst); err != nil {
		return fmt.Errorf("invalid operator JSON")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return fmt.Errorf("trailing operator JSON")
	}
	return nil
}

// validateCredentialsPath не создаёт файл. Публикация случайных паролей принадлежит people phase.
func validateCredentialsPath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("absolute credentials-out required")
	}
	parent := filepath.Dir(path)
	for current := parent; ; current = filepath.Dir(current) {
		st, err := os.Lstat(current)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe credential directory")
		}
		if current == parent && st.Mode().Perm() != 0700 {
			return fmt.Errorf("credential directory must be private0700")
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return fmt.Errorf("credentials must be regular0600 without symlinks")
	}
	return nil
}
func run(args []string, w io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("command required: plan, preflight, apply, resume, verify, collect, model, retention")
	}
	mode := args[0]
	switch mode {
	case "plan", "preflight", "apply", "resume", "verify", "collect", "model", "retention":
	default:
		return fmt.Errorf("invalid standseed command")
	}
	flags := flag.NewFlagSet("standseed", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "configs/stand-seed-v1.json", "public recipe")
	lockPath := flags.String("lock", "", "approved lock JSON")
	stateDir := flags.String("state-dir", "", "private operator state directory")
	phase := flags.String("phase", "", "catalog, people, upstream, domain, tasks")
	apply := flags.Bool("apply", false, "explicitly authorize writes")
	credentialsOut := flags.String("credentials-out", "", "private credential path for people phase")
	cycles := flags.Int("max-cycles", 0, "bounded collection cycles")
	deadline := flags.Duration("deadline", 0, "bounded operator duration")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return fmt.Errorf("invalid standseed flags")
	}
	var c domain.StandSeedConfig
	if err := decodeFile(*config, &c); err != nil {
		return err
	}
	p, err := service.PlanStandSeed(c)
	if err != nil {
		return err
	}
	if *cycles < 0 || *cycles > c.Limits.MaxCycles || *deadline < 0 || *deadline > time.Duration(c.Limits.DeadlineSeconds)*time.Second {
		return fmt.Errorf("operator limits exceed recipe")
	}
	// Default dry-run does not open state, secrets, environment DSNs, or runtime ports.
	if mode == "plan" || (!*apply && mode != "preflight" && mode != "verify") {
		return json.NewEncoder(w).Encode(p)
	}
	if *credentialsOut != "" {
		if err = validateCredentialsPath(*credentialsOut); err != nil {
			return err
		}
	}
	if *stateDir != "" {
		st, e := os.Lstat(*stateDir)
		if e != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
			return fmt.Errorf("state-dir must be existing private0700 directory")
		}
	}
	if *lockPath == "" {
		return fmt.Errorf("approved --lock required")
	}
	var lock domain.StandSeedLock
	if err = decodeFile(*lockPath, &lock); err != nil {
		return err
	}
	// No DATABASE_URL fallback and no adapter connection before explicit operator intent.
	if *apply && os.Getenv("STAND_SEED_DATABASE_URL") == "" {
		return fmt.Errorf("STAND_SEED_DATABASE_URL required")
	}
	duration := time.Duration(c.Limits.DeadlineSeconds) * time.Second
	if *deadline > 0 {
		duration = *deadline
	}
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	defer cancel()
	runner := bootstrap.NewStandSeed(nil, nil).WithLock(lock)
	result, err := runner.RunStandSeed(ctx, mode, *phase, p)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(result)
}
