package integration

import (
	"crypto/sha256"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestStandSeedNativeCapacityFences(t *testing.T) {
	for _, raw := range []string{"postgres://localhost:56679/pulse_dev", "postgres://localhost:56796/pulse_standseed_data_test", "postgres://localhost:56796/pulse_standseed_restore_test", "postgres://remote:56796/pulse_standseed_capacity_test", "postgres://127.0.0.1:56796/pulse_standseed_capacity_test?host=remote"} {
		if capacityDSNAllowed(raw) {
			t.Fatal("foreign database accepted")
		}
	}
	if !capacityDSNAllowed("postgres://127.0.0.1:56796/pulse_standseed_capacity_test") {
		t.Fatal("own capacity database refused")
	}
	for _, raw := range []string{"https://127.0.0.1:48123", "http://localhost:48123", "http://127.0.0.1:48123/v1/stream", "http://user@127.0.0.1:48123", "http://127.0.0.1:48123?q=x"} {
		if _, e := capacityLoopback(raw); e == nil {
			t.Fatal("ambiguous native route accepted", raw)
		}
	}
	if got, e := capacityLoopback("http://127.0.0.1:48123"); e != nil || got != "127.0.0.1:48123" {
		t.Fatal(got, e)
	}
}

func TestStandSeedNativeCapacityRejectsUnsafeDSNEndpoints(t *testing.T) {
	for name, suffix := range map[string]string{
		"foreign fallback":      "?host=127.0.0.1,foreign.example&port=56796,56796",
		"foreign fallback port": "?host=127.0.0.1,127.0.0.1&port=56796,56679",
		"database override":     "?dbname=pulse_dev",
		"credential override":   "?user=another_role",
		"fragment":              "#ignored",
	} {
		t.Run(name, func(t *testing.T) {
			if capacityDSNAllowed("postgres://127.0.0.1:56796/pulse_standseed_capacity_test" + suffix) {
				t.Fatal("unsafe operator DSN accepted")
			}
		})
	}
	if capacityDSNAllowed("postgres://localhost:56796/pulse_standseed_capacity_test") {
		t.Fatal("nonliteral host accepted")
	}
}

func TestStandSeedHandoffDSNFences(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGSERVICEFILE", "")
	for _, db := range []string{"/pulse_standseed_data_test", "/pulse_standseed_capacity_test"} {
		t.Run(db, func(t *testing.T) {
			base := "postgres://fixture:secret@127.0.0.1:56796" + db
			for _, suffix := range []string{"", "?sslmode=disable", "?sslmode=prefer", "?sslmode=allow", "?sslmode=require&connect_timeout=5"} {
				if !standSeedDSNAllowed(base+suffix, db) {
					t.Fatal("own explicit URI or same-endpoint TLS fallback refused")
				}
			}
			// Prove this positive case exercises actual pgx TLS fallback creation.
			config, err := pgxpool.ParseConfig(base + "?sslmode=prefer")
			if err != nil || len(config.ConnConfig.Fallbacks) == 0 {
				t.Fatal("expected pgx TLS fallback")
			}
			for name, raw := range map[string]string{
				"direct query host":     base + "?host=foreign.example",
				"foreign fallback host": base + "?host=127.0.0.1,foreign.example&port=56796,56796",
				"foreign fallback port": base + "?host=127.0.0.1,127.0.0.1&port=56796,56679",
				"socket override":       base + "?host=%2Ftmp",
				"query database":        base + "?dbname=pulse_dev",
				"query user":            base + "?user=foreign_role",
				"query password":        base + "?password=override",
				"service":               base + "?service=foreign",
				"service file":          base + "?servicefile=%2Ftmp%2Fforeign",
				"runtime override":      base + "?options=-csearch_path%3Dforeign",
				"duplicate query":       base + "?sslmode=disable&sslmode=prefer",
				"bad escape":            base + "?sslmode=%zz",
				"invalid query":         base + "?sslmode=disable;host=foreign",
				"fragment":              base + "#foreign",
				"wrong scheme":          "http://127.0.0.1:56796" + db,
				"nonliteral host":       "postgres://localhost:56796" + db,
				"foreign host":          "postgres://foreign.example:56796" + db,
				"foreign port":          "postgres://127.0.0.1:56679" + db,
				"wrong database":        "postgres://127.0.0.1:56796/pulse_dev",
				"encoded path":          "postgres://127.0.0.1:56796/%70" + strings.TrimPrefix(db, "/p"),
			} {
				t.Run(name, func(t *testing.T) {
					if standSeedDSNAllowed(raw, db) {
						t.Fatal("unsafe exporter DSN accepted")
					}
				})
			}
			for _, env := range []string{"PGSERVICE", "PGSERVICEFILE"} {
				t.Run(env, func(t *testing.T) {
					t.Setenv(env, "foreign")
					if standSeedDSNAllowed(base, db) {
						t.Fatal("ambient service override accepted")
					}
				})
			}
		})
	}
	if standSeedDSNAllowed("postgres://127.0.0.1:56796/pulse_dev", "/pulse_dev") {
		t.Fatal("unapproved test database accepted")
	}
}

func TestStandSeedNativeCapacityMetricsRequireNewRowsAndStrictBudgets(t *testing.T) {
	pages := []capacityPage{{Accepted: 15000, FetchMS: 100, CommitMS: 1000, BodyBytes: 100}, {Accepted: 15000, Duplicates: 1000, FetchMS: 200, CommitMS: 2000, BodyBytes: 200}}
	if why := capacityPerformance(pages, 30000, 100); len(why) != 0 {
		t.Fatal(why)
	}
	for _, tc := range []struct {
		name    string
		pages   []capacityPage
		rows    int64
		elapsed float64
		reason  string
	}{
		{"only duplicates", pages, 0, 100, "new_rows"},
		{"slow net", pages, 30000, 121, "net_rate"},
		{"commit boundary", []capacityPage{{FetchMS: 100, CommitMS: 4000, BodyBytes: 100}}, 30000, 100, "commit_p95"},
		{"fetch boundary", []capacityPage{{FetchMS: 15000, CommitMS: 100, BodyBytes: 100}}, 30000, 100, "fetch_p95"},
		{"body boundary", []capacityPage{{FetchMS: 100, CommitMS: 100, BodyBytes: 6291456}}, 30000, 100, "body_size"},
		{"partial failure", []capacityPage{{ErrorCode: "collection_failed", FetchMS: 100, CommitMS: 100, BodyBytes: 100}}, 30000, 100, "page_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if why := strings.Join(capacityPerformance(tc.pages, tc.rows, tc.elapsed), ","); !strings.Contains(why, tc.reason) {
				t.Fatal(why)
			}
		})
	}
	if got := capacityP95([]float64{4, 1, 3, 2}); got != 4 {
		t.Fatal("nearest rank p95", got)
	}
}

