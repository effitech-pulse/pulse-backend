package integration

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func workplaceInput(ngdu int64, department *int64) domain.Field[domain.WorkplaceReferenceInput] {
	d := domain.Field[int64]{Present: true, Null: department == nil}
	if department != nil {
		d.Value = *department
	}
	return domain.Field[domain.WorkplaceReferenceInput]{Present: true, Value: domain.WorkplaceReferenceInput{NGDUID: domain.Field[int64]{Present: true, Value: ngdu}, DepartmentID: d}}
}
func TestWorkplaceReferencePreservesAuthorityAndLegacy(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	r := postgres.New(p)
	root := rbacManager(t, p)
	target := rbacReadUser(t, p, "workplace", `{"kind":"ngdu","ngdu_id":0,"department_id":null}`)
	if _, e := p.Exec(ctx, `INSERT INTO ngdu(id,name) VALUES(0,'Same %_'),(-1,'Same %_'),(9223372036854775807,'Large'); INSERT INTO department(id,name) VALUES(-1,'CDNG'); INSERT INTO well(ngdu,department) VALUES(0,-1),(-1,-1)`); e != nil {
		t.Fatal(e)
	}
	before, e := r.Authorization(ctx, target)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.CreateSession(ctx, target, before.Epoch, "workplace-session", time.Now().Add(time.Hour)); e != nil {
		t.Fatal(e)
	}
	c := rbacChange(t, r, target)
	c.Profile = employeeInput(1, "Engineer", nil)
	c.Profile.Value.Workplace.Value.Organization = domain.Field[string]{Present: true, Value: "Company"}
	c.Profile.Value.Workplace.Value.Division = domain.Field[string]{Present: true, Value: "Legacy division"}
	dept := int64(-1)
	c.Profile.Value.Workplace.Value.Reference = workplaceInput(0, &dept)
	out := rbacApply(t, r, root, domain.AccessChange{User: &c})
	if out.AffectedUsers != 0 || out.SessionEffect != "none" || out.UserView.Profile.Revision != 2 {
		t.Fatal(out)
	}
	after, e := r.Authorization(ctx, target)
	if e != nil || !reflect.DeepEqual(before, after) {
		t.Fatal(before, after, e)
	}
	if _, e = r.SessionAccountEnforced(ctx, "workplace-session"); e != nil {
		t.Fatal(e)
	}
	profile, e := r.EmployeeProfile(ctx, target, target)
	if e != nil || profile.Workplace.Reference == nil || profile.Workplace.Reference.NGDUID != 0 || *profile.Workplace.Reference.DepartmentID != -1 || profile.Workplace.ReferenceNames.NGDU != "Same %_" || *profile.Workplace.Division != "Legacy division" {
		t.Fatal(profile, e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM well WHERE ngdu=0; UPDATE ngdu SET name='Renamed %_' WHERE id=0`); e != nil {
		t.Fatal(e)
	}
	c.Profile.Value.Revision.Value = 2
	c.Profile.Value.Workplace.Value.Reference = domain.Field[domain.WorkplaceReferenceInput]{}
	noOp := rbacApply(t, r, root, domain.AccessChange{User: &c})
	if noOp.UserView.Profile.Revision != 2 || noOp.UserView.Profile.Workplace.Reference == nil || noOp.UserView.Profile.Workplace.ReferenceNames.NGDU != "Renamed %_" {
		t.Fatal(noOp)
	}
	var events int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM auth_access_event`).Scan(&events); e != nil || events != 1 {
		t.Fatal("no-op wrote event", events, e)
	}
	deleter := rbacReadUser(t, p, "reference-deleter", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "references.read", "references.delete")
	if _, e = p.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, deleter); e != nil {
		t.Fatal(e)
	}
	if e = r.DeleteReference(reviewActor(t, r, deleter), domain.NGDUReference, 0); e == nil || !strings.Contains(e.Error(), "workplace_reference_in_use") {
		t.Fatal("used ref deletion", e)
	}
	rows, e := r.OrganizationTreePeople(ctx, target, domain.OrganizationTreeQuery{Search: "Renamed %_"})
	if e != nil || len(rows) != 1 {
		t.Fatal(rows, e)
	}
	svc, err := service.NewAccess(r, true)
	if err != nil {
		t.Fatal(err)
	}
	page, err := svc.ListPeopleTable(reviewActor(t, r, target), `{"version":1,"filters":[{"field":"workplace_ngdu","op":"contains","value":"Renamed %_"}],"sort":[{"field":"workplace_cdng","direction":"asc"}]}`, 25, "")
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != target {
		t.Fatal(page, err)
	}
	c.Profile.Value.Workplace.Value.Reference = workplaceInput(-1, &dept)
	out = rbacApply(t, r, root, domain.AccessChange{User: &c})
	if out.UserView.Profile.Revision != 3 {
		t.Fatal(out)
	}
	c.Profile.Value.Revision.Value = 3
	c.Profile.Value.Workplace.Value.Reference = workplaceInput(9223372036854775807, &dept)
	if _, e = r.PreviewAccessChange(ctx, root, domain.AccessChange{User: &c}, domain.AccessPageQuery{}); e == nil || !strings.Contains(e.Error(), "workplace_pair_not_found") {
		t.Fatal(e)
	}
	c.Profile.Value.Workplace.Value.Reference = workplaceInput(9223372036854775807, nil)
	out = rbacApply(t, r, root, domain.AccessChange{User: &c})
	if out.UserView.Profile.Workplace.Reference.NGDUID != 9223372036854775807 {
		t.Fatal(out)
	}
	c.Profile.Value.Revision.Value = 4
	c.Profile.Value.Workplace.Value.Reference = domain.Field[domain.WorkplaceReferenceInput]{Present: true, Null: true}
	out = rbacApply(t, r, root, domain.AccessChange{User: &c})
	if out.UserView.Profile.Workplace.Reference != nil || out.UserView.Profile.Workplace.ReferenceNames != nil {
		t.Fatal(out)
	}
}

