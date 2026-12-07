package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// Catches dry-run opening adapters, creating secrets, or drifting the planned fleet.
func TestStandSeedDryRunNoWrites(t *testing.T) {
	var b bytes.Buffer
	out := filepath.Join(t.TempDir(), "credentials.json")
	if err := run([]string{"plan", "--config", "../../configs/stand-seed-v1.json", "--credentials-out", out}, &b); err != nil {
		t.Fatal(err)
	}
	var p domain.StandSeedPlan
	if err := json.Unmarshal(b.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.Counts.OwnedWells != 1000 || p.Counts.Accounts != 81 || p.Counts.Departments != 16 {
		t.Fatal("missing counts")
	}
	if len(p.Members) != 1000 || len(p.Personas) != 81 || len(p.Departments) != 16 || len(p.Channels) != 19 || p.MaximumMeasurements != 3576000 {
		t.Fatalf("incorrect plan counts")
	}
	if p.Members[0].UnitekID != -920000 || p.Members[999].UnitekID != -920999 || p.Members[999].Number != "SKW-1000" {
		t.Fatal("namespace drift")
	}
	for _, a := range p.Personas {
		if strings.HasPrefix(a.Login, "demo.") {
			t.Fatal("demo login")
		}
	}
	first := b.String()
	b.Reset()
	if err := run([]string{"plan", "--config", "../../configs/stand-seed-v1.json"}, &b); err != nil {
		t.Fatal(err)
	}
	if first != b.String() {
		t.Fatal("non deterministic plan")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("dry run wrote credentials")
	}
}

// Catches omitted lock dimensions and failure to require fresh evidence.
func TestStandSeedLockMismatch(t *testing.T) {
	h := strings.Repeat("a", 64)
	lock := domain.StandSeedLock{SchemaVersion: 1, TargetID: "09bfe3aa-4bc9-49dc-beb3-c919d5df05b8", DatabaseIdentity: "isolated-pg/db", Schema: "dev_stand", SchemaVersionDB: 29, RuntimeSHA256: h, SourceSHA256: h, ConfigSHA256: h, CapabilitiesSHA256: h, ModelSHA256: h, CohortSHA256: h, SourceProfilesSHA256: h}
	for _, field := range []string{"database_identity", "schema", "schema_version_db", "runtime_sha256", "source_sha256", "config_sha256", "capabilities_sha256", "model_sha256", "cohort_sha256", "source_profiles_sha256"} {
		t.Run(field, func(t *testing.T) {
			raw, _ := json.Marshal(lock)
			var wire map[string]any
			_ = json.Unmarshal(raw, &wire)
			wire[field] = "wrong"
			if field == "schema_version_db" {
				wire[field] = 30
			}
			raw, _ = json.Marshal(wire)
			var actual domain.StandSeedLock
			_ = json.Unmarshal(raw, &actual)
			s := service.NewStandSeed(runtimeEvidence{actual}, nil)
			if _, err := s.VerifyStandSeedLock(context.Background(), lock); err == nil {
				t.Fatal("mismatch accepted")
			}
		})
	}
	s := service.NewStandSeed(runtimeEvidence{lock}, nil)
	if _, err := s.VerifyStandSeedLock(context.Background(), lock); err != nil {
		t.Fatal(err)
	}
	if _, err := service.NewStandSeed(nil, nil).VerifyStandSeedLock(context.Background(), lock); err == nil {
		t.Fatal("missing evidence accepted")
	}
}

type runtimeEvidence struct{ lock domain.StandSeedLock }

func (r runtimeEvidence) ObserveStandSeed(context.Context) (domain.StandSeedLock, error) {
	return r.lock, nil
}

// Catches unsafe credential paths before a future people adapter receives them.
func TestStandSeedUnsafeCredentials(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "unsafe")
	if err := os.WriteFile(path, []byte("private"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, link, "relative"} {
		if err := validateCredentialsPath(p); err == nil {
			t.Fatalf("unsafe path accepted %s", p)
		}
	}
	if err := validateCredentialsPath(filepath.Join(dir, "new")); err != nil {
		t.Fatal(err)
	}
}

func TestStandSeedUnavailableNeverCompleted(t *testing.T) {
	for _, mode := range []string{"apply", "resume", "collect", "model", "retention", "verify"} {
		var out bytes.Buffer
		if err := run([]string{mode, "--config", "../../configs/stand-seed-v1.json", "--apply", "--phase", "people"}, &out); err == nil {
			t.Fatalf("%s falsely succeeded", mode)
		}
		if strings.Contains(out.String(), "completed") {
			t.Fatal("fake completion")
		}
	}
}
func TestStandSeedStrictConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	for _, raw := range []string{`{"schema_version":1,"secret":"password"}`, `{} {}`, `{}`} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"plan", "--config", path}, &bytes.Buffer{}); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
}

