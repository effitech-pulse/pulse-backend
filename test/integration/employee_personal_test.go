package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func TestEmployeePersonalCreateUpdateOmissionPrivacy(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	r := postgres.New(p)
	root := rbacManager(t, p)
	field := func(v string) domain.Field[string] { return domain.Field[string]{Present: true, Value: v} }
	c := domain.UserAccessChange{Login: "personal", Name: "Иванов Иван", Active: true, Organization: domain.Field[domain.OrganizationScope]{Present: true, Value: domain.OrganizationScope{Kind: "organization"}}, Profile: employeeInput(0, "Инженер", nil)}
	c.Profile.Value.FirstName = field("  Иван  ")
	c.Profile.Value.LastName = field("Иванов")
	c.Profile.Value.BirthDate = field("2000-02-29")
	out := rbacApply(t, r, root, domain.AccessChange{User: &c})
	id := out.User.ID
	actor, err := r.Account(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	privateCtx := domain.WithPrincipal(ctx, domain.AccountPrincipal(actor))
	got, err := r.AccountAccessView(privateCtx, root, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Profile == nil || got.Profile.FirstName == nil || *got.Profile.FirstName != "Иван" || got.Profile.BirthDate == nil || *got.Profile.BirthDate != "2000-02-29" {
		t.Fatalf("private reread: %+v %v", got.Profile, err)
	}
	// Old client sends the original profile shape: optional personal fields must survive.
	update := rbacChange(t, r, id)
	update.Profile = employeeInput(got.Profile.Revision, "Новая должность", nil)
	out = rbacApply(t, r, root, domain.AccessChange{User: &update})
	if out.SessionEffect != "none" || *out.UserView.Profile.BirthDate != "2000-02-29" || *out.UserView.Profile.FirstName != "Иван" {
		t.Fatal(out)
	}
	// A semantic no-op does not advance revision; normalization fingerprints ignore whitespace.
	update.Profile = employeeInput(out.UserView.Profile.Revision, "Новая должность", nil)
	update.Profile.Value.FirstName = field("  Иван ")
	preview, err := r.PreviewAccessChange(ctx, root, domain.AccessChange{User: &update}, domain.AccessPageQuery{})
	if err != nil {
		t.Fatal(err)
	}
	update.Profile.Value.FirstName = field("Иван")
	noOp, err := r.ApplyAccessChange(ctx, root, domain.AccessApply{Change: domain.AccessChange{User: &update}, GraphRevision: preview.GraphRevision, ActorEpoch: preview.ActorEpoch, Fingerprint: preview.Fingerprint}, nil)
	if err != nil || noOp.UserView.Profile.Revision != out.UserView.Profile.Revision {
		t.Fatal(noOp, err)
	}
	stale := update
	update.Profile = employeeInput(out.UserView.Profile.Revision, "Новая должность", nil)
	update.Profile.Value.BirthDate = field("1990-01-02")
	receipt, err := r.PreviewAccessChange(ctx, root, domain.AccessChange{User: &update}, domain.AccessPageQuery{})
	if err != nil {
		t.Fatal(err)
	}
	changedReceipt := update
	changedReceipt.Profile.Value.BirthDate = field("1991-01-02")
	_, err = r.ApplyAccessChange(ctx, root, domain.AccessApply{Change: domain.AccessChange{User: &changedReceipt}, GraphRevision: receipt.GraphRevision, ActorEpoch: receipt.ActorEpoch, Fingerprint: receipt.Fingerprint}, nil)
	rbacReadErrorKind(t, err, domain.Duplicate)
	out = rbacApply(t, r, root, domain.AccessChange{User: &update})
	if out.SessionEffect != "none" || *out.UserView.Profile.BirthDate != "1990-01-02" {
		t.Fatal(out)
	}
	_, err = r.PreviewAccessChange(ctx, root, domain.AccessChange{User: &stale}, domain.AccessPageQuery{})
	rbacReadErrorKind(t, err, domain.Duplicate)
	safe, err := r.EmployeeProfile(ctx, root, id)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(safe)
	if strings.Contains(string(raw), "birth_date") || strings.Contains(string(raw), "first_name") {
		t.Fatal(string(raw))
	}
	tree, err := r.OrganizationTreePeople(ctx, root, domain.OrganizationTreeQuery{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(tree)
	if strings.Contains(string(raw), "birth_date") {
		t.Fatal("DOB leaked to organization tree")
	}
	var audit string
	if err = p.QueryRow(ctx, `SELECT string_agg(before_state::text || after_state::text,'') FROM auth_access_event`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(audit, "birth_date") || strings.Contains(audit, "2000-02-29") || strings.Contains(audit, "1990-01-02") {
		t.Fatal("DOB leaked to access audit")
	}
	update.Profile = employeeInput(out.UserView.Profile.Revision, "Новая должность", nil)
	update.Profile.Value.BirthDate = domain.Field[string]{Present: true, Null: true}
	out = rbacApply(t, r, root, domain.AccessChange{User: &update})
	if out.UserView.Profile.BirthDate != nil {
		t.Fatal("DOB clear failed")
	}
	update.Profile = employeeInput(out.UserView.Profile.Revision, "Новая должность", nil)
	update.Profile.Value.FirstName = field("Пётр")
	_, err = r.PreviewAccessChange(ctx, root, domain.AccessChange{User: &update}, domain.AccessPageQuery{})
	if err == nil || !strings.Contains(err.Error(), "profile_name_mismatch") {
		t.Fatal(err)
	}
	update.Name = "Иванов Пётр"
	out = rbacApply(t, r, root, domain.AccessChange{User: &update})
	if out.User.Name != "Иванов Пётр" || out.SessionEffect != "revoked" {
		t.Fatal(out)
	}
}

func TestEmployeePersonalSelfDOBPreservesAuthority(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	r := postgres.New(p)
	root := rbacManager(t, p)
	before, err := r.Authorization(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.CreateSession(ctx, root, before.Epoch, "personal-self", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	c := rbacChange(t, r, root)
	c.RoleIDs = before.Assignments.DirectRoleIDs
	c.Profile = employeeInput(1, "", nil)
	c.Profile.Value.BirthDate = domain.Field[string]{Present: true, Value: "2000-01-01"}
	out := rbacApply(t, r, root, domain.AccessChange{User: &c})
	if out.SessionEffect != "none" || out.UserView.Profile.Revision != 2 {
		t.Fatal(out)
	}
	after, err := r.Authorization(ctx, root)
	if err != nil || after.Epoch != before.Epoch || after.GraphRevision != before.GraphRevision {
		t.Fatal(after, err)
	}
	if _, err = r.SessionAccountEnforced(ctx, "personal-self"); err != nil {
		t.Fatal(err)
	}
}
