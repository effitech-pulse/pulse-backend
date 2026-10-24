package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strconv"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// ApplyDemoSeed сериализует seed с любыми DML в целевой схеме. Все строки и
// паспорт коммитятся вместе; отмена COPY/контекста откатывает весь набор.
func (r *Repository) ApplyDemoSeed(ctx context.Context, p domain.DemoSeedPlan, credentials []domain.DemoCredential, profiles []domain.DemoWellProfile, stream domain.DemoTelemetryStream) (out domain.DemoSeedResult, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(context.Background())
	var schema string
	if err = tx.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		return out, err
	}
	if schema == "public" || schema == "information_schema" || strings.HasPrefix(schema, "pg_") {
		return out, fmt.Errorf("demo requires a dedicated non-public schema")
	}
	// DDL уже должен быть выполнен явно: никаких implicit migrations.
	var version int
	if err = tx.QueryRow(ctx, "SELECT max(version) FROM backend_schema_migration").Scan(&version); err != nil || version != 17 {
		return out, fmt.Errorf("explicit migration to schema17 required")
	}
	rows, err := tx.Query(ctx, "SELECT tablename FROM pg_tables WHERE schemaname=$1 ORDER BY tablename", schema)
	if err != nil {
		return out, err
	}
	tables := []string{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			rows.Close()
			return out, err
		}
		tables = append(tables, name)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	for _, table := range tables {
		if _, err = tx.Exec(ctx, "LOCK TABLE "+pgx.Identifier{schema, table}.Sanitize()+" IN ACCESS EXCLUSIVE MODE"); err != nil {
			return out, err
		}
	}
	var fingerprint string
	var count int64
	err = tx.QueryRow(ctx, "SELECT fingerprint,measurements FROM demo_seed_manifest WHERE id=true").Scan(&fingerprint, &count)
	if err == nil {
		if fingerprint != p.Fingerprint {
			return out, fmt.Errorf("demo dataset has incompatible parameters")
		}
		for _, c := range credentials {
			var hash string
			if e := tx.QueryRow(ctx, "SELECT password_hash FROM auth_user WHERE login=$1", c.Login).Scan(&hash); e != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(c.Password)) != nil {
				return out, fmt.Errorf("existing demo credentials do not match")
			}
		}
		return domain.DemoSeedResult{NoOp: true, Measurements: count}, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	allowed := map[string]bool{"alembic_version": true, "backend_schema_migration": true, "auth_role": true, "auth_role_permission": true, "auth_rbac_state": true, "file_input_budget": true, "file_job_runtime": true}
	for _, table := range tables {
		if allowed[table] {
			continue
		}
		var n int64
		q, args, e := build(sqlBuilder.Select("count(*)").From(pgx.Identifier{schema, table}.Sanitize()))
		if e != nil {
			return out, e
		}
		if e = tx.QueryRow(ctx, q, args...).Scan(&n); e != nil {
			return out, e
		}
		if n != 0 {
			return out, fmt.Errorf("target schema contains foreign data in %s", table)
		}
	}
	var pristine bool
	if err = tx.QueryRow(ctx, `SELECT (SELECT count(*)=1 AND bool_and(budget_key='global' AND retained_bytes=0 AND retained_count=0) FROM file_input_budget) AND (SELECT count(*)=1 AND bool_and(key='execution' AND job_id IS NULL AND fence IS NULL AND lease_until IS NULL) FROM file_job_runtime) AND (SELECT count(*)=1 AND bool_and(revision=1 AND activated_at IS NULL) FROM auth_rbac_state)`).Scan(&pristine); err != nil || !pristine {
		return out, fmt.Errorf("target migration baseline has changed")
	}
	for _, key := range []string{"admin", "technologist", "viewer"} {
		actual, e := list[struct {
			Key domain.Permission `json:"permission_key"`
		}](ctx, tx, sqlBuilder.Select("permission_key").From("auth_role_permission p").Join("auth_role r ON r.id=p.role_id").Where(sq.Eq{"r.builtin_key": key}).OrderBy("permission_key"))
		if e != nil {
			return out, e
		}
		keys := make([]domain.Permission, 0, len(actual))
		for _, v := range actual {
			keys = append(keys, v.Key)
		}
		slices.Sort(keys)
		want := domain.BuiltinAccessPermissions(key)
		slices.Sort(want)
		if !slices.Equal(keys, want) {
			return out, fmt.Errorf("target builtin permissions have changed")
		}
	}
	var builtin int
	if err = tx.QueryRow(ctx, "SELECT count(*) FROM auth_role").Scan(&builtin); err != nil || builtin != 3 {
		return out, fmt.Errorf("target roles are not pristine")
	}
	var readRole, techRole, adminRole int64
	for key, dest := range map[string]*int64{"viewer": &readRole, "technologist": &techRole, "admin": &adminRole} {
		if err = tx.QueryRow(ctx, "SELECT id FROM auth_role WHERE builtin_key=$1", key).Scan(dest); err != nil {
			return out, err
		}
	}
	insert := func(table string, columns []string, values ...any) error {
		_, e := execute(ctx, tx, sqlBuilder.Insert(table).Columns(columns...).Values(values...))
		return e
	}
	insertID := func(table string, columns []string, values ...any) (int64, error) {
		q, args, e := build(sqlBuilder.Insert(table).Columns(columns...).Values(values...).Suffix("RETURNING id"))
		if e != nil {
			return 0, e
		}
		var id int64
		e = tx.QueryRow(ctx, q, args...).Scan(&id)
		return id, e
	}
	var ngdus [2]int64
	var groups [2]int64
	var departments [6]int64
	for i := range ngdus {
		ngdus[i] = int64(91001 + i)
		err = insert("ngdu", []string{"id", "name"}, ngdus[i], fmt.Sprintf("ДЕМО НГДУ %c", 'A'+i))
		if err != nil {
			return out, err
		}
		groups[i], err = insertID("auth_group", []string{"name", "description"}, fmt.Sprintf("ДЕМО команда %c", 'A'+i), "Синтетические пользователи; группа даёт только чтение")
		if err != nil {
			return out, err
		}
		if err = insert("auth_group_role", []string{"group_id", "role_id"}, groups[i], readRole); err != nil {
			return out, err
		}
	}
	for i := range departments {
		departments[i] = int64(92001 + i)
		err = insert("department", []string{"id", "name"}, departments[i], fmt.Sprintf("ДЕМО цех %d", i+1))
		if err != nil {
			return out, err
		}
	}
	editor, err := insertID("auth_role", []string{"name", "description"}, "ДЕМО редактор карточек", "Правка метаданных в личной области")
	if err != nil {
		return out, err
	}
	for _, key := range []string{"wells.read", "wells.update"} {
		if err = insert("auth_role_permission", []string{"role_id", "permission_key"}, editor, key); err != nil {
			return out, err
		}
	}
	leader, err := insertID("auth_role", []string{"name", "description"}, "ДЕМО руководитель", "Управление сотрудниками своего НГДУ без глобального управления")
	if err != nil {
		return out, err
	}
	for _, key := range []string{"users.read", "users.update", "users.scope.assign", "users.create", "roles.read", "groups.read", "users.roles.assign", "users.groups.assign"} {
		if err = insert("auth_role_permission", []string{"role_id", "permission_key"}, leader, key); err != nil {
			return out, err
		}
	}
	users := make([]int64, 10)
	// Индексы: admin, leaderA, A1..A4, leaderB, B1, viewerB1, B2.
	shops := []int{-1, -1, 0, 1, 2, 3, -1, 4, 4, 5}
	for i, c := range credentials {
		if err = ctx.Err(); err != nil {
			return out, err
		}
		team := 0
		if i >= 6 {
			team = 1
		}
		ngdu := ngdus[team]
		scope := domain.AccessScope{Funds: []string{"operational", "presentation"}}
		organization := domain.OrganizationScope{Kind: "organization"}
		role := "technologist"
		if i != 0 {
			scope.NGDUs = &[]int64{ngdu}
			organization = domain.OrganizationScope{Kind: "ngdu", NGDUID: &ngdu}
		}
		if shops[i] >= 0 {
			dept := departments[shops[i]]
			scope.Departments = &[]int64{dept}
			organization.Kind = "department"
			organization.DepartmentID = &dept
		}
		if i == 0 {
			role = "admin"
		}
		if i == 8 {
			role = "viewer"
		}
		hash, e := bcrypt.GenerateFromPassword([]byte(c.Password), bcrypt.DefaultCost)
		if e != nil {
			return out, e
		}
		rawScope, _ := json.Marshal(scope)
		rawOrg, _ := json.Marshal(organization)
		users[i], err = insertID("auth_user", []string{"login", "name", "password_hash", "role", "scope", "organization_scope", "created_at"}, c.Login, "ДЕМО "+c.Login, string(hash), role, rawScope, rawOrg, p.Start)
		if err != nil {
			return out, err
		}
		roles := []int64{techRole, editor}
		if i == 0 {
			roles = []int64{adminRole}
		}
		if i == 8 {
			roles = nil
		}
		if i == 1 || i == 6 {
			roles = append(roles, leader)
		}
		for _, id := range roles {
			if err = insert("auth_user_role", []string{"user_id", "role_id"}, users[i], id); err != nil {
				return out, err
			}
		}
		if i != 0 {
			if err = insert("auth_group_member", []string{"group_id", "user_id"}, groups[team], users[i]); err != nil {
				return out, err
			}
		}
	}
	// История начальных назначений содержит реальный persisted снимок.
	admin, err := authorization(ctx, tx, users[0])
	if err != nil {
		return out, err
	}
	adminRoles, _ := json.Marshal(admin.Assignments.Roles)
	audit := func(at time.Time, actor int, method, path string, status int) error {
		return insert("action_log", []string{"ts", "actor", "method", "path", "status_code"}, at, credentials[actor].Login, method, path, status)
	}
	for i, id := range users {
		a, e := authorization(ctx, tx, id)
		if e != nil {
			return out, e
		}
		state, _ := json.Marshal(a)
		if err = insert("auth_access_event", []string{"actor_id", "actor_roles", "before_state", "after_state", "request_id", "created_at"}, users[0], adminRoles, json.RawMessage(`{}`), state, fmt.Sprintf("synthetic-initial-%d", i), p.Start); err != nil {
			return out, err
		}
		if err = audit(p.Start, 0, "POST", "/api/v1/auth/users", 201); err != nil {
			return out, err
		}
	}
	techForShop := []int{2, 3, 4, 5, 7, 9}
	for w := 0; w < p.Wells; w++ {
		shop := w / p.Options.WellsPerDepartment
		team := 0
		if shop >= 4 {
			team = 1
		}
		number := fmt.Sprintf("ДЕМО-%03d", w+1)
		id, e := insertID("well", []string{"well_number", "ngdu", "department", "active", "fund_type"}, number, ngdus[team], departments[shop], true, "operational")
		if e != nil {
			return out, e
		}
		// Реальная правка карточки руководителем своего НГДУ с before/after.
		before, e := one[domain.Well](ctx, tx, sqlBuilder.Select(wellColumns).From("well").Where(sq.Eq{"id": id}))
		if e != nil {
			return out, e
		}
		metadataActor := 1
		if team == 1 {
			metadataActor = 6
		}
		authority, e := authorization(ctx, tx, users[metadataActor])
		if e != nil {
			return out, e
		}
		if e = authority.Require("wells.update"); e != nil || !authority.AllowsWell(before) {
			return out, fmt.Errorf("demo metadata actor is unauthorized")
		}
		responsible := "ДЕМО " + credentials[techForShop[shop]].Login
		if _, e = execute(ctx, tx, sqlBuilder.Update("well").Set("responsible", responsible).Set("revision", 2).Where(sq.Eq{"id": id})); e != nil {
			return out, e
		}
		after := before
		after.Revision = 2
		after.Responsible = &responsible
		b, _ := json.Marshal(before)
		a, _ := json.Marshal(after)
		actor, _ := json.Marshal(domain.ReviewActor{ID: "account:" + strconv.FormatInt(users[metadataActor], 10), Name: "ДЕМО " + credentials[metadataActor].Login, Authenticated: true})
		at := p.Start.Add(time.Duration(p.Hours/2) * time.Hour)
		if e = insert("well_event", []string{"well_id", "revision", "kind", "actor", "reason", "before_state", "after_state", "created_at"}, id, 2, "metadata", actor, "Синтетическая правка ответственного", b, a, at); e != nil {
			return out, e
		}
		if e = audit(at, metadataActor, "PATCH", fmt.Sprintf("/api/v1/wells/%d", id), 200); e != nil {
			return out, e
		}
		// Truth профиля разделяют генератор и инциденты, не telemetry values.
		incidentAuthority, e := authorization(ctx, tx, users[techForShop[shop]])
		if e != nil {
			return out, e
		}
		if e = incidentAuthority.Require("incidents.create"); e != nil || !incidentAuthority.AllowsWell(after) {
			return out, fmt.Errorf("demo incident actor is unauthorized")
		}
		for _, h := range profiles[w].FailureHours {
			if h < 0 {
				continue
			}
			at = p.Start.Add(time.Duration(h) * time.Hour)
			if e = insert("incident", []string{"well_id", "failure_type", "failure_date", "days_before", "created_at"}, id, profiles[w].FailureType, at.Format(time.DateOnly), 12, at); e != nil {
				return out, e
			}
			if e = audit(at, techForShop[shop], "POST", fmt.Sprintf("/api/v1/wells/%d/incidents", id), 201); e != nil {
				return out, e
			}
		}
		// COPY получает строку лениво: память ограничена одним рядом, не годом.
		source := newDemoCopySource(ctx, stream, w, "pulse:"+strconv.FormatInt(id, 10))
		n, e := tx.CopyFrom(ctx, pgx.Identifier{"telemetry_measurement"}, []string{"well_id", "measured_at", "values", "quality", "source_id"}, source)
		source.stop()
		if e != nil {
			return out, e
		}
		out.Measurements += n
	}
	for at := p.Start; at.Before(p.End); at = at.AddDate(0, 0, 1) {
		for i := range users {
			loginAt := at.Add(time.Duration(8*60+i) * time.Minute)
			logoutAt := at.Add(time.Duration(17*60+i) * time.Minute)
			if !logoutAt.Before(p.End) {
				continue
			}
			if err = audit(loginAt, i, "POST", "/api/v1/auth/login", 200); err != nil {
				return out, err
			}
			if err = audit(logoutAt, i, "POST", "/api/v1/auth/logout", 204); err != nil {
				return out, err
			}
		}
	}
	passport, _ := json.Marshal(p)
	if err = insert("demo_seed_manifest", []string{"fingerprint", "passport", "measurements"}, p.Fingerprint, passport, out.Measurements); err != nil {
		return out, err
	}
	if _, err = execute(ctx, tx, sqlBuilder.Update("auth_rbac_state").Set("activated_at", p.Start).Set("revision", 2).Where(sq.Eq{"id": true})); err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

// demoCopySource использует синхронный pull поверх generator callback через
// iter.Pull: никакие горутины/каналы не переживают отменённый COPY.

type demoCopySource struct {
	next    func() (domain.DemoMeasurement, bool)
	stop    func()
	current domain.DemoMeasurement
	err     error
	wellID  string
}

func newDemoCopySource(ctx context.Context, stream domain.DemoTelemetryStream, well int, wellID string) *demoCopySource {
	s := &demoCopySource{wellID: wellID}
	s.next, s.stop = iter.Pull(func(yield func(domain.DemoMeasurement) bool) {
		s.err = stream(ctx, well, func(m domain.DemoMeasurement) error {
			if !yield(m) {
				return context.Canceled
			}
			return nil
		})
	})
	return s
}
func (s *demoCopySource) Next() bool { var ok bool; s.current, ok = s.next(); return ok }
func (s *demoCopySource) Values() ([]any, error) {
	raw, err := json.Marshal(s.current.Values)
	return []any{s.wellID, s.current.At, raw, "synthetic", "demo_year_v1"}, err
}
func (s *demoCopySource) Err() error { return s.err }
