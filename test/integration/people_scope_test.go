package integration

import (
	"context"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

// A foreign row before a visible row must not consume LIMIT or leak through manager JOIN.
func TestPeopleScopeBeforePaginationAndManagerProjection(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	r := postgres.New(p)
	actor := rbacReadUser(t, p, "actor", `{"kind":"department","ngdu_id":1,"department_id":2}`)
	foreign := rbacReadUser(t, p, "foreign", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	visible := rbacReadUser(t, p, "visible", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	if _, e := p.Exec(ctx, `INSERT INTO ngdu(id,name) VALUES(1,'N'); INSERT INTO department(id,name) VALUES(2,'D'),(3,'Other')`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE auth_user SET workplace_ngdu_id=1,workplace_department_id=3 WHERE id IN ($1,$2)`, actor, foreign); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE auth_user SET workplace_ngdu_id=1,workplace_department_id=2,manager_account_id=$1 WHERE id=$2`, foreign, visible); e != nil {
		t.Fatal(e)
	}
	page, e := r.ListPeople(ctx, actor, domain.PeopleQuery{Limit: 1})
	if e != nil || len(page.Items) != 1 || page.Items[0].ID != visible || page.NextCursor != nil || page.Items[0].Manager != nil {
		t.Fatalf("scope before limit: %+v %v", page, e)
	}
	rows, e := r.PeopleTable(ctx, actor, domain.TableRequest{PageSize: 1, Query: domain.TableQuery{Version: 1}})
	if e != nil || len(rows.Items) != 1 || rows.Items[0].ID != visible || rows.HasMore || rows.Items[0].Manager != nil {
		t.Fatalf("table scope: %+v %v", rows, e)
	}
	profile, e := r.EmployeeProfile(ctx, actor, visible)
	if e != nil || profile.Manager != nil {
		t.Fatalf("manager projection: %+v %v", profile, e)
	}
	_, e = r.EmployeeProfile(ctx, actor, foreign)
	rbacReadErrorKind(t, e, domain.Missing)
	tree, e := r.OrganizationTreePeople(ctx, actor, domain.OrganizationTreeQuery{})
	if e != nil || len(tree) != 1 || tree[0].ID != visible {
		t.Fatalf("tree scope: %+v %v", tree, e)
	}
	// Legacy restrictions intersect; empty IDs deny all, while nil means unrestricted.
	for _, tc := range []struct {
		scope string
		want  int
	}{
		{`{"funds":[],"ngdus":[1],"departments":[2]}`, 1},
		{`{"funds":[],"ngdus":[],"departments":[2]}`, 0},
		{`{"funds":[]}`, 3},
	} {
		if _, e = p.Exec(ctx, `UPDATE auth_user SET organization_scope=NULL,scope=$1 WHERE id=$2`, tc.scope, actor); e != nil {
			t.Fatal(e)
		}
		page, e = r.ListPeople(ctx, actor, domain.PeopleQuery{Limit: 100})
		if e != nil || len(page.Items) != tc.want {
			t.Fatalf("legacy %s: %+v %v", tc.scope, page, e)
		}
	}
}

func TestPeopleTableTrustedFullReadBeyondPublicPage(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	r := postgres.New(p)
	actor := rbacReadUser(t, p, "reader", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	if _, e := p.Exec(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope) SELECT 'bulk-'||i,'Person '||i,'hash','viewer','{"funds":[]}' FROM generate_series(1,125) i`); e != nil {
		t.Fatal(e)
	}
	rows, e := r.PeopleTable(ctx, actor, domain.TableRequest{PageSize: 50000, Query: domain.TableQuery{Version: 1}})
	if e != nil || len(rows.Items) != 126 || rows.HasMore {
		t.Fatalf("full rows: %d more=%v error=%v", len(rows.Items), rows.HasMore, e)
	}
}