// Catches departments omitted from plan or members crossing organization boundaries.
func TestStandSeedDepartmentDistribution(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"plan", "--config", "../../configs/stand-seed-v1.json"}, &out); err != nil {
		t.Fatal(err)
	}
	var p domain.StandSeedPlan
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	orgs := map[string]int{}
	deptOrg := map[string]string{}
	used := map[string]int{}
	for _, d := range p.Departments {
		if _, exists := deptOrg[d.Key]; exists {
			t.Fatal("duplicate department")
		}
		deptOrg[d.Key] = d.NGDUKey
		orgs[d.NGDUKey]++
	}
	for key, want := range map[string]int{"ngdu-1": 3, "ngdu-2": 4, "ngdu-3": 4, "ngdu-4": 5} {
		if orgs[key] != want {
			t.Fatalf("%s count %d", key, orgs[key])
		}
	}
	seen := map[int]bool{}
	for _, m := range p.Members {
		if seen[m.Ordinal] || m.Ordinal < 0 || m.Ordinal > 999 {
			t.Fatal("duplicate or invalid ordinal")
		}
		seen[m.Ordinal] = true
		if deptOrg[m.DepartmentKey] != m.NGDUKey {
			t.Fatal("cross-NGDU assignment")
		}
		used[m.DepartmentKey]++
	}
	if len(used) != 16 {
		t.Fatal("department without members")
	}
	accounts := map[string]bool{}
	staff := 0
	leaders := 0
	for _, a := range p.Personas {
		if accounts[a.Login] {
			t.Fatal("duplicate login")
		}
		accounts[a.Login] = true
		if a.DepartmentKey != "" {
			staff++
		} else if a.NGDUKey != "" {
			leaders++
		}
	}
	if staff != 72 || leaders != 8 {
		t.Fatal("incorrect persona distribution")
	}
}

// Catches treating a verified lock as evidence that a missing phase was executed.
func TestStandSeedVerifiedRuntimeMissingPhase(t *testing.T) {
	var c domain.StandSeedConfig
	if err := decodeFile("../../configs/stand-seed-v1.json", &c); err != nil {
		t.Fatal(err)
	}
	p, err := service.PlanStandSeed(c)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(c)
	hash := sha256.Sum256(raw)
	h := strings.Repeat("a", 64)
	lock := domain.StandSeedLock{SchemaVersion: 1, TargetID: "09bfe3aa-4bc9-49dc-beb3-c919d5df05b8", DatabaseIdentity: "isolated-pg/db", Schema: "dev_stand", SchemaVersionDB: 29, RuntimeSHA256: h, SourceSHA256: h, ConfigSHA256: hex.EncodeToString(hash[:]), CapabilitiesSHA256: h, ModelSHA256: h, CohortSHA256: h, SourceProfilesSHA256: h}
	runner := service.NewStandSeed(runtimeEvidence{lock}, nil).WithLock(lock)
	if r, e := runner.RunStandSeed(context.Background(), "preflight", "", p); e != nil || r.Completed || r.Status != "verified" {
		t.Fatalf("preflight failed: %v %+v", e, r)
	}
	for _, mode := range []string{"apply", "resume", "verify", "collect", "model", "retention"} {
		r, e := runner.RunStandSeed(context.Background(), mode, "people", p)
		if e == nil || r.Completed || !strings.Contains(e.Error(), "phase adapter unavailable") {
			t.Fatalf("false completion for %s: %v %+v", mode, e, r)
		}
	}
	p.Members[0].UnitekID = 1
	if _, e := runner.RunStandSeed(context.Background(), "apply", "catalog", p); e == nil {
		t.Fatal("tampered plan accepted")
	}
}

