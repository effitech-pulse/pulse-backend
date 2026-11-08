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
