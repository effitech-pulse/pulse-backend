// demoseed создаёт только явно выбранный синтетический демонстрационный набор.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(parent context.Context, args []string, out io.Writer) error {
	options := domain.DefaultDemoSeedOptions()
	flags := flag.NewFlagSet("demoseed", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	apply := flags.Bool("apply", false, "write explicitly selected demo database")
	schema := flags.String("schema", "", "dedicated migrated target schema (required for apply)")
	credentialsPath := flags.String("credentials-out", "", "private JSON credential file (required for apply)")
	timeout := flags.Duration("timeout", 30*time.Minute, "apply timeout")
	flags.StringVar(&options.StartDate, "start-date", options.StartDate, "inclusive Moscow date")
	flags.StringVar(&options.EndDate, "end-date", options.EndDate, "exclusive Moscow date")
	flags.Int64Var(&options.Seed, "seed", options.Seed, "deterministic telemetry seed")
	flags.IntVar(&options.WellsPerDepartment, "wells-per-department", options.WellsPerDepartment, "wells in each of six departments")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("invalid arguments; see docs/demo-seed.md")
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	p, err := service.PlanDemoSeed(options)
	if err != nil {
		return err
	}
	if !*apply {
		return json.NewEncoder(out).Encode(p)
	}
	if *timeout <= 0 || *timeout > 2*time.Hour {
		return fmt.Errorf("timeout must be positive and at most 2h")
	}
	if !regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`).MatchString(*schema) || *schema == "public" || *schema == "information_schema" || len(*schema) >= 3 && (*schema)[:3] == "pg_" {
		return fmt.Errorf("apply requires explicit dedicated --schema")
	}
	if *credentialsPath == "" {
		return fmt.Errorf("apply requires --credentials-out")
	}
	// Не загружать .env и не обращаться к DATABASE_URL даже при явном apply.
	target := os.Getenv("DEMO_DATABASE_URL")
	if target == "" {
		return fmt.Errorf("apply requires separate explicit DEMO_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(target)
	if err != nil {
		return fmt.Errorf("invalid DEMO_DATABASE_URL")
	}
	cfg.MaxConns = 2
	cfg.ConnConfig.ConnectTimeout = 10 * time.Second
	cfg.ConnConfig.RuntimeParams["search_path"] = *schema
	cfg.ConnConfig.RuntimeParams["timezone"] = "Europe/Moscow"
	ctx, cancel := context.WithTimeout(parent, *timeout)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("cannot open demo database")
	}
	defer pool.Close()
	credentials, _, err := credentialsFile(*credentialsPath)
	if err != nil {
		return err
	}
	result, err := service.ApplyDemoSeed(ctx, postgres.New(pool), p, credentials)
	if err != nil {
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) {
			return fmt.Errorf("demo apply failed in PostgreSQL; check explicit migration and dedicated pristine schema")
		}
		if ctx.Err() != nil {
			return fmt.Errorf("demo apply canceled: %w", ctx.Err())
		}
		return fmt.Errorf("demo apply failed: %w", err)
	}
	return json.NewEncoder(out).Encode(result)
}

// credentialsFile публикует полностью записанный0600 файл атомарным Link,
// никогда не заменяет/удаляет published credentials, даже при неизвестном COMMIT.
// Конкурирующие создатели читают одни и те же уже опубликованные байты.
func credentialsFile(path string) (credentials []domain.DemoCredential, created bool, err error) {
	if _, err = os.Lstat(path); err == nil {
		return readCredentials(path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("cannot inspect demo credentials path")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".demoseed-credentials-*")
	if err != nil {
		return nil, false, fmt.Errorf("cannot stage demo credentials")
	}
	private := f.Name()
	defer os.Remove(private)
	defer f.Close()
	for _, login := range service.DemoLogins() {
		secret := make([]byte, 24)
		if _, err = rand.Read(secret); err != nil {
			return nil, false, fmt.Errorf("cannot generate demo credentials")
		}
		credentials = append(credentials, domain.DemoCredential{Login: login, Password: base64.RawURLEncoding.EncodeToString(secret)})
	}
	if err = json.NewEncoder(f).Encode(credentials); err != nil {
		return nil, false, fmt.Errorf("cannot stage demo credentials JSON")
	}
	if err = f.Sync(); err != nil {
		return nil, false, fmt.Errorf("cannot sync demo credentials")
	}
	if err = f.Close(); err != nil {
		return nil, false, fmt.Errorf("cannot close staged demo credentials")
	}
	if err = os.Link(private, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return readCredentials(path)
		}
		return nil, false, fmt.Errorf("cannot publish demo credentials without overwrite")
	}
	// Сохраняем имя в каталоге до обращения к БД. При ошибке published файл остаётся.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, true, fmt.Errorf("cannot open demo credentials directory")
	}
	defer dir.Close()
	if err = dir.Sync(); err != nil {
		return nil, true, fmt.Errorf("cannot sync demo credentials directory; published credentials retained")
	}
	return credentials, true, nil
}

func readCredentials(path string) (credentials []domain.DemoCredential, created bool, err error) {
	// O_NOFOLLOW и fstat закрывают подмену последнего компонента symlink-ом.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, false, fmt.Errorf("cannot safely open existing credentials")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, false, fmt.Errorf("existing credentials must be a regular 0600 file")
	}
	decoder := json.NewDecoder(io.LimitReader(f, 65537))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&credentials); err != nil {
		return nil, false, fmt.Errorf("invalid existing credentials JSON")
	}
	if err = decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, false, fmt.Errorf("invalid trailing credentials data")
	}
	return credentials, false, nil
}
