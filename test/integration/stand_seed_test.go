package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func standSeedCaptureInput(t *testing.T, ctx context.Context, r *postgres.Repository, version string, wells []domain.Well) domain.FundCapture {
	t.Helper()
	type binding struct {
		ID       int64
		UnitekID *int64
		ArmitsID *int64
		Revision int64
	}
	rows := []binding{}
	ids := []int64{}
	for _, w := range wells {
		rows = append(rows, binding{w.ID, w.UnitekID, w.ArmitsID, w.Revision})
		ids = append(ids, w.ID)
	}
	raw, e := json.Marshal(rows)
	if e != nil {
		t.Fatal(e)
	}
	h := sha256.Sum256(raw)
	return domain.FundCapture{Version: version, ExpectedCount: len(ids), WellIDs: ids, ExpectedBindingSHA256: hex.EncodeToString(h[:])}
}
func TestStandSeedFund1000AndAggregate1100(t *testing.T) {
	p := testDB(t)
	ctx := legacyResearchFixtureContext()
	r := postgres.New(p)
	wells := []domain.Well{}
	for i := 0; i < 1100; i++ {
		u := int64(-920000 - i)
		w, e := r.CreateWell(ctx, domain.Well{UnitekID: &u, ArmitsID: &u, NGDU: 0, Department: 0, FundType: "operational", Active: true})
		if e != nil {
			t.Fatal(e)
		}
		wells = append(wells, w)
	}
	for _, n := range []int{100, 1000, 1100} {
		in := standSeedCaptureInput(t, ctx, r, fmt.Sprintf("fund-%d", n), wells[:n])
		c, e := r.CaptureFund(ctx, in)
		if e != nil {
			t.Fatal(n, e)
		}
		if c.ExpectedCount != n {
			t.Fatal("count not persisted")
		}
		scope, e := service.NewFundScope(ctx, r, c.Version)
		if e != nil {
			t.Fatal(e)
		}
		if _, w, e := scope.Members(ctx); e != nil || len(w) != n {
			t.Fatal(n, e)
		}
		if _, e = p.Exec(ctx, `UPDATE app_cohort SET expected_count=99 WHERE version=$1`, c.Version); e == nil {
			t.Fatal("immutable count changed")
		}
	}
	in := standSeedCaptureInput(t, ctx, r, "invalid", wells[:1000])
	in.WellIDs = in.WellIDs[:999]
	if _, e := r.CaptureFund(ctx, in); e == nil {
		t.Fatal("missing member accepted")
	}
	in = standSeedCaptureInput(t, ctx, r, "invalid", wells[:1000])
	in.WellIDs[999] = in.WellIDs[0]
	if _, e := r.CaptureFund(ctx, in); e == nil {
		t.Fatal("duplicate member accepted")
	}
	in = standSeedCaptureInput(t, ctx, r, "invalid", wells[:1000])
	in.ExpectedCount = 999
	if _, e := r.CaptureFund(ctx, in); e == nil {
		t.Fatal("count lie accepted")
	}
	in = standSeedCaptureInput(t, ctx, r, "invalid", wells[:1000])
	in.ExpectedBindingSHA256 = fmt.Sprintf("%064d", 0)
	if _, e := r.CaptureFund(ctx, in); e == nil {
		t.Fatal("binding mismatch accepted")
	}
	if _, e := r.CaptureCohort(ctx, "legacy"); e == nil {
		t.Fatal("ordinary captured as presentation")
	}
}

func TestStandSeedQ2StillExact100(t *testing.T) {
	_, _, _, job := cohortJobSetup(t)
	if _, e := domain.CanonicalCohortFixture(job.Fixture); e != nil {
		t.Fatal("legacy Q2 fixture", e)
	}
	for _, n := range []int{1000, 1100} {
		f := job.Fixture
		f.Members = make([]domain.CohortFixtureMember, n)
		for i := range f.Members {
			v := job.Fixture.Members[i%100]
			v.WellID = int64(i + 1)
			f.Members[i] = v
		}
		if _, e := domain.CanonicalCohortFixture(f); e == nil {
			t.Fatal("Q2 accepted larger ordinary fund")
		}
	}
}