func TestWorkplaceOptionsHTTPPolicy(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), p, &fakeML{})
	a, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = a.Bootstrap(ctx, accountInput("admin", "admin")); e != nil {
		t.Fatal(e)
	}
	a.WithRBACMode(domain.RBACEnforce)
	app.http.Access = a
	h := app.Handler()
	cookie := loginCookie(t, h, "admin")
	if _, e = p.Exec(ctx, `INSERT INTO ngdu(id,name)VALUES(0,'NGDU');INSERT INTO department(id,name)VALUES(-1,'CDNG');INSERT INTO well(ngdu,department,active)VALUES(0,-1,false)`); e != nil {
		t.Fatal(e)
	}
	resp := authRequest(t, h, "GET", "/api/v1/auth/workplace-options", "", cookie, 200)
	if strings.Contains(resp.Body.String(), "actor_scope") || !strings.Contains(resp.Body.String(), `"ngdu_id":"0"`) || !strings.Contains(resp.Body.String(), `"department_id":"-1"`) {
		t.Fatal(resp.Body.String())
	}
	if resp.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cacheable options")
	}
	for _, tc := range []struct {
		login       string
		permissions []string
		status      int
	}{
		{"update-only", []string{"users.update", "users.read"}, 200},
		{"create-incomplete", []string{"users.create", "users.read"}, 403},
		{"create-valid", []string{"users.create", "users.scope.assign", "users.update", "users.read"}, 200},
	} {
		actor := rbacReadUser(t, p, tc.login, `{"kind":"none","ngdu_id":null,"department_id":null}`, tc.permissions...)
		if _, e = p.Exec(ctx, `UPDATE auth_user SET password_hash=(SELECT password_hash FROM auth_user WHERE login='admin') WHERE id=$1`, actor); e != nil {
			t.Fatal(e)
		}
		authRequest(t, h, "GET", "/api/v1/auth/workplace-options", "", loginCookie(t, h, tc.login), tc.status)
	}

}