func TestStandSeedApplyDefaultsToDryRun(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://secret:must-not-appear@live/database")
	for _, mode := range []string{"apply", "resume", "collect", "model", "retention"} {
		var out bytes.Buffer
		if err := run([]string{mode, "--config", "../../configs/stand-seed-v1.json", "--state-dir", "/missing-state", "--credentials-out", "/missing-secrets"}, &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "secret") || !strings.Contains(out.String(), "SKW-1000") {
			t.Fatal("dry run leaked credentials or omitted plan")
		}
	}
}

// Catches a flat technologist list replacing the approved staff counts and manager tree.
func TestStandSeedPeopleHierarchy(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"plan", "--config", "../../configs/stand-seed-v1.json"}, &out); err != nil {
		t.Fatal(err)
	}
	var p domain.StandSeedPlan
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	byLogin := map[string]domain.StandSeedPersona{}
	directors := map[string]string{}
	heads := map[string]string{}
	roleCounts := map[string]int{}
	departmentCounts := map[string]int{}
	engineers := map[string]int{}
	for _, a := range p.Personas {
		if _, exists := byLogin[a.Login]; exists {
			t.Fatal("duplicate login")
		}
		byLogin[a.Login] = a
		roleCounts[a.Role]++
		if a.Role == "ngdu_director" {
			if directors[a.NGDUKey] != "" {
				t.Fatal("duplicate director")
			}
			directors[a.NGDUKey] = a.Login
		}
		if a.Role == "department_head" {
			if heads[a.DepartmentKey] != "" {
				t.Fatal("duplicate head")
			}
			heads[a.DepartmentKey] = a.Login
		}
		if a.DepartmentKey != "" {
			departmentCounts[a.DepartmentKey]++
		}
		if a.Role == "equipment_engineer" {
			engineers[a.DepartmentKey]++
		}
	}
	if roleCounts["admin"] != 1 || roleCounts["ngdu_director"] != 4 || roleCounts["chief_technologist"] != 4 || roleCounts["department_head"] != 16 {
		t.Fatalf("wrong roles: %+v", roleCounts)
	}
	if len(p.Personas) != 81 {
		t.Fatal("account count changed")
	}
	wantCounts := []int{3, 4, 5, 6, 3, 4, 5, 6, 3, 4, 5, 6, 3, 4, 5, 6}
	departmentOrgs := map[string]string{}
	for i, d := range p.Departments {
		departmentOrgs[d.Key] = d.NGDUKey
		if departmentCounts[d.Key] != wantCounts[i] || heads[d.Key] == "" || engineers[d.Key] < 1 {
			t.Fatalf("wrong department staffing: %s count%d head%s engineers%d", d.Key, departmentCounts[d.Key], heads[d.Key], engineers[d.Key])
		}
	}
	for _, a := range p.Personas {
		if a.DepartmentKey != "" && departmentOrgs[a.DepartmentKey] != a.NGDUKey {
			t.Fatal("department scope crosses NGDU")
		}
		switch a.Role {
		case "admin":
			if a.NGDUKey != "" || a.DepartmentKey != "" || a.ManagerLogin != "" {
				t.Fatal("admin scope")
			}
		case "ngdu_director":
			if a.DepartmentKey != "" || a.NGDUKey == "" || a.ManagerLogin != "" {
				t.Fatal("director scope")
			}
		case "chief_technologist":
			if a.DepartmentKey != "" || a.NGDUKey == "" || a.ManagerLogin != directors[a.NGDUKey] {
				t.Fatal("chief manager/scope")
			}
		case "department_head":
			if a.DepartmentKey == "" || a.ManagerLogin != directors[a.NGDUKey] {
				t.Fatal("head manager/scope")
			}
		case "technologist", "equipment_engineer":
			if a.DepartmentKey == "" || a.ManagerLogin != heads[a.DepartmentKey] {
				t.Fatal("staff manager/scope")
			}
		default:
			t.Fatalf("unapproved role %s", a.Role)
		}
		if a.ManagerLogin != "" {
			manager, ok := byLogin[a.ManagerLogin]
			if !ok || manager.NGDUKey != a.NGDUKey {
				t.Fatal("foreign or missing manager")
			}
		}
		visited := map[string]bool{}
		current := a
		for current.ManagerLogin != "" {
			if visited[current.Login] {
				t.Fatal("manager cycle")
			}
			visited[current.Login] = true
			current = byLogin[current.ManagerLogin]
		}
	}
	var wire struct {
		Personas []struct {
			JobTitle string `json:"job_title"`
		}
	}
	if err := json.Unmarshal(out.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	for _, a := range wire.Personas {
		if a.JobTitle == "" || !strings.ContainsAny(a.JobTitle, "АБВГДЕЖЗИКЛМНОПРСТУФХЦЧШЩЭЮЯабвгдежзиклмнопрстуфхцчшщэюя") {
			t.Fatal("missing Russian job title")
		}
	}
}

