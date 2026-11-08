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
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

// standSeedDSNAllowed fences both exporters before any pool or query. Only TLS mode
// and connection timeout may be supplied in the URI query; endpoint, credentials,
// service-file and runtime overrides must not survive into exported role locators.
func standSeedDSNAllowed(raw, expectedDB string) bool {
	if expectedDB != "/pulse_standseed_app_role_test" && expectedDB != "/pulse_standseed_storage_data_test" && expectedDB != "/pulse_standseed_data_test" && expectedDB != "/pulse_standseed_capacity_test" {
		return false
	}
	if os.Getenv("PGSERVICE") != "" || os.Getenv("PGSERVICEFILE") != "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" || u.Port() != "56796" || u.Path != expectedDB || u.RawPath != "" || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	for key, values := range query {
		if (key != "sslmode" && key != "connect_timeout") || len(values) != 1 || values[0] == "" {
			return false
		}
	}
	config, err := pgxpool.ParseConfig(raw)
	if err != nil {
		return false
	}
	conn := config.ConnConfig
	if conn.Host != "127.0.0.1" || conn.Port != 56796 || conn.Database != strings.TrimPrefix(expectedDB, "/") {
		return false
	}
	// sslmode=prefer/allow may add a plaintext/TLS fallback to the same endpoint.
	for _, fallback := range conn.Fallbacks {
		if fallback == nil || fallback.Host != "127.0.0.1" || fallback.Port != 56796 {
			return false
		}
	}
	return true
}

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
	rawDSN := os.Getenv("TEST_DATABASE_URL")
	if !standSeedDSNAllowed(rawDSN, expectedDB) {
		t.Fatal("exact own Data fixture database required")
	}
	u, _ := url.Parse(rawDSN) // Parsed successfully by the admission guard above.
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
		StorageLayout string                  `json:"storage_layout"`
		Binding       domain.StandSeedBinding `json:"binding"`
		ReaderRole    string                  `json:"reader_role"`
		WriterRole    string                  `json:"writer_role"`
	}{capacityStorageLayout, b, names[0], names[1]}, "", "  ")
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

// Fresh revised-layout handoff never touches the preserved original Data fixture.
func TestStandSeedStorageDataHandoff(t *testing.T) {
	exportStandSeedHandoff(t, "STAND_SEED_STORAGE_HANDOFF_DIR", "/pulse_standseed_storage_data_test")
}

// Reapply only the exact revised-layout private fixture; no migration, reset or role replacement.
func TestStandSeedStorageDataRepublish(t *testing.T) {
	if os.Getenv("STAND_SEED_STORAGE_REPUBLISH") != "1" {
		t.Skip("explicit storage fixture republish disabled")
	}
	raw := os.Getenv("TEST_DATABASE_URL")
	if !standSeedDSNAllowed(raw, "/pulse_standseed_storage_data_test") {
		t.Fatal("exact fresh storage test database required")
	}
	var h capacityHandoff
	digest, e := capacityReadPrivate(filepath.Join(os.Getenv("STAND_SEED_STORAGE_HANDOFF_DIR"), "binding.json"), &h)
	if e != nil || digest != os.Getenv("STAND_SEED_TEST_BINDING_SHA256") || h.StorageLayout != capacityStorageLayout {
		t.Fatal("private storage fixture identity required")
	}
	ctx := legacyResearchFixtureContext()
	cfg, e := pgxpool.ParseConfig(raw)
	if e != nil {
		t.Fatal("fixture config")
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	p, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal("fixture pool")
	}
	defer p.Close()
	if e = postgres.New(p).PublishStandSeedUpstream(ctx, h.Binding.TargetID, h.ReaderRole, h.WriterRole, h.Binding); e != nil {
		t.Fatal("fixture exact republish", e)
	}
}