func TestStandSeedNativeCapacityForecastIncludesFixedTablesAndReserves(t *testing.T) {
	f, e := capacityForecast(30000, 30000, 30000000, 30000000, 1000, 2000, 100000000000)
	if e != nil {
		t.Fatal(e)
	}
	// Both deltas include heap/all indexes/TOAST and the post-ACK upstream footprint.
	want := int64(11599200000) + 1350 + 2000 + 2*(1<<30) + 2*(512<<20) + 2*(1<<30) + 8*(1<<30)
	if f.RequiredBytes != want || !f.Fits || f.TransientKeysPerCopy != 4296000 {
		t.Fatal(f, want)
	}
	if _, e = capacityForecast(30000, 30000, 30000000, 30000000, 1000, math.MaxInt64, math.MaxInt64); e == nil {
		t.Fatal("overflowed disk evidence accepted")
	}
	if _, e = capacityForecast(0, 30000, 30000000, 30000000, 1000, 2000, 100000000000); e == nil {
		t.Fatal("missing new-row denominator accepted")
	}
	f, e = capacityForecast(30000, 30000, 30000000, 30000000, 1000, 2000, want-1)
	if e != nil || f.Fits {
		t.Fatal("insufficient disk accepted", f, e)
	}
}

func TestStandSeedNativeCapacityPrivateEvidenceIsExclusive(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "receipt.json")
	if e := capacityWritePrivate(path, map[string]int{"rows": 30000}); e != nil {
		t.Fatal(e)
	}
	if e := capacityWritePrivate(path, map[string]int{"rows": 0}); e == nil {
		t.Fatal("receipt overwritten")
	}
	var got map[string]int
	if digest, e := capacityReadPrivate(path, &got); e != nil || !capacitySHA.MatchString(digest) || got["rows"] != 30000 {
		t.Fatal(got, e)
	}
	link := filepath.Join(dir, "symlink.json")
	if e := os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	if _, e := capacityReadPrivate(link, &got); e == nil {
		t.Fatal("symlink evidence accepted")
	}
	if e := os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := capacityReadPrivate(path, &got); e == nil {
		t.Fatal("nonprivate evidence accepted")
	}
}

func TestStandSeedNativeCapacityBodyEvidenceCountsActualReads(t *testing.T) {
	p := &capacityPage{}
	body := &capacityBody{ReadCloser: io.NopCloser(strings.NewReader("abc")), page: p, digest: sha256.New()}
	if _, e := io.Copy(io.Discard, body); e != nil {
		t.Fatal(e)
	}
	if e := body.Close(); e != nil {
		t.Fatal(e)
	}
	if p.BodyBytes != 3 || p.BodySHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(p)
	}
}

func TestStandSeedNativeCapacityFailureDoesNotHideUnaccountedProgress(t *testing.T) {
	beforeAt := time.Date(2026, 8, 10, 15, 45, 0, 0, time.UTC)
	afterAt := beforeAt.Add(time.Hour)
	before := capacitySnapshot{Cursor: &beforeAt, OperationalRows: 1000}
	after := capacitySnapshot{Cursor: &afterAt, OperationalRows: 2000}
	pages := []capacityPage{{Accepted: 1000, CursorAfter: &afterAt}, {ErrorCode: "fetch_failed"}}
	if !capacityProgressAccounted(before, after, pages) {
		t.Fatal("known committed page before failure was lost")
	}
	after.OperationalRows++
	if capacityProgressAccounted(before, after, pages) {
		t.Fatal("unaccounted persisted row hidden")
	}
	after.OperationalRows = 2000
	jump := afterAt.Add(time.Hour)
	after.Cursor = &jump
	if capacityProgressAccounted(before, after, pages) {
		t.Fatal("unaccounted cursor jump hidden")
	}
}

func TestStandSeedCapacityForecastChecksEachLogicalCopy(t *testing.T) {
	f, e := capacityForecast(30000, 30000, 30000000, 60000000, 1000, 2000, 100000000000)
	if e != nil || f.Fits || f.CopiesWithinCap || f.UpstreamProjectedBytes != 8592000000 || f.OperationalProjectedBytes != 4296000000 {
		t.Fatal("independent6GiBcopy cap ignored", f, e)
	}
}
