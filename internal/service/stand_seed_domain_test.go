package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func standDomainPlan(t *testing.T) domain.StandSeedPlan {
	t.Helper()
	raw, e := os.ReadFile("../../configs/stand-seed-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var c domain.StandSeedConfig
	if e = json.Unmarshal(raw, &c); e != nil {
		t.Fatal(e)
	}
	p, e := PlanStandSeed(c)
	if e != nil {
		t.Fatal(e)
	}
	return p
}

type standDomainFixture struct {
	calls []domain.StandSeedOperation
	fail  int
}

func (f *standDomainFixture) Execute(_ context.Context, op domain.StandSeedOperation) (domain.StandSeedReceipt, error) {
	f.calls = append(f.calls, op)
	if f.fail > 0 && len(f.calls) == f.fail {
		return domain.StandSeedReceipt{}, errors.New("timeout")
	}
	return domain.StandSeedReceipt{ReceiptID: op.Request.RequestID, Payload: json.RawMessage(`{}`)}, nil
}
func TestStandSeedDomainSchedule(t *testing.T) {
	p := standDomainPlan(t)
	ngduCounts := map[string]int{}
	staffCounts := map[string]int{}
	people := map[string]domain.StandSeedPersona{}
	for _, m := range p.Members {
		ngduCounts[m.NGDUKey]++
	}
	for _, persona := range p.Personas {
		if _, exists := people[persona.Login]; exists {
			t.Fatal("duplicate persona login")
		}
		people[persona.Login] = persona
		if persona.DepartmentKey != "" {
			staffCounts[persona.DepartmentKey]++
		}
	}
	for _, ngdu := range p.Organizations {
		if ngduCounts[ngdu.Key] != 250 {
			t.Fatal("nonuniform new NGDU", ngdu.Key)
		}
	}
	for i, department := range p.Departments {
		if staffCounts[department.Key] != 3+i%4 {
			t.Fatal("wrong department staff cardinality", department.Key)
		}
	}
	for _, persona := range p.Personas {
		seen := map[string]bool{}
		for login := persona.Login; login != ""; {
			if seen[login] {
				t.Fatal("manager cycle")
			}
			seen[login] = true
			manager, ok := people[login]
			if !ok {
				t.Fatal("manager outside new people graph")
			}
			login = manager.ManagerLogin
		}
	}
	ops, e := StandSeedDomainOperations(p)
	if e != nil {
		t.Fatal(e)
	}
	counts := map[string]int{}
	ids := map[string]bool{}
	for _, op := range ops {
		var in StandSeedDomainIntent
		if e = json.Unmarshal(op.Request.Body, &in); e != nil {
			t.Fatal(e)
		}
		counts[in.Kind]++
		if ids[op.Request.RequestID] {
			t.Fatal("duplicate request")
		}
		ids[op.Request.RequestID] = true
		h, e := domain.StandSeedRequestCommitment(op.Request)
		if e != nil || h != op.Commitment {
			t.Fatal("invalid immutable commitment")
		}
	}
	for kind, want := range map[string]int{"ngdu": 4, "department": 16, "well": 1000, "account": 81, "profile": 81, "manager": 76, "authority": 81, "passports": 1000, "replacement": 100, "work": 160, "operating": 1000, "task": 160, "verify": 1} {
		if counts[kind] != want {
			t.Errorf("%s=%d want %d", kind, counts[kind], want)
		}
	}
	again, _ := StandSeedDomainOperations(p)
	if !reflect.DeepEqual(ops, again) {
		t.Fatal("unstable schedule")
	}
	p.Members[0].Number = "occupied"
	if _, e = StandSeedDomainOperations(p); e == nil {
		t.Fatal("noncanonical plan accepted")
	}
}
func TestPopulateStandSeedDomainStopsOnUnknownResult(t *testing.T) {
	p := standDomainPlan(t)
	f := &standDomainFixture{fail: 3}
	report, e := PopulateStandSeedDomain(context.Background(), p, f)
	if e == nil || report.Completed || len(f.calls) != 3 {
		t.Fatal("continued after unknown commit", report, e)
	}
	before := append([]domain.StandSeedOperation(nil), f.calls...)
	f.calls = nil
	_, _ = PopulateStandSeedDomain(context.Background(), p, f)
	if !reflect.DeepEqual(before, f.calls) {
		t.Fatal("retry changed requests")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.calls = nil
	if _, e = PopulateStandSeedDomain(ctx, p, f); e == nil || len(f.calls) != 0 {
		t.Fatal("cancel ignored")
	}
}
func TestStandSeedDailyCaptureNullAndZero(t *testing.T) {
	p := standDomainPlan(t)
	c := StandSeedDailyCapture{TargetID: "target", PlanSHA256: p.Fingerprint, RecipeSHA256: string(make([]byte, 64)), InputSHA256: string(make([]byte, 64)), WellID: 1, Number: p.Members[0].Number}
	c.RecipeSHA256 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	c.InputSHA256 = c.RecipeSHA256
	// T0 is 2026-11-08 UTC, last closed Moscow day is November7.
	loc := time.FixedZone("Europe/Moscow", 3*3600)
	v := p.Config.T0.In(loc)
	end := time.Date(v.Year(), v.Month(), v.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -1)
	zero := int64(0)
	for i := 0; i < 90; i++ {
		c.Rows = append(c.Rows, domain.DailyFlowSourceRow{Date: end.AddDate(0, 0, i-89).Format(time.DateOnly), RecordState: "present", ActualHundredths: &zero})
	}
	if e := ValidateStandSeedDailyCapture(p, c); e != nil {
		t.Fatal(e)
	}
	if c.Rows[0].ActualHundredths == nil || c.Rows[0].ExpectedHundredths != nil {
		t.Fatal("presence lost")
	}
	c.Rows[1].Date = c.Rows[0].Date
	if e := ValidateStandSeedDailyCapture(p, c); e == nil {
		t.Fatal("duplicate day accepted")
	}
}

type standDailyFixture struct {
	profile domain.DailyFlowProfile
	calls   int
	fail    bool
	capture StandSeedDailyCapture
}

func (f *standDailyFixture) Profile() domain.DailyFlowProfile { return f.profile }
func (f *standDailyFixture) Read(_ context.Context, _ int64, _, _ string) ([]domain.DailyFlowSourceRow, error) {
	f.calls++
	return []domain.DailyFlowSourceRow{{Date: "2026-11-07", RecordState: "present"}}, nil
}
func (f *standDailyFixture) ReadStandSeedDailyFlow(_ context.Context, _ string, _ int64, _ string) (StandSeedDailyCapture, error) {
	f.calls++
	if f.fail {
		return StandSeedDailyCapture{}, errors.New("missing capture")
	}
	return f.capture, nil
}
func TestStandSeedDailyProviderOnlyCapturedMembers(t *testing.T) {
	old := &standDailyFixture{profile: domain.DailyFlowProfile{StartDate: "2026-08-10", EndDate: "2026-11-07"}}
	reader := &standDailyFixture{fail: true}
	profile := domain.DailyFlowProfile{DatasetVersion: "stand-seed-daily-v1", RecipeVersion: "stand-physical-v1", Seed: "20261108", Canonicalization: "daily-flow-canonical-v1", CohortVersion: "stand-fleet-v1", CohortManifestSHA256: strings.Repeat("a", 64), StartDate: "2026-08-10", EndDate: "2026-11-07", DatasetSHA256: strings.Repeat("b", 64)}
	for i := 0; i < 100; i++ {
		m := domain.DailyFlowMember{WellID: int64(2001 + i), UnitekID: int64(-910000 - i), ArmitsID: int64(-910000 - i), Ordinal: i}
		old.profile.Members = append(old.profile.Members, m)
		profile.Members = append(profile.Members, m)
	}
	for i := 0; i < 1000; i++ {
		profile.Members = append(profile.Members, domain.DailyFlowMember{WellID: int64(10001 + i), UnitekID: int64(-920000 - i), ArmitsID: int64(-920000 - i), Ordinal: i})
	}
	raw, _ := json.Marshal(profile)
	sum := sha256.Sum256(raw)
	profile.ManifestSHA256 = hex.EncodeToString(sum[:])
	p, e := NewStandDailyFlowProvider(profile, "target", strings.Repeat("c", 64), reader, old)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Read(context.Background(), 999999, "2026-11-07", "2026-11-07"); e == nil || old.calls != 0 || reader.calls != 0 {
		t.Fatal("unbound fallback")
	}
	if _, e = p.Read(context.Background(), 10001, "2026-11-07", "2026-11-07"); e == nil || old.calls != 0 || reader.calls != 1 {
		t.Fatal("missing new1000 fell back")
	}
	if _, e = p.Read(context.Background(), 2001, "2026-11-07", "2026-11-07"); e != nil || old.calls != 1 {
		t.Fatal("captured retained not delegated", e)
	}
	// Caller cannot mutate the active profile through the provider's view.
	v := p.Profile()
	v.Members[0].WellID = 999999
	if p.Profile().Members[0].WellID != 2001 {
		t.Fatal("profile aliases caller memory")
	}
}
func TestStandSeedDomainExistingPhasesPartitionSchedule(t *testing.T) {
	p := standDomainPlan(t)
	all, _ := StandSeedDomainOperations(p)
	got := map[string]bool{}
	for _, phase := range []string{"catalog", "people", "domain", "tasks"} {
		f := &standDomainFixture{}
		report, e := PopulateStandSeedDomainPhase(context.Background(), p, f, phase)
		if e != nil || !report.Completed || report.Phase != phase {
			t.Fatal(report, e)
		}
		for _, op := range f.calls {
			if got[op.Key] {
				t.Fatal("operation repeated across phases")
			}
			got[op.Key] = true
		}
	}
	if len(got) != len(all) {
		t.Fatal("phase omitted operation", len(got), len(all))
	}
	f := &standDomainFixture{}
	if _, e := PopulateStandSeedDomainPhase(context.Background(), p, f, "upstream"); e == nil || len(f.calls) != 0 {
		t.Fatal("unowned phase accepted")
	}
}

func TestStandDailyPresentationRetainedRange(t *testing.T) {
	old := &standDailyFixture{profile: domain.DailyFlowProfile{DatasetVersion: "old", StartDate: "2026-07-27", EndDate: "2026-10-24"}}
	p := &StandDailyFlowProvider{profile: domain.DailyFlowProfile{DatasetVersion: "new", StartDate: "2026-08-10", EndDate: "2026-11-07", Members: []domain.DailyFlowMember{{WellID: 1}, {WellID: 2}}}, owned: map[int64]bool{2: true}, retained: old}
	for _, bounds := range [][2]string{{"2026-07-27", "2026-07-27"}, {"2026-10-24", "2026-10-24"}, {"2026-07-27", "2026-10-24"}} {
		if _, e := p.Read(context.Background(), 1, bounds[0], bounds[1]); e != nil {
			t.Fatalf("retained original boundary rejected: %v %v", bounds, e)
		}
	}
	calls := old.calls
	for _, bounds := range [][2]string{{"2026-07-26", "2026-07-27"}, {"2026-10-24", "2026-10-25"}, {"2026-07-27", "2026-10-25"}} {
		if _, e := p.Read(context.Background(), 1, bounds[0], bounds[1]); e == nil {
			t.Fatalf("retained outside range accepted: %v", bounds)
		}
	}
	if old.calls != calls {
		t.Fatal("outside retained range reached delegate")
	}
	if _, e := p.Read(context.Background(), 2, "2026-07-27", "2026-07-27"); e == nil {
		t.Fatal("new1000 accepted retained-only date")
	}
	a, e := p.PresentationProfile(1)
	if e != nil || a.EndDate != "2026-10-24" {
		t.Fatal(a, e)
	}
	b, e := p.PresentationProfile(2)
	if e != nil || b.EndDate != "2026-11-07" {
		t.Fatal(b, e)
	}
	if _, e = p.PresentationProfile(3); e == nil {
		t.Fatal("unknown member presentation accepted")
	}
}