func TestWorkplaceOptionsCurrentActorAndOR(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	r := postgres.New(p)
	if _, e := p.Exec(ctx, `INSERT INTO ngdu(id,name)VALUES(0,'Global'),(-1,'Other');INSERT INTO department(id,name)VALUES(-1,'Global CDNG');INSERT INTO well(ngdu,department,fund_type,active)VALUES(-1,-1,'presentation',false)`); e != nil {
		t.Fatal(e)
	}
	for _, permission := range []string{"users.create", "users.update"} {
		permissions := []string{permission, "users.read"}
		if permission == "users.create" {
			permissions = append(permissions, "users.scope.assign", "users.update")
		}
		actor := rbacReadUser(t, p, permission, `{"kind":"none","ngdu_id":null,"department_id":null}`, permissions...)
		actorCtx := reviewActor(t, r, actor)
		out, e := r.WorkplaceOptions(actorCtx, actor)
		if e != nil || len(out.NGDUs) != 2 || len(out.Pairs) != 1 {
			t.Fatal(out, e)
		}
		if _, e = r.OrganizationOptions(actorCtx, actor); e == nil && permission == "users.update" {
			t.Fatal("workplace permissions granted scope options")
		}
		if _, e = p.Exec(ctx, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=$1`, actor); e != nil {
			t.Fatal(e)
		}
		if _, e = r.WorkplaceOptions(actorCtx, actor); e == nil {
			t.Fatal("stale epoch admitted")
		}
	}
	incomplete := rbacReadUser(t, p, "incomplete-create", `{"kind":"none","ngdu_id":null,"department_id":null}`, "users.create", "users.read")
	if _, e := r.WorkplaceOptions(reviewActor(t, r, incomplete), incomplete); e == nil {
		t.Fatal("create without prerequisite admitted")
	}
	reader := rbacReadUser(t, p, "reader", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "users.read")
	if _, e := r.WorkplaceOptions(reviewActor(t, r, reader), reader); e == nil {
		t.Fatal("read-only reader admitted")
	}
}

func TestWorkplaceApplyRevalidatesChangedPair(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	r := postgres.New(p)
	root := rbacManager(t, p)
	target := rbacReadUser(t, p, "target", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	if _, e := p.Exec(ctx, `INSERT INTO ngdu(id,name)VALUES(0,'NGDU');INSERT INTO department(id,name)VALUES(-1,'CDNG');INSERT INTO well(ngdu,department)VALUES(0,-1)`); e != nil {
		t.Fatal(e)
	}
	c := rbacChange(t, r, target)
	c.Profile = employeeInput(1, "Engineer", nil)
	dept := int64(-1)
	c.Profile.Value.Workplace.Value.Reference = workplaceInput(0, &dept)
	change := domain.AccessChange{User: &c}
	preview, e := r.PreviewAccessChange(ctx, root, change, domain.AccessPageQuery{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM well WHERE ngdu=0`); e != nil {
		t.Fatal(e)
	}
	_, e = r.ApplyAccessChange(ctx, root, domain.AccessApply{Change: change, GraphRevision: preview.GraphRevision, ActorEpoch: preview.ActorEpoch, Fingerprint: preview.Fingerprint}, nil)
	if e == nil || !strings.Contains(e.Error(), "workplace_pair_not_found") {
		t.Fatal(e)
	}
	var revision int64
	var ngdu *int64
	if e = p.QueryRow(ctx, `SELECT profile_revision,workplace_ngdu_id FROM auth_user WHERE id=$1`, target).Scan(&revision, &ngdu); e != nil || revision != 1 || ngdu != nil {
		t.Fatal(revision, ngdu, e)
	}
	c.Profile.Value.Workplace.Value.Reference = workplaceInput(999, nil)
	if _, e = r.PreviewAccessChange(ctx, root, domain.AccessChange{User: &c}, domain.AccessPageQuery{}); e == nil || !strings.Contains(e.Error(), "workplace_reference_not_found") {
		t.Fatal(e)
	}
}
