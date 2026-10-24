package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func demoCredentials() []domain.DemoCredential {
	out := []domain.DemoCredential{}
	for _, login := range service.DemoLogins() {
		out = append(out, domain.DemoCredential{Login: login, Password: "secure-demo-password-" + login})
	}
	return out
}

func TestDemoSeedYearAndAuthority(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	r := postgres.New(pool)
	p, err := service.PlanDemoSeed(domain.DefaultDemoSeedOptions())
	if err != nil {
		t.Fatal(err)
	}
	creds := demoCredentials()
	result, err := service.ApplyDemoSeed(ctx, r, p, creds)
	if err != nil {
		t.Fatal(err)
	}
	if result.Measurements < 510000 || result.NoOp {
		t.Fatal(result)
	}
	for login, want := range map[string]int{"demo.admin": 60, "demo.leader.a": 40, "demo.leader.b": 20, "demo.tech.a1": 10, "demo.tech.a2": 10, "demo.tech.a3": 10, "demo.tech.a4": 10, "demo.tech.b1": 10, "demo.tech.b2": 10, "demo.viewer.b1": 10} {
		var id int64
		var hash string
		if err = pool.QueryRow(ctx, "SELECT id,password_hash FROM auth_user WHERE login=$1", login).Scan(&id, &hash); err != nil {
			t.Fatal(err)
		}
		if err = bcrypt.CompareHashAndPassword([]byte(hash), []byte("secure-demo-password-"+login)); err != nil {
			t.Fatal(err)
		}
		a, e := r.Authorization(ctx, id)
		if e != nil {
			t.Fatal(e)
		}
		visible, e := r.Wells(domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authenticated: true, Authorization: &a}), false)
		if e != nil || len(visible) != want {
			t.Fatal(login, len(visible), e)
		}
		if login == "demo.viewer.b1" && a.Require("incidents.create") == nil {
			t.Fatal("viewer can write")
		}
		if login == "demo.leader.b" && a.Require("access.manage_global") == nil {
			t.Fatal("leader global admin")
		}
	}
	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	access = access.WithRBACMode(domain.RBACEnforce)
	snapshots := map[string]domain.AuthorizationSnapshot{}
	for _, credential := range creds {
		_, token, e := access.Login(ctx, credential.Login, credential.Password, credential.Login)
		if e != nil {
			t.Fatal(credential.Login, e)
		}
		principal, e := access.Identify(ctx, token)
		if e != nil || principal.Authorization == nil {
			t.Fatal(e)
		}
		snapshots[credential.Login] = *principal.Authorization
		if e = access.Logout(ctx, token); e != nil {
			t.Fatal(e)
		}
		if _, e = access.Identify(ctx, token); e == nil {
			t.Fatal("logged-out session remained valid")
		}
	}
	for _, pair := range [][2]string{{"demo.leader.a", "demo.tech.a1"}, {"demo.leader.b", "demo.tech.b1"}, {"demo.leader.b", "demo.viewer.b1"}} {
		if !snapshots[pair[0]].CanManageAccount(snapshots[pair[1]]) {
			t.Fatal("leader cannot manage", pair)
		}
	}
	if snapshots["demo.leader.a"].CanManageAccount(snapshots["demo.tech.b1"]) {
		t.Fatal("cross-team management")
	}
	var actors, ml, shops int
	var first, last time.Time
	if err = pool.QueryRow(ctx, "SELECT count(DISTINCT actor),min(ts),max(ts) FROM action_log").Scan(&actors, &first, &last); err != nil {
		t.Fatal(err)
	}
	if actors != 10 || last.Sub(first) < 360*24*time.Hour {
		t.Fatal(actors, first, last)
	}
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM ml_run").Scan(&ml)
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM department").Scan(&shops)
	if ml != 0 || shops != 6 {
		t.Fatal(ml, shops)
	}
	result, err = service.ApplyDemoSeed(ctx, r, p, creds)
	if err != nil || !result.NoOp {
		t.Fatal(result, err)
	}
	o := p.Options
	o.Seed++
	different, _ := service.PlanDemoSeed(o)
	if _, err = service.ApplyDemoSeed(ctx, r, different, creds); err == nil {
		t.Fatal("conflict accepted")
	}
	if err = r.WithAuditRetentionDays(400).RecordAudit(ctx, "new", "POST", "/new", 200); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM action_log WHERE ts < now()-interval '300 days'").Scan(&count); err != nil || count == 0 {
		t.Fatal(count, err)
	}
}

