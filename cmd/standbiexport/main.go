// Standbiexport пишет только новый private snapshot, приложение читает RO.
package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

type entry struct {
	Path   string `json:"path"`
	Rows   int    `json:"rows"`
	SHA256 string `json:"sha256"`
}
type budgetWriter struct {
	writer io.Writer
	total  *int64
}

func (w budgetWriter) Write(p []byte) (int, error) {
	if *w.total+int64(len(p)) > 512<<20 {
		return 0, fmt.Errorf("BI compressed byte budget")
	}
	n, e := w.writer.Write(p)
	*w.total += int64(n)
	return n, e
}

type stream struct {
	file  *os.File
	zip   *gzip.Writer
	sum   interface{ Sum([]byte) []byte }
	count int
}

func run() error {
	var target, recipe, asof, source, session, output string
	flag.StringVar(&target, "target", "", "Registered target UUID")
	flag.StringVar(&recipe, "recipe-sha256", "", "Registered recipe SHA256")
	flag.StringVar(&asof, "as-of", "", "Fresh actual export wall-clock UTC, not recipe T0")
	flag.StringVar(&source, "retained-source", "", "Existing retained100 telemetry source ID")
	flag.StringVar(&session, "session-file", "", "Private operator session token file")
	flag.StringVar(&output, "output", "", "New private output directory")
	flag.Parse()
	at, e := time.Parse(time.RFC3339, asof)
	if e != nil {
		return fmt.Errorf("invalid as-of")
	}
	token, e := readSession(session)
	if e != nil {
		return e
	}

	digest := sha256.Sum256(token)
	if output == "" || !filepath.IsAbs(output) {
		return fmt.Errorf("absolute output required")
	}
	if e = os.Mkdir(output, 0700); e != nil {
		return fmt.Errorf("new output directory required")
	}
	dsn := os.Getenv("STAND_BI_DATABASE_URL")
	if dsn == "" {
		return fmt.Errorf("STAND_BI_DATABASE_URL required")
	}
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		return fmt.Errorf("invalid database configuration")
	}
	cfg.MaxConns = 2
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand,public"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return fmt.Errorf("database unavailable")
	}
	defer pool.Close()
	streams := map[string]*stream{}
	files := map[string]entry{}
	names := []string{"wells_registry", "well_risk_latest", "telemetry_hourly", "telemetry_coverage_daily", "telemetry_freshness", "daily_flow", "operating_daily", "equipment_current", "work_history"}
	defer func() {
		for _, s := range streams {
			s.zip.Close()
			s.file.Close()
		}
	}()
	var compressed int64
	for _, name := range names {
		f, e := os.OpenFile(filepath.Join(output, name+".ndjson.gz"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		hash := sha256.New()
		z := gzip.NewWriter(budgetWriter{writer: io.MultiWriter(f, hash), total: &compressed})
		streams[name] = &stream{file: f, zip: z, sum: hash}
	}
	total := 0
	manifest, e := postgres.New(pool).ReadStandSeedBISnapshot(ctx, postgres.StandBISnapshotRequest{TargetID: target, RecipeSHA256: recipe, SessionSHA256: hex.EncodeToString(digest[:]), RetainedSourceID: source, AsOf: at}, func(name string, row json.RawMessage) error {
		s := streams[name]
		if s == nil || len(row) > 16384 || total >= 6000000 {
			return fmt.Errorf("snapshot row bound")
		}
		if _, e := s.zip.Write(append(row, '\n')); e != nil {
			return e
		}
		s.count++
		total++
		return nil
	})
	if e != nil {
		return fmt.Errorf("stand BI snapshot rejected: %w", e)
	}
	var size int64
	for name, s := range streams {
		if e = s.zip.Close(); e != nil {
			return e
		}
		if e = s.file.Sync(); e != nil {
			return e
		}
		info, e := s.file.Stat()
		if e != nil {
			return e
		}
		size += info.Size()
		if size > 512<<20 {
			return fmt.Errorf("snapshot exceeds BI budget")
		}
		if e = s.file.Close(); e != nil {
			return e
		}
		files[name] = entry{Path: name + ".ndjson.gz", Rows: s.count, SHA256: hex.EncodeToString(s.sum.Sum(nil))}
	}
	value := struct {
		postgres.StandBISnapshot
		Files map[string]entry `json:"files"`
	}{manifest, files}
	path := filepath.Join(output, "manifest.json")
	pending := filepath.Join(output, ".manifest.pending")
	f, e := os.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	e = json.NewEncoder(f).Encode(value)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if e = os.Rename(pending, path); e != nil {
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]string{"manifest_path": path, "snapshot_id": manifest.SnapshotID})
}
func main() {
	if e := run(); e != nil {
		slog.Error("stand BI export failed", "error_code", "export_rejected")
		os.Exit(1)
	}
}

func readSession(path string) ([]byte, error) {
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, fmt.Errorf("private session file required")
	}
	defer f.Close()
	stat, e := f.Stat()
	if e != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0077 != 0 || stat.Size() < 1 || stat.Size() > 128 {
		return nil, fmt.Errorf("private bounded session file required")
	}
	token, e := io.ReadAll(io.LimitReader(f, 129))
	if e != nil || len(token) < 1 || len(token) > 128 {
		return nil, fmt.Errorf("invalid session file")
	}
	return token, nil
}
