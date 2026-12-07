package integration

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestStandSeedFixturesHavePrivateDatabases защищает родительскую БД от общих fixture namespace.
func TestStandSeedFixturesHavePrivateDatabases(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var parent, owner string
	if err = admin.QueryRow(ctx, "SELECT current_database(),session_user::text").Scan(&parent, &owner); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, name := range []string{"first", "second"} {
		var database string
		t.Run(name, func(t *testing.T) {
			pool, _, _ := standUpstreamFixture(t)
			var login string
			if err := pool.QueryRow(ctx, "SELECT current_database(),session_user::text").Scan(&database, &login); err != nil {
				t.Fatal(err)
			}
			if database == parent || seen[database] {
				t.Fatalf("fixture shares parent/previous database: %s", database)
			}
			if login != owner {
				t.Fatalf("fixture changed supplied SQL login: %s", login)
			}
			seen[database] = true
		})
		if database != "" && database != parent {
			var remains bool
			if err := admin.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname=$1)", database).Scan(&remains); err != nil || remains {
				t.Fatal("owned fixture database was not removed", err)
			}
		}
	}
}

// TestStandFixturePreservesParentNamespace запрещает fixtures трогать чужие схемы.
func TestStandFixturePreservesParentNamespace(t *testing.T) {
	parentDSN := standPrivateTestDatabase(t)
	t.Setenv("TEST_DATABASE_URL", parentDSN)
	ctx := context.Background()
	parent, err := pgxpool.New(ctx, parentDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if _, err = parent.Exec(ctx, "CREATE SCHEMA dev_stand; CREATE TABLE dev_stand.foreign_sentinel(value integer); INSERT INTO dev_stand.foreign_sentinel VALUES(41)"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"upstream", "live"} {
		t.Run(name, func(t *testing.T) {
			if name == "upstream" {
				standUpstreamFixture(t)
			} else {
				devLiveFixture(t)
			}
		})
		var value int
		if err := parent.QueryRow(ctx, "SELECT value FROM dev_stand.foreign_sentinel").Scan(&value); err != nil || value != 41 {
			t.Fatal("fixture changed another database's namespace", err, value)
		}
	}
}