func TestDemoSeedGuardRollbackAndRetention(t *testing.T) {
	t.Run("foreign", func(t *testing.T) {
		pool := testDB(t)
		ctx := context.Background()
		if _, err := pool.Exec(ctx, "INSERT INTO department(id,name) VALUES(42,'foreign')"); err != nil {
			t.Fatal(err)
		}
		p, _ := service.PlanDemoSeed(domain.DefaultDemoSeedOptions())
		if _, e := service.ApplyDemoSeed(ctx, postgres.New(pool), p, demoCredentials()); e == nil {
			t.Fatal("foreign accepted")
		}
		var n int
		_ = pool.QueryRow(ctx, "SELECT count(*) FROM department").Scan(&n)
		if n != 1 {
			t.Fatal(n)
		}
	})
	t.Run("rollback", func(t *testing.T) {
		pool := testDB(t)
		ctx := context.Background()
		_, err := pool.Exec(ctx, `CREATE FUNCTION reject_demo() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected failure'; END $$; CREATE TRIGGER reject_demo BEFORE INSERT ON telemetry_measurement FOR EACH ROW EXECUTE FUNCTION reject_demo()`)
		if err != nil {
			t.Fatal(err)
		}
		o := domain.DefaultDemoSeedOptions()
		o.EndDate = "2025-10-25"
		p, _ := service.PlanDemoSeed(o)
		if _, err = service.ApplyDemoSeed(ctx, postgres.New(pool), p, demoCredentials()); err == nil {
			t.Fatal("fault accepted")
		}
		var n int
		_ = pool.QueryRow(ctx, "SELECT count(*) FROM auth_user").Scan(&n)
		if n != 0 {
			t.Fatal(n)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		pool := testDB(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		p, _ := service.PlanDemoSeed(domain.DefaultDemoSeedOptions())
		if _, e := service.ApplyDemoSeed(ctx, postgres.New(pool), p, demoCredentials()); e == nil {
			t.Fatal("cancel accepted")
		}
	})
	for _, days := range []int{7, 400} {
		t.Run(fmt.Sprint(days), func(t *testing.T) {
			pool := testDB(t)
			ctx := context.Background()
			_, err := pool.Exec(ctx, "INSERT INTO action_log(ts,actor,method,path,status_code) VALUES(now()-interval '365 days','old','POST','/old',200)")
			if err != nil {
				t.Fatal(err)
			}
			if err = postgres.New(pool).WithAuditRetentionDays(days).RecordAudit(ctx, "new", "POST", "/new", 200); err != nil {
				t.Fatal(err)
			}
			var n int
			_ = pool.QueryRow(ctx, "SELECT count(*) FROM action_log WHERE actor='old'").Scan(&n)
			want := 0
			if days == 400 {
				want = 1
			}
			if n != want {
				t.Fatal(n, want)
			}
		})
	}
}

func TestDemoCancelDuringStreamingRollsBack(t *testing.T) {
	pool := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := domain.DefaultDemoSeedOptions()
	o.EndDate = "2025-10-25"
	p, _ := service.PlanDemoSeed(o)
	profiles := make([]domain.DemoWellProfile, p.Wells)
	for i := range profiles {
		profiles[i] = service.DemoProfile(p, i)
	}
	_, err := postgres.New(pool).ApplyDemoSeed(ctx, p, demoCredentials(), profiles, func(ctx context.Context, w int, emit func(domain.DemoMeasurement) error) error {
		count := 0
		return service.StreamDemoTelemetry(ctx, p, w, func(m domain.DemoMeasurement) error {
			count++
			if count == 10 {
				cancel()
			}
			return emit(m)
		})
	})
	if err == nil {
		t.Fatal("midstream cancellation accepted")
	}
	var users, points int
	if err = pool.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM auth_user),(SELECT count(*) FROM telemetry_measurement)").Scan(&users, &points); err != nil || users != 0 || points != 0 {
		t.Fatal(users, points, err)
	}
}
