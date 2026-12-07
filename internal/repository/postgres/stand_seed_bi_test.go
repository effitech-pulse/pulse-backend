package postgres

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"testing"
	"time"
)

func TestStandBIValidZeroAndMarkers(t *testing.T) {
	for _, tc := range []struct {
		channel string
		value   any
		want    string
	}{
		{"F_out", float64(0), "observed"}, {"Ia", float64(0), "observed"}, {"R_izol", float64(9999), "invalid_marker"}, {"F_out", float64(9999), "observed"}, {"Ia", nil, "null_value"},
	} {
		_, q := standBIValue(tc.channel, tc.value)
		if q != tc.want {
			t.Fatalf("%s %v: %s", tc.channel, tc.value, q)
		}
	}
}

func TestStandBIRegisteredQuarterHourGridDoesNotShrinkForGaps(t *testing.T) {
	epoch := time.Date(2026, 8, 10, 15, 45, 0, 0, time.UTC)
	cutoff := time.Date(2026, 11, 7, 15, 45, 0, 0, time.UTC)
	start := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	grid := standBIDayGrid(start, end, epoch, cutoff)
	if len(grid) != 90 || grid["2026-08-10"] != 9 || grid["2026-11-06"] != 24 || grid["2026-11-07"] != 510 {
		t.Fatalf("registered grid: first=%d regular=%d final=%d", grid["2026-08-10"], grid["2026-11-06"], grid["2026-11-07"])
	}
}

// TestStandBILatestSavedResultSQL uses only TEMP tables in an explicitly
// dedicated fixture DB; it exercises the production SQL and linked identity.
func TestStandBILatestSavedResultSQL(t *testing.T) {
	dsn := os.Getenv("PULSE_STAND_BI_RESULT_TEST_DSN")
	if dsn == "" {
		t.Skip("explicit isolated stand BI result fixture required")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("connect isolated result fixture")
	}
	defer conn.Close(ctx)
	var database string
	if err = conn.QueryRow(ctx, "SELECT current_database()").Scan(&database); err != nil || !strings.HasPrefix(database, "pulse_stand_bi_test_") {
		t.Fatal("isolated stand BI fixture required")
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `CREATE TEMP TABLE ml_run_snapshot(run_id integer,snapshot_id text,cohort_version text,created_at timestamptz,snapshot jsonb); CREATE TEMP TABLE manual_check(id text,well_id bigint,created_at timestamptz,result jsonb)`); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 8, 15, 45, 0, 0, time.UTC)
	cohortAt := t0.Add(time.Hour)
	asof := t0.Add(3 * time.Hour)
	outcomes := `{"outcomes":[{"app_well_id":1,"status":"scored","result":{"verdict":"norm"}},{"app_well_id":3,"status":"insufficient"},{"app_well_id":4,"status":"error"},{"app_well_id":5,"status":"scored","result":{"verdict":"norm"}},{"app_well_id":6,"status":"scored","result":{"verdict":"watch"}}]}`
	if _, err = tx.Exec(ctx, `INSERT INTO ml_run_snapshot VALUES(1,'actual-cohort-id','stand-fleet-v1',$1,$2::jsonb)`, cohortAt, outcomes); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		id      string
		well    int64
		at      time.Time
		verdict string
	}{
		{"new-alert", 1, t0.Add(2 * time.Hour), "alert"}, {"manual-only", 2, t0.Add(2 * time.Hour), "norm"},
		{"future", 5, asof.Add(time.Minute), "alert"}, {"old-manual", 6, t0, "alert"},
		{"manual-insufficient", 7, t0.Add(time.Minute), "insufficient"}, {"manual-error", 8, t0.Add(time.Minute), "error"},
	} {
		raw, _ := json.Marshal(map[string]string{"verdict": v.verdict})
		if _, err = tx.Exec(ctx, `INSERT INTO manual_check VALUES($1,$2,$3,$4::jsonb)`, v.id, v.well, v.at, raw); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readStandBIResultsTx(ctx, tx, asof)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		well                int64
		verdict, id, source string
		at                  time.Time
	}{
		{1, "alert", "new-alert", "saved_manual_check", t0.Add(2 * time.Hour)},
		{2, "norm", "manual-only", "saved_manual_check", t0.Add(2 * time.Hour)},
		{3, "insufficient", "actual-cohort-id", "saved_cohort_snapshot", cohortAt},
		{4, "error", "actual-cohort-id", "saved_cohort_snapshot", cohortAt},
		{5, "norm", "actual-cohort-id", "saved_cohort_snapshot", cohortAt},
		{6, "watch", "actual-cohort-id", "saved_cohort_snapshot", cohortAt},
		{7, "insufficient", "manual-insufficient", "saved_manual_check", t0.Add(time.Minute)},
		{8, "error", "manual-error", "saved_manual_check", t0.Add(time.Minute)},
	} {
		v, ok := got[want.well]
		if !ok || v.Verdict != want.verdict || v.ID == nil || *v.ID != want.id || v.CreatedAt == nil || !v.CreatedAt.Equal(want.at) || v.Provenance != want.source {
			t.Errorf("well %d: result %+v does not match linked saved result", want.well, v)
		}
	}
	if len(got) != 8 {
		t.Fatalf("unexpected saved result count: %d", len(got))
	}
}
