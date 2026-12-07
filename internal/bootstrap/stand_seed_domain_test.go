package bootstrap

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func standBootstrapPlan(t *testing.T) domain.StandSeedPlan {
	t.Helper()
	raw, e := os.ReadFile("../../configs/stand-seed-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var c domain.StandSeedConfig
	if e = json.Unmarshal(raw, &c); e != nil {
		t.Fatal(e)
	}
	p, e := service.PlanStandSeed(c)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestStandSeedPrivateCredentials(t *testing.T) {
	p := standBootstrapPlan(t)
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "credentials.json")
	c, e := StandSeedCredentials(path, p)
	if e != nil {
		t.Fatal(e)
	}
	if len(c) != 81 {
		t.Fatal(len(c))
	}
	seen := map[string]bool{}
	for i, v := range c {
		if v.Login != p.Personas[i].Login || len(v.Password) != 32 || seen[v.Password] {
			t.Fatal("invalid random credential")
		}
		seen[v.Password] = true
	}
	again, e := StandSeedCredentials(path, p)
	if e != nil || !reflect.DeepEqual(c, again) {
		t.Fatal("retry changed credentials", e)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0600 {
		t.Fatal("public credential mode")
	}
	symlink := filepath.Join(dir, "link")
	if e = os.Symlink(path, symlink); e != nil {
		t.Fatal(e)
	}
	if _, e = StandSeedCredentials(symlink, p); e == nil {
		t.Fatal("symlink accepted")
	}
	if e = os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = StandSeedCredentials(path, p); e == nil {
		t.Fatal("unsafe file accepted")
	}
}
func TestStandSeedOperatingRejectsGapsAndInventedState(t *testing.T) {
	p := standBootstrapPlan(t)
	end := p.Config.T0
	rows := []StandSeedOperatingInterval{{State: "operating", From: p.Epoch, To: &end}}
	if e := validateStandOperating(p, rows); e != nil {
		t.Fatal(e)
	}
	rows[0].State = "unknown"
	if e := validateStandOperating(p, rows); e != nil {
		t.Fatal(e)
	}
	rows[0].From = p.Epoch.Add(time.Minute)
	if e := validateStandOperating(p, rows); e == nil {
		t.Fatal("gap accepted")
	}
	rows[0].From = p.Epoch
	rows[0].State = "running_by_current"
	if e := validateStandOperating(p, rows); e == nil {
		t.Fatal("inferred state accepted")
	}
}

func TestStandSeedAccessJournalPreservesFields(t *testing.T) {
	id := int64(17)
	for _, populated := range []bool{false, true} {
		u := &domain.UserAccessChange{ID: &id, Login: "synthetic.user", Name: "Synthetic", Active: true, Revision: 1, RoleIDs: []int64{2}, GroupIDs: []int64{}}
		if populated {
			u.Profile = domain.Field[domain.ProfileInput]{Present: true, Value: domain.ProfileInput{
				Revision:  domain.Field[int64]{Present: true, Value: 1},
				JobTitle:  domain.Field[string]{Present: true, Null: true},
				ManagerID: domain.Field[int64]{Present: true, Null: true},
				FirstName: domain.Field[string]{Present: true, Value: "Synthetic"},
				Workplace: domain.Field[domain.WorkplaceInput]{Present: true, Value: domain.WorkplaceInput{
					Organization: domain.Field[string]{Present: true, Null: true}, Division: domain.Field[string]{Present: true, Null: true}, Department: domain.Field[string]{Present: true, Null: true},
					Reference: domain.Field[domain.WorkplaceReferenceInput]{Present: true, Value: domain.WorkplaceReferenceInput{NGDUID: domain.Field[int64]{Present: true, Value: 0}, DepartmentID: domain.Field[int64]{Present: true, Null: true}}},
				}},
			}}
			u.Organization = domain.Field[domain.OrganizationScope]{Present: true, Value: domain.OrganizationScope{Kind: "organization"}}
		}
		original := domain.AccessApply{Change: domain.AccessChange{User: u}, GraphRevision: 4, ActorEpoch: 3, Fingerprint: "original"}
		raw, e := json.Marshal(standSeedAccessApply{original})
		if e != nil {
			t.Fatal(e)
		}
		var restored domain.AccessApply
		if e = json.Unmarshal(raw, &restored); e != nil {
			t.Fatal(e)
		}
		if !reflect.DeepEqual(original, restored) {
			t.Fatalf("presence/value changed: original=%#v restored=%#v raw=%s", u, restored.Change.User, raw)
		}
		if e = service.ValidateAccessChange(restored.Change); e != nil {
			t.Fatal(e)
		}
	}
}

type standSeedTaskCapture struct {
	service.UATaskStore
	calls int
}

func (s *standSeedTaskCapture) CreateTask(context.Context, domain.UAScope, domain.UATaskCreate) (domain.UATaskCommandResult, error) {
	s.calls++
	return domain.UATaskCommandResult{}, nil
}
func TestStandSeedUARequestBoundary(t *testing.T) {
	p := standBootstrapPlan(t)
	store := &standSeedTaskCapture{}
	tasks, e := service.NewUATasks(store, service.UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Стенд", ContactText: "Поддержка", NoticeText: "Синтетические данные", EmployeeRecipients: []string{"Руководитель"}}})
	if e != nil {
		t.Fatal(e)
	}
	actor := int64(12)
	assignee := int64(13)
	ctx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{Authenticated: true, Mechanism: "session", AccountID: &actor, Authorization: &domain.AuthorizationSnapshot{AccountID: actor, Active: true, Epoch: 1}}), domain.RBACEnforce)
	old := service.DevOperationID(domain.DevSeedPlan{Fingerprint: p.Fingerprint}, "task/department-1/00/create")
	in := domain.UATaskCreate{RequestID: old, Visibility: "managed", AssigneeID: &assignee, Title: "Синтетическое поручение", Description: "Стенд", DueDate: "2026-11-08"}
	if _, e = tasks.Create(ctx, in); e == nil || store.calls != 0 {
		t.Fatal("legacy v5 unexpectedly accepted", e)
	}
	if e = standSeedCheckUARequest(p, "task/department-1/00/create", old); e == nil {
		t.Fatal("old persisted v5 identity silently rewritten")
	}
	seen := map[string]bool{}
	for _, key := range []string{"notice/user/p1", "task/department-1/00/create", "task/department-1/00/start", "task/department-1/00/link", "task/department-1/00/complete"} {
		request := standSeedUARequestID(p, key)
		if request != standSeedUARequestID(p, key) || len(request) != 36 || request[14] != '4' || seen[request] {
			t.Fatal("unstable/invalid/colliding UA identifier", request)
		}
		seen[request] = true
		if e = standSeedCheckUARequest(p, key, request); e != nil {
			t.Fatal(e)
		}
		in.RequestID = request
		if _, e = tasks.Create(ctx, in); e != nil {
			t.Fatal(key, e)
		}
	}
	if store.calls != 5 {
		t.Fatal(store.calls)
	}
}
