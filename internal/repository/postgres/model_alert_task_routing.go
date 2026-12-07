package postgres

import (
	"context"
	"reflect"
	"slices"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type modelTaskPerson struct {
	ID             int64
	Name, FullName string
	Manager        *int64
	Erased         bool
	Authorization  *domain.AuthorizationSnapshot
}
type modelTaskFrame struct {
	People []modelTaskPerson
	IDs    []int64
}

func modelTaskName(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
func (r *Repository) WithModelAlertTasks(enabled bool, taskAppScope, taskCohortVersion string) *Repository {
	if taskAppScope == "research" {
		taskCohortVersion = ""
	}
	r.modelAlertTasksEnabled = enabled
	r.modelTaskAppScope = taskAppScope
	r.modelTaskCohortVersion = taskCohortVersion
	return r
}
func (r *Repository) modelTaskCandidates(ctx context.Context, tx pgx.Tx, source string, extra []int64) (modelTaskFrame, error) {
	var f modelTaskFrame
	rows, e := tx.Query(ctx, `SELECT id,name,CASE WHEN first_name IS NOT NULL AND last_name IS NOT NULL THEN concat_ws(' ',last_name,first_name,middle_name) ELSE '' END,manager_account_id,EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=u.id) FROM auth_user u ORDER BY id`)
	if e != nil {
		return f, e
	}
	all := []modelTaskPerson{}
	for rows.Next() {
		var p modelTaskPerson
		if e = rows.Scan(&p.ID, &p.Name, &p.FullName, &p.Manager, &p.Erased); e != nil {
			rows.Close()
			return f, e
		}
		all = append(all, p)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return f, e
	}
	rows, e = tx.Query(ctx, `SELECT w.responsible FROM well w JOIN app_cohort_member m ON m.well_id=w.id WHERE m.version=$1`, source)
	if e != nil {
		return f, e
	}
	names := map[string]bool{}
	for rows.Next() {
		var name *string
		if e = rows.Scan(&name); e != nil {
			rows.Close()
			return f, e
		}
		if name != nil {
			names[modelTaskName(*name)] = true
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return f, e
	}
	delete(names, "")
	ids := slices.Clone(extra)
	for _, p := range all {
		if names[modelTaskName(p.Name)] || names[modelTaskName(p.FullName)] {
			ids = append(ids, p.ID)
			if p.Manager != nil {
				ids = append(ids, *p.Manager)
			}
		}
	}
	rows, e = tx.Query(ctx, `SELECT viewer_id FROM ua_employee_grant g WHERE app_scope=$1 AND cohort_version=$2 AND revoked_at IS NULL AND permission IN('ua.tasks.employee.manage','ua.work.employee.read') AND EXISTS(SELECT 1 FROM app_cohort_member m JOIN well w ON w.id=m.well_id WHERE m.version=$3 AND(g.org_kind='organization' OR(g.ngdu_id=w.ngdu AND(g.org_kind='ngdu' OR g.department_id=w.department)))) UNION SELECT assignee_id FROM ua_task WHERE source_kind='model_alert' AND app_scope=$1 AND cohort_version=$2 AND source_cohort_version=$3 AND assignee_id IS NOT NULL AND status IN('assigned','in_progress')`, r.modelTaskAppScope, r.modelTaskCohortVersion, source)
	if e != nil {
		return f, e
	}
	for rows.Next() {
		var id int64
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return f, e
		}
		ids = append(ids, id)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return f, e
	}
	slices.Sort(ids)
	f.IDs = slices.Compact(ids)
	for _, p := range all {
		if slices.Contains(f.IDs, p.ID) {
			f.People = append(f.People, p)
		}
	}
	return f, nil
}
func (r *Repository) prepareModelTaskPublicationTx(ctx context.Context, tx pgx.Tx, source string, extra []int64) (modelTaskFrame, error) {
	if !r.modelAlertTasksEnabled {
		return modelTaskFrame{}, nil
	}
	f, e := r.modelTaskCandidates(ctx, tx, source, extra)
	if e != nil {
		return f, e
	}
	if e = uaLockUsers(ctx, tx, f.IDs); e != nil {
		return f, e
	}
	return f, nil
}
func (r *Repository) validateModelTaskFrame(ctx context.Context, tx pgx.Tx, source string, f modelTaskFrame) error {
	current, e := r.modelTaskCandidates(ctx, tx, source, f.IDs)
	if e != nil {
		return e
	}
	if !slices.Equal(current.IDs, f.IDs) || !reflect.DeepEqual(current.People, f.People) {
		return domain.UAErrorf(domain.Duplicate, "routing_changed")
	}
	return nil
}
func modelPersonVisible(ctx context.Context, tx pgx.Tx, p modelTaskPerson, well int64, permissions ...domain.Permission) (domain.AuthorizationSnapshot, bool, error) {
	var a domain.AuthorizationSnapshot
	var e error
	if p.Authorization != nil {
		a = *p.Authorization
	} else {
		a, e = authorization(ctx, tx, p.ID)
		if e != nil {
			return a, false, e
		}
	}
	if p.Erased || !a.Active || a.Organization == nil || a.Require(permissions...) != nil {
		return a, false, nil
	}
	q, args, e := build(sqlBuilder.Select("id").From("well").Where(sq.Eq{"id": well}).Where(visibleWellPredicate(a, "")))
	if e != nil {
		return a, false, e
	}
	var id int64
	e = tx.QueryRow(ctx, q, args...).Scan(&id)
	if e == pgx.ErrNoRows {
		return a, false, nil
	}
	return a, e == nil, e
}
func (r *Repository) modelManagerAllowed(ctx context.Context, tx pgx.Tx, p modelTaskPerson, well int64) (domain.AuthorizationSnapshot, bool, error) {
	a, ok, e := modelPersonVisible(ctx, tx, p, well, domain.UATasksSelf, domain.UATasksEmployeeManage, domain.UAWorkEmployeeRead, "wells.read", "alerts.read")
	if e != nil || !ok {
		return a, ok, e
	}
	var grants bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_employee_grant g JOIN ua_employee_grant rd ON rd.viewer_id=g.viewer_id AND rd.subject_id=g.subject_id AND rd.app_scope=g.app_scope AND rd.cohort_version=g.cohort_version JOIN auth_user u ON u.id=g.subject_id JOIN well w ON w.id=$4 WHERE g.viewer_id=$1 AND g.app_scope=$2 AND g.cohort_version=$3 AND g.permission='ua.tasks.employee.manage' AND rd.permission='ua.work.employee.read' AND g.revoked_at IS NULL AND rd.revoked_at IS NULL AND u.active AND(u.organization_scope->>'kind'='organization' OR(u.organization_scope->>'ngdu_id'=w.ngdu::text AND(u.organization_scope->>'kind'='ngdu' OR u.organization_scope->>'department_id'=w.department::text))) AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=u.id) AND(g.org_kind='organization' OR(g.ngdu_id=w.ngdu AND(g.org_kind='ngdu' OR g.department_id=w.department))) AND(rd.org_kind='organization' OR(rd.ngdu_id=w.ngdu AND(rd.org_kind='ngdu' OR rd.department_id=w.department))))`, p.ID, r.modelTaskAppScope, r.modelTaskCohortVersion, well).Scan(&grants)
	return a, grants, e
}
func (r *Repository) resolveModelTask(ctx context.Context, tx pgx.Tx, well int64, f modelTaskFrame) (int64, domain.OrganizationScope, bool, string, error) {
	if r.modelTaskAppScope == "cohort" {
		var member bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_cohort_member WHERE version=$1 AND well_id=$2)`, r.modelTaskCohortVersion, well).Scan(&member); e != nil {
			return 0, domain.OrganizationScope{}, false, "", e
		}
		if !member {
			return 0, domain.OrganizationScope{}, false, "owner_out_of_scope", nil
		}
	}
	var responsible *string
	if e := tx.QueryRow(ctx, `SELECT responsible FROM well WHERE id=$1 FOR SHARE`, well).Scan(&responsible); e != nil {
		return 0, domain.OrganizationScope{}, false, "", e
	}
	name := ""
	if responsible != nil {
		name = modelTaskName(*responsible)
	}
	owners := []modelTaskPerson{}
	for _, p := range f.People {
		if name != "" && (name == modelTaskName(p.Name) || name == modelTaskName(p.FullName)) {
			owners = append(owners, p)
		}
	}
	reason := "owner_missing"
	if len(owners) > 1 {
		reason = "owner_ambiguous"
	} else if len(owners) == 1 {
		p := owners[0]
		a, ok, e := modelPersonVisible(ctx, tx, p, well, domain.UATasksSelf, "wells.read", "alerts.read", "alerts.review")
		if e != nil {
			return 0, domain.OrganizationScope{}, false, "", e
		}
		if ok {
			return p.ID, *a.Organization, false, "", nil
		}
		reason = "permissions_missing"
		if p.Erased {
			reason = "subject_erased"
		} else if !a.Active {
			reason = "owner_inactive"
		} else if a.Organization == nil {
			reason = "owner_out_of_scope"
		}
		if p.Manager != nil && !p.Erased && a.Organization != nil {
			for _, manager := range f.People {
				if manager.ID == *p.Manager {
					ma, ok, e := r.modelManagerAllowed(ctx, tx, manager, well)
					if e != nil {
						return 0, domain.OrganizationScope{}, false, "", e
					}
					if ok && uaOrgAllows(ma, a, *a.Organization) {
						return manager.ID, *ma.Organization, true, reason, nil
					}
				}
			}
		}
	}
	type candidate struct {
		id   int64
		org  domain.OrganizationScope
		rank int
	}
	best := []candidate{}
	rank := 0
	for _, p := range f.People {
		a, ok, e := r.modelManagerAllowed(ctx, tx, p, well)
		if e != nil {
			return 0, domain.OrganizationScope{}, false, "", e
		}
		if !ok {
			continue
		}
		n := 1
		if a.Organization.Kind == "ngdu" {
			n = 2
		} else if a.Organization.Kind == "department" {
			n = 3
		}
		if n > rank {
			best = nil
			rank = n
		}
		if n == rank {
			best = append(best, candidate{p.ID, *a.Organization, n})
		}
	}
	if len(best) == 1 {
		return best[0].id, best[0].org, true, reason, nil
	}
	if len(best) > 1 {
		reason = "manager_ambiguous"
	} else {
		reason = "manager_missing"
	}
	return 0, domain.OrganizationScope{}, false, reason, nil
}

// modelTaskFrameAuthorizations читает union один раз на locked account в текущей
// transaction. Проверка конкретной well остаётся отдельным запросом для каждой well.
func modelTaskFrameAuthorizations(ctx context.Context, tx pgx.Tx, f modelTaskFrame) (modelTaskFrame, error) {
	f.People = slices.Clone(f.People)
	for i := range f.People {
		a, e := authorization(ctx, tx, f.People[i].ID)
		if e != nil {
			return f, e
		}
		f.People[i].Authorization = &a
	}
	return f, nil
}