type wiringOperator struct {
	lock        domain.StandSeedLock
	mode, phase string
	closed      bool
	deny        bool
}

func (o *wiringOperator) ObserveStandSeed(context.Context) (domain.StandSeedLock, error) {
	return o.lock, nil
}
func (o *wiringOperator) ExecuteStandSeedPhase(_ context.Context, mode, phase string, p domain.StandSeedPlan) (domain.StandSeedReport, error) {
	o.mode, o.phase = mode, phase
	if o.deny {
		return domain.StandSeedReport{}, domain.NewError(domain.Forbidden, "revoked_current_authority")
	}
	return domain.StandSeedReport{Fingerprint: p.Fingerprint, Mode: mode, Phase: phase, Status: "phase_completed", Completed: true}, nil
}
func (o *wiringOperator) Close() { o.closed = true }
func TestStandSeedWiredCLIPhasesAndResume(t *testing.T) {
	var c domain.StandSeedConfig
	if e := decodeFile("../../configs/stand-seed-v1.json", &c); e != nil {
		t.Fatal(e)
	}
	p, e := service.PlanStandSeed(c)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(c)
	hash := sha256.Sum256(raw)
	h := strings.Repeat("c", 64)
	lock := domain.StandSeedLock{SchemaVersion: 1, TargetID: "265a3ee6-f68d-41b8-92f7-beac12dba324", DatabaseIdentity: "isolated/db", Schema: "dev_stand", SchemaVersionDB: 30, RuntimeSHA256: h, SourceSHA256: h, ConfigSHA256: hex.EncodeToString(hash[:]), CapabilitiesSHA256: h, ModelSHA256: h, CohortSHA256: h, SourceProfilesSHA256: h}
	dir, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	lockFile := filepath.Join(dir, "lock.json")
	raw, _ = json.Marshal(lock)
	if e = os.WriteFile(lockFile, raw, 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("STAND_SEED_DATABASE_URL", "postgres://owned-dsn/isolated")
	t.Setenv("DATABASE_URL", "postgres://forbidden-fallback/live")
	for _, mode := range []string{"apply", "resume", "verify"} {
		for _, phase := range []string{"catalog", "people", "domain", "tasks", "upstream", "model"} {
			o := &wiringOperator{lock: lock}
			open := func(_ context.Context, actual domain.StandSeedPlan, options bootstrap.StandSeedOperatorOptions) (standOperator, error) {
				if actual.Fingerprint != p.Fingerprint || options.DatabaseURL != "postgres://owned-dsn/isolated" || options.TargetID != lock.TargetID || options.CredentialsOut != filepath.Join(dir, "new81-credentials.json") {
					t.Fatal("incorrect explicit wiring")
				}
				return o, nil
			}
			var output bytes.Buffer
			e = runWithOperator([]string{mode, "--apply", "--phase", phase, "--config", "../../configs/stand-seed-v1.json", "--lock", lockFile, "--state-dir", dir}, &output, open)
			if e != nil || o.mode != mode || o.phase != phase || !o.closed || !strings.Contains(output.String(), "phase_completed") {
				t.Fatal(mode, phase, e, output.String())
			}
		}
	}

	for _, mode := range []string{"collect", "retention", "model"} {
		o := &wiringOperator{lock: lock}
		var output bytes.Buffer
		e = runWithOperator([]string{mode, "--apply", "--config", "../../configs/stand-seed-v1.json", "--lock", lockFile, "--state-dir", dir, "--owner-profile", "/protected/owner.json", "--upstream-directory", "/protected/upstream", "--data-endpoint", "postgresql://stand-pg:5432/stand?sslmode=disable", "--upstream-recipe-sha256", h, "--max-cycles", "3", "--deadline", "2m", "--retention-stage", "approve", "--retention-batch", "500", "--model-stage", "capture", "--install-capture-guard", "--preparation-python", "/usr/local/bin/python"}, &output, func(_ context.Context, _ domain.StandSeedPlan, opt bootstrap.StandSeedOperatorOptions) (standOperator, error) {
			if opt.OwnerProfileFile != "/protected/owner.json" || opt.Upstream.HandoffDirectory != "/protected/upstream" || opt.Upstream.RecipeSHA256 != h || opt.CollectionCycles != 3 || opt.CollectionDeadline != 2*time.Minute || opt.RetentionStage != "approve" || opt.RetentionBatch != 500 || !opt.Model.InstallCaptureGuard || opt.Model.PreparationPython != "/usr/local/bin/python" {
				t.Fatal("private stage options lost")
			}
			return o, nil
		})
		if e != nil || o.mode != mode || o.phase != mode || !o.closed {
			t.Fatal("typed dedicated stage dispatch", mode, e, o)
		}
	}
	revoked := &wiringOperator{lock: lock, deny: true}
	var output bytes.Buffer
	e = runWithOperator([]string{"resume", "--apply", "--phase", "people", "--config", "../../configs/stand-seed-v1.json", "--lock", lockFile, "--state-dir", dir}, &output, func(context.Context, domain.StandSeedPlan, bootstrap.StandSeedOperatorOptions) (standOperator, error) {
		return revoked, nil
	})
	if e == nil || output.Len() != 0 || !revoked.closed {
		t.Fatal("revoked authority emitted completion", e, output.String())
	}
	observed := &wiringOperator{lock: lock}
	output.Reset()
	e = runWithOperator([]string{"preflight", "--observe", "--target-id", lock.TargetID, "--config", "../../configs/stand-seed-v1.json", "--runtime-evidence", filepath.Join(dir, "evidence.json")}, &output, func(context.Context, domain.StandSeedPlan, bootstrap.StandSeedOperatorOptions) (standOperator, error) {
		return observed, nil
	})
	if e != nil || observed.mode != "" || !strings.Contains(output.String(), lock.DatabaseIdentity) {
		t.Fatal("observation mutated phase", e)
	}
}
