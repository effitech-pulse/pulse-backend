// Command devseed создаёт только явно выбранный изолированный synthetic dev target.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	if e := run(os.Args[1:], os.Stdout); e != nil {
		fmt.Fprintln(os.Stderr, "devseed:", e)
		os.Exit(1)
	}
}
func credentials(path string, p domain.DevSeedPlan) ([]domain.DevCredential, error) {
	if path == "" || !filepath.IsAbs(path) {
		return nil, fmt.Errorf("absolute credentials-out required")
	}
	st, e := os.Lstat(path)
	if e == nil {
		if !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
			return nil, fmt.Errorf("credentials must be regular0600 file")
		}
		fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
		var f *os.File
		if e == nil {
			f = os.NewFile(uintptr(fd), path)
		}
		if e != nil {
			return nil, e
		}
		defer f.Close()
		if actual, e := f.Stat(); e != nil || !actual.Mode().IsRegular() || actual.Mode().Perm() != 0600 {
			return nil, fmt.Errorf("credentials file changed or unsafe")
		}
		var out []domain.DevCredential
		dec := json.NewDecoder(io.LimitReader(f, 32768))
		dec.DisallowUnknownFields()
		if e = dec.Decode(&out); e != nil {
			return nil, fmt.Errorf("invalid credential file")
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return nil, fmt.Errorf("extra credential data")
		}
		if len(out) != 10 {
			return nil, fmt.Errorf("exact10 credentials required")
		}
		for i, c := range out {
			if c.Login != p.Personas[i].Login || len(c.Password) < 15 || len(c.Password) > 72 {
				return nil, fmt.Errorf("credential binding mismatch")
			}
		}
		return out, nil
	}
	if !os.IsNotExist(e) {
		return nil, e
	}
	out := make([]domain.DevCredential, 10)
	for i, persona := range p.Personas {
		var bytes [24]byte
		if _, e = rand.Read(bytes[:]); e != nil {
			return nil, e
		}
		out[i] = domain.DevCredential{Login: persona.Login, Password: base64.RawURLEncoding.EncodeToString(bytes[:])}
	}
	raw, _ := json.MarshalIndent(out, "", "  ")
	tmp, e := os.CreateTemp(filepath.Dir(path), ".dev-credentials-*")
	if e != nil {
		return nil, e
	}
	name := tmp.Name()
	defer os.Remove(name)
	if e = tmp.Chmod(0600); e == nil {
		_, e = tmp.Write(raw)
	}
	if e == nil {
		e = tmp.Sync()
	}
	closeErr := tmp.Close()
	if e != nil {
		return nil, e
	}
	if closeErr != nil {
		return nil, closeErr
	}
	// link is atomic and refuses replacement, including an existing symlink.
	if e = os.Link(name, path); e != nil {
		return nil, fmt.Errorf("credentials output already exists or cannot be published")
	}
	dir, e := os.Open(filepath.Dir(path))
	if e != nil {
		return nil, e
	}
	e = dir.Sync()
	closeErr = dir.Close()
	if e != nil {
		return nil, e
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return out, nil
}
func run(args []string, w io.Writer) error {
	f := flag.NewFlagSet("devseed", flag.ContinueOnError)
	apply := f.Bool("apply", false, "explicitly write own dev target")
	schema := f.String("schema", "dev_stand", "dedicated target schema")
	target := f.String("target-id", "", "own target UUID")
	out := f.String("credentials-out", "", "private0600 file")
	phase := f.String("phase", "scaffold", "scaffold, domain, verify, live, reference-names")
	reader := f.String("reader-role", "", "existing dedicated read-only role")
	liveWriter := f.String("live-writer-role", "", "existing dedicated upstream writer role")
	liveRecipe := f.String("live-recipe-hash", "", "exact SHA256 live recipe")
	liveSource := f.String("live-source-id", "", "optional exact paused unused Connector source")
	liveProfile := f.Int("live-source-profile-version", 0, "expected Connector profile version for checkpoint initialization")
	if e := f.Parse(args); e != nil {
		return e
	}
	p, e := service.PlanDevSeed(domain.DefaultDevSeedOptions())
	if e != nil {
		return e
	}
	if !*apply {
		return json.NewEncoder(w).Encode(p)
	}
	id, e := uuid.Parse(*target)
	if e != nil || id == uuid.Nil || id.String() != *target || *schema != "dev_stand" {
		return fmt.Errorf("exact dev_stand schema and canonical target-id UUID required")
	}
	if *phase != "scaffold" && *phase != "domain" && *phase != "verify" && *phase != "live" && *phase != "reference-names" {
		return fmt.Errorf("invalid phase")
	}
	dsn := os.Getenv("DEV_DATABASE_URL")
	if dsn == "" {
		return fmt.Errorf("DEV_DATABASE_URL required; DATABASE_URL is never used")
	}
	c, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		return fmt.Errorf("invalid DEV_DATABASE_URL")
	}
	c.ConnConfig.RuntimeParams["search_path"] = *schema
	c.MaxConns = 2
	c.ConnConfig.ConnectTimeout = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	pool, e := pgxpool.NewWithConfig(ctx, c)
	if e != nil {
		return fmt.Errorf("cannot initialize target database")
	}
	defer pool.Close()
	r := postgres.New(pool).WithExecutionProfile("local", "cohort").WithAuditRetentionDays(400)
	// Check connection before creating any secrets. DSN/password are never reported.
	if e = pool.Ping(ctx); e != nil {
		return fmt.Errorf("cannot connect to dev target")
	}
	if *phase == "live" {
		if *reader == "" || *liveWriter == "" || *liveRecipe == "" {
			return fmt.Errorf("live reader-role, live-writer-role and live-recipe-hash required")
		}
		var bindings []domain.DevLiveConnectorBinding
		if *liveSource != "" || *liveProfile != 0 {
			if *liveSource == "" || *liveProfile < 1 {
				return fmt.Errorf("live-source-id and positive live-source-profile-version required together")
			}
			bindings = append(bindings, domain.DevLiveConnectorBinding{SourceID: *liveSource, ProfileVersion: *liveProfile})
		}
		if e = r.PublishDevLiveViews(ctx, *target, *reader, *liveWriter, *liveRecipe, bindings...); e != nil {
			return e
		}
		return json.NewEncoder(w).Encode(struct {
			TargetID string `json:"target_id"`
			State    string `json:"state"`
			Recipe   string `json:"recipe_hash"`
		}{*target, "live_prepared", *liveRecipe})
	}
	if *phase == "reference-names" {
		result, e := referenceNamesPhase(ctx, r, p, *target, *out)
		if e != nil {
			return e
		}
		return json.NewEncoder(w).Encode(result)
	}
	creds, e := credentials(*out, p)
	if e != nil {
		return e
	}
	var result domain.DevSeedResult
	e = r.WithDevSeedLock(ctx, func() error {
		var e error
		if *phase == "scaffold" {
			result, e = r.ApplyDevScaffold(ctx, p, creds, *target)
			return e
		}
		result, e = r.DevSeedStatus(ctx, p, *target)
		if e != nil {
			return e
		}
		result, e = r.ApplyDevScaffold(ctx, p, creds, *target)
		if e != nil {
			return e
		}
		if *phase == "domain" && result.State != "ready" {
			client, e := bootstrap.NewDevDomainClient(r, creds)
			if e != nil {
				return e
			}
			result, e = service.PopulateDevDataset(ctx, p, client, r)
			if e != nil {
				return e
			}
		}
		if *phase == "domain" {
			result, e = r.DevSeedStatus(ctx, p, *target)
			if e != nil {
				return e
			}
		}
		if *phase == "verify" {
			if result.State != "ready" {
				return fmt.Errorf("domain phases incomplete")
			}
			return r.PublishDevReadViews(ctx, *target, *reader)
		}
		return nil
	})
	if e != nil {
		return e
	}
	return json.NewEncoder(w).Encode(result)
}
