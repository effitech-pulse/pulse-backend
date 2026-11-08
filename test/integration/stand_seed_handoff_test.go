package integration

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// TestStandSeedDataHandoff is an explicit test-only exporter. It never uses a live locator,
// never replaces existing files or schemas, and leaves only its exact fixture in Data's DB.
func TestStandSeedDataHandoff(t *testing.T) {
	exportStandSeedHandoff(t, "STAND_SEED_TEST_HANDOFF_DIR", "/pulse_standseed_data_test")
}

func exportStandSeedHandoff(t *testing.T, dirEnv, expectedDB string) (*pgxpool.Pool, domain.StandSeedBinding) {
	t.Helper()
	dir := os.Getenv(dirEnv)
	if dir == "" {
		t.Skip("explicit private fixture export disabled")
	}
	u, e := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if e != nil || u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" || u.Port() != "56796" || u.Path != expectedDB {
		t.Fatal("exact own Data fixture database required")
	}
	info, e := os.Lstat(dir)
	if e != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		t.Fatal("fresh private0700 handoff directory required")
	}
	entries, e := os.ReadDir(dir)
	if e != nil || len(entries) != 0 {
		t.Fatal("handoff directory must be empty")
	}
	p, r, b := standUpstreamFixture(t, true)
	ctx := legacyResearchFixtureContext()
	names := []string{"stand_seed_ro_" + strings.ReplaceAll(uuid.NewString(), "-", ""), "stand_seed_rw_" + strings.ReplaceAll(uuid.NewString(), "-", "")}
	files := []string{"reader.dsn", "writer.dsn"}
	for i, name := range names {
		password := make([]byte, 32)
		if _, e = rand.Read(password); e != nil {
			t.Fatal("secure credential generation failed")
		}
		secret := hex.EncodeToString(password)
		var ddl string
		if e = p.QueryRow(ctx, `SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD %L',$1::text,$2::text)`, name, secret).Scan(&ddl); e != nil {
			t.Fatal("prepare isolated fixture role")
		}
		if _, e = p.Exec(ctx, ddl); e != nil {
			t.Fatal("create isolated fixture role")
		}
		clone := *u
		clone.User = url.UserPassword(name, secret)
		f, e := os.OpenFile(filepath.Join(dir, files[i]), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			t.Fatal("create private fixture locator")
		}
		_, e = f.WriteString(clone.String() + "\n")
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			t.Fatal("write private fixture locator")
		}
	}
	if e = r.PublishStandSeedUpstream(ctx, b.TargetID, names[0], names[1], b); e != nil {
		t.Fatal(e)
	}
	// Explicit DSNs are private; the binding/member map has no credentials.
	raw, e := json.MarshalIndent(struct {
		Binding    domain.StandSeedBinding `json:"binding"`
		ReaderRole string                  `json:"reader_role"`
		WriterRole string                  `json:"writer_role"`
	}{b, names[0], names[1]}, "", "  ")
	if e != nil {
		t.Fatal(e)
	}
	f, e := os.OpenFile(filepath.Join(dir, "binding.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	_, e = f.Write(raw)
	closeErr := f.Close()
	if e != nil || closeErr != nil {
		t.Fatal("write fixture binding")
	}
	for _, name := range names {
		var okay bool
		if e = p.QueryRow(ctx, `SELECT NOT rolsuper AND NOT rolbypassrls AND NOT rolcreatedb AND NOT rolcreaterole FROM pg_roles WHERE rolname=$1`, name).Scan(&okay); e != nil || !okay {
			t.Fatal("unsafe fixture role")
		}
	}
	return p, b
}
