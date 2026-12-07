package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// ReadStandSeedOperation возвращает original immutable request для retry,
// никогда не восстанавливая expected_revision из текущего изменённого объекта.
func (r *Repository) ReadStandSeedOperation(ctx context.Context, target, key string) (domain.StandSeedOperation, bool, error) {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return domain.StandSeedOperation{}, false, e
	}
	defer tx.Rollback(ctx)
	op, e := loadStandSeedOperationTx(ctx, tx, target, key)
	if errors.Is(e, pgx.ErrNoRows) {
		return domain.StandSeedOperation{}, false, nil
	}
	if e != nil {
		return op, false, e
	}
	return op, true, tx.Commit(ctx)
}
func standSeedPlanTx(ctx context.Context, tx pgx.Tx, target string) (domain.StandSeedPlan, error) {
	var p domain.StandSeedPlan
	var raw []byte
	e := tx.QueryRow(ctx, `SELECT plan FROM stand_seed_manifest WHERE target_id=$1 FOR SHARE`, target).Scan(&raw)
	if e != nil {
		return p, e
	}
	if e = json.Unmarshal(raw, &p); e != nil {
		return p, e
	}
	canonical, e := service.PlanStandSeed(p.Config)
	if e != nil || !reflect.DeepEqual(canonical, p) {
		return p, standSeedConflict()
	}
	return p, nil
}
func standSeedObjectTx(ctx context.Context, tx pgx.Tx, target, kind, key string) (domain.StandSeedObject, error) {
	var v domain.StandSeedObject
	e := tx.QueryRow(ctx, `SELECT kind,object_key,object_id,original_sha256,original_revision FROM stand_seed_object WHERE target_id=$1 AND kind=$2 AND object_key=$3`, target, kind, key).Scan(&v.Kind, &v.Key, &v.ObjectID, &v.OriginalSHA256, &v.OriginalRevision)
	return v, e
}

// StandSeedOwnedObject разрешает logical key только через immutable ownership.
func (r *Repository) StandSeedOwnedObject(ctx context.Context, target, kind, key string) (domain.StandSeedObject, error) {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return domain.StandSeedObject{}, e
	}
	defer tx.Rollback(ctx)
	v, e := standSeedObjectTx(ctx, tx, target, kind, key)
	if e != nil {
		return v, e
	}
	return v, tx.Commit(ctx)
}
func standSeedHash(v any) (string, error) {
	raw, e := json.Marshal(v)
	if e != nil {
		return "", e
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
func standSeedRequireFullTx(ctx context.Context, tx pgx.Tx, permission domain.Permission) error {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || !p.Authenticated || p.AccountID == nil || p.Mechanism != "session" || !domain.RBACEnforced(ctx) {
		return domain.NewError(domain.Forbidden, "personal_seed_operator_required")
	}
	a, e := currentScopeAuthorization(ctx, tx, permission)
	if e != nil {
		return e
	}
	if !a.FullApplicationScope() {
		return domain.NewError(domain.Forbidden, "full_seed_scope_required")
	}
	return nil
}
func standSeedCatalogIntent(p domain.StandSeedPlan, op domain.StandSeedOperation) (service.StandSeedDomainIntent, error) {
	var in service.StandSeedDomainIntent
	if e := json.Unmarshal(op.Request.Body, &in); e != nil {
		return in, e
	}
	expected := service.StandSeedDomainIntent{Kind: in.Kind, Ordinal: in.Ordinal}
	i := in.Ordinal
	switch in.Kind {
	case "ngdu":
		if i < 0 || i >= len(p.Organizations) {
			return in, standSeedConflict()
		}
		expected.Key = p.Organizations[i].Key
	case "department":
		if i < 0 || i >= len(p.Departments) {
			return in, standSeedConflict()
		}
		expected.Key = p.Departments[i].Key
	case "well":
		if i < 0 || i >= len(p.Members) {
			return in, standSeedConflict()
		}
		expected.Key = p.Members[i].Number
		expected.DepartmentKey = p.Members[i].DepartmentKey
	case "account":
		if i < 0 || i >= len(p.Personas) {
			return in, standSeedConflict()
		}
		expected.Key = p.Personas[i].Login
		expected.DepartmentKey = p.Personas[i].DepartmentKey
	default:
		return in, standSeedConflict()
	}
	key := in.Kind + "/" + in.Key
	hash, e := domain.StandSeedRequestCommitment(op.Request)
	raw, _ := json.Marshal(expected)
	var actual any
	var want any
	_ = json.Unmarshal(op.Request.Body, &actual)
	_ = json.Unmarshal(raw, &want)
	if e != nil || hash != op.Commitment || !reflect.DeepEqual(actual, want) || in != expected || op.Key != key || op.Request.ExpectedRevision != 0 || op.Request.RequestID != service.DevOperationID(domain.DevSeedPlan{Fingerprint: p.Fingerprint}, key) {
		return in, standSeedConflict()
	}
	return in, nil
}

// ApplyStandSeedCatalogObject атомарно создаёт только новый catalog object и
// его ownership/receipt; occupied SKW/aliases никогда не adopt-ятся/renumber-ятся.
func (r *Repository) ApplyStandSeedCatalogObject(ctx context.Context, op domain.StandSeedOperation) (domain.StandSeedReceipt, error) {
	return r.applyStandSeedObject(ctx, op, "")
}

// ApplyStandSeedAccount использует пароль только при первом INSERT. Completed
// replay не сравнивает и не заменяет изменённый пользователем password/hash.
func (r *Repository) ApplyStandSeedAccount(ctx context.Context, op domain.StandSeedOperation, password string) (domain.StandSeedReceipt, error) {
	return r.applyStandSeedObject(ctx, op, password)
}
func (r *Repository) applyStandSeedObject(ctx context.Context, op domain.StandSeedOperation, password string) (domain.StandSeedReceipt, error) {
	var out domain.StandSeedReceipt
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	p, e := standSeedPlanTx(ctx, tx, op.TargetID)
	if e != nil {
		return out, e
	}
	in, e := standSeedCatalogIntent(p, op)
	if e != nil {
		return out, e
	}
	if in.Kind == "account" {
		if _, e = lockAccessGraph(ctx, tx); e != nil {
			return out, e
		}
	}
	permission := domain.Permission("references.create")
	if in.Kind == "well" {
		permission = "wells.create"
	}
	if in.Kind == "account" {
		permission = "users.create"
	}
	if e = standSeedRequireFullTx(ctx, tx, permission); e != nil {
		return out, e
	}
	saved, e := loadStandSeedOperationTx(ctx, tx, op.TargetID, op.Key)
	if e != nil {
		return out, e
	}
	if e = checkStandSeedOperation(saved, op); e != nil {
		return out, e
	}
	if saved.State == "completed" {
		return *saved.Receipt, tx.Commit(ctx)
	}
	var id, revision int64
	var payload any
	switch in.Kind {
	case "ngdu":
		// ngdu has no sequence. The short table lock makes allocation deterministic
		// at first commit without reserving/co-opting an existing manual reference.
		if _, e = tx.Exec(ctx, `LOCK TABLE ngdu IN SHARE ROW EXCLUSIVE MODE`); e != nil {
			return out, e
		}
		v := p.Organizations[in.Ordinal]
		var occupied bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ngdu WHERE name=$1)`, v.Name).Scan(&occupied); e != nil {
			return out, e
		}
		if occupied {
			return out, standSeedConflict()
		}
		if e = tx.QueryRow(ctx, `SELECT COALESCE(max(id),0)+1 FROM ngdu`).Scan(&id); e != nil {
			return out, e
		}
		if id < 1 || id > 2147483647 {
			return out, standSeedConflict()
		}
		if _, e = execute(ctx, tx, sqlBuilder.Insert("ngdu").Columns("id", "name").Values(id, v.Name)); e != nil {
			return out, translate(e)
		}
		payload = domain.Reference{ID: id, Name: v.Name}
	case "department":
		v := p.Departments[in.Ordinal]
		if _, e = standSeedObjectTx(ctx, tx, op.TargetID, "ngdu", v.NGDUKey); e != nil {
			return out, e
		}
		if _, e = tx.Exec(ctx, `LOCK TABLE department IN SHARE ROW EXCLUSIVE MODE`); e != nil {
			return out, e
		}
		if e = tx.QueryRow(ctx, `SELECT COALESCE(max(id),0)+1 FROM department`).Scan(&id); e != nil {
			return out, e
		}
		if id < 1 || id > 2147483647 {
			return out, standSeedConflict()
		}
		if _, e = execute(ctx, tx, sqlBuilder.Insert("department").Columns("id", "name").Values(id, v.Name)); e != nil {
			return out, translate(e)
		}
		payload = domain.Reference{ID: id, Name: v.Name}
	case "well":
		v := p.Members[in.Ordinal]
		ngdu, e := standSeedObjectTx(ctx, tx, op.TargetID, "ngdu", v.NGDUKey)
		if e != nil {
			return out, e
		}
		dep, e := standSeedObjectTx(ctx, tx, op.TargetID, "department", v.DepartmentKey)
		if e != nil {
			return out, e
		}
		if _, e = tx.Exec(ctx, `LOCK TABLE well IN SHARE ROW EXCLUSIVE MODE`); e != nil {
			return out, e
		}
		var occupied bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM well WHERE well_number=$1 OR unitek_id=$2 OR armits_id=$3)`, v.Number, v.UnitekID, v.ArmitsID).Scan(&occupied); e != nil {
			return out, e
		}
		if occupied {
			return out, standSeedConflict()
		}
		r.uaEligibilityHookTx(ctx, tx)
		w, e := mutate[domain.Well](ctx, tx, sqlBuilder.Insert("well").Columns("well_number", "unitek_id", "armits_id", "ngdu", "department", "fund_type", "active").Values(v.Number, v.UnitekID, v.ArmitsID, ngdu.ObjectID, dep.ObjectID, "presentation", true).Suffix("RETURNING "+wellColumns))
		if e != nil {
			return out, e
		}
		id = w.ID
		revision = w.Revision
		payload = w
	case "account":
		if len(password) < 24 || len(password) > 72 {
			return out, domain.NewError(domain.Invalid, "private_random_credential_required")
		}
		v := p.Personas[in.Ordinal]
		// Re-read current graph under the normal graph→user serialization lock.
		if e = standSeedRequireFullTx(ctx, tx, "users.create"); e != nil {
			return out, e
		}
		before, e := readAccessGraphUnchecked(ctx, tx, *mustStandSeedPrincipal(ctx).AccountID)
		if e != nil {
			return out, e
		}
		role := "technologist"
		if v.Role == "admin" {
			role = "admin"
		}
		scope := domain.AccessScope{Funds: []string{"operational", "presentation"}}
		org := domain.OrganizationScope{Kind: "organization"}
		if v.NGDUKey != "" {
			n, e := standSeedObjectTx(ctx, tx, op.TargetID, "ngdu", v.NGDUKey)
			if e != nil {
				return out, e
			}
			scope.NGDUs = &[]int64{n.ObjectID}
			org.Kind = "ngdu"
			org.NGDUID = &n.ObjectID
		}
		if v.DepartmentKey != "" {
			d, e := standSeedObjectTx(ctx, tx, op.TargetID, "department", v.DepartmentKey)
			if e != nil {
				return out, e
			}
			scope.Departments = &[]int64{d.ObjectID}
			org.Kind = "department"
			org.DepartmentID = &d.ObjectID
		}
		if e = before.Actor.Require("users.scope.assign", "users.roles.assign"); e != nil {
			return out, e
		}
		var keys []domain.Permission
		rows, e := tx.Query(ctx, `SELECT p.permission_key FROM auth_role_permission p JOIN auth_role r ON r.id=p.role_id WHERE r.builtin_key=$1`, role)
		if e != nil {
			return out, e
		}
		for rows.Next() {
			var k domain.Permission
			if e = rows.Scan(&k); e != nil {
				rows.Close()
				return out, e
			}
			keys = append(keys, k)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return out, e
		}
		if !before.Actor.CanGrant(keys) {
			return out, accessDenied()
		}
		proposed := domain.AuthorizationSnapshot{Active: true, Organization: &org, LegacyScope: scope, Permissions: keys}
		if !before.Actor.CanManageAccount(proposed) {
			return out, accessDenied()
		}
		rawScope, _ := json.Marshal(scope)
		rawOrg, _ := json.Marshal(org)
		hash, e := bcrypt.GenerateFromPassword([]byte(password), 12)
		if e != nil {
			return out, e
		}
		var roleID int64
		if e = tx.QueryRow(ctx, `SELECT id FROM auth_role WHERE builtin_key=$1`, role).Scan(&roleID); e != nil {
			return out, e
		}
		a, e := mutate[domain.Account](ctx, tx, sqlBuilder.Insert("auth_user").Columns("login", "name", "password_hash", "role", "scope", "organization_scope", "active").Values(v.Login, v.Name, string(hash), role, rawScope, rawOrg, true).Suffix("RETURNING "+accountColumns))
		if e != nil {
			return out, e
		}
		if _, e = execute(ctx, tx, sqlBuilder.Insert("auth_user_role").Columns("user_id", "role_id").Values(a.ID, roleID)); e != nil {
			return out, e
		}
		if e = bumpAccessGraph(ctx, tx); e != nil {
			return out, e
		}
		after, e := readAccessGraphUnchecked(ctx, tx, *mustStandSeedPrincipal(ctx).AccountID)
		if e != nil {
			return out, e
		}
		if e = writeAccessEvent(ctx, tx, *mustStandSeedPrincipal(ctx).AccountID, before, after, []int64{a.ID}, domain.AccessChange{}); e != nil {
			return out, e
		}
		r.uaEligibilityHookTx(ctx, tx)
		id = a.ID
		revision = a.Revision
		payload = a
	}
	raw, e := json.Marshal(payload)
	if e != nil {
		return out, e
	}
	hash, e := standSeedHash(payload)
	if e != nil {
		return out, e
	}
	out = domain.StandSeedReceipt{ReceiptID: op.Request.RequestID, Payload: raw, Objects: []domain.StandSeedObject{{Kind: in.Kind, Key: in.Key, ObjectID: id, OriginalSHA256: hash, OriginalRevision: revision}}}
	if e = completeStandSeedOperationTx(ctx, tx, op, out); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func mustStandSeedPrincipal(ctx context.Context) domain.Principal {
	p, _ := domain.CurrentPrincipal(ctx)
	return p
}

// StandSeedAccessEvent выполняет readback штатного access event после unknown
// Apply, только для того же current actor/request. Profile/RBAC writes идут через Access.
func (r *Repository) StandSeedAccessEvent(ctx context.Context, request string) (json.RawMessage, bool, error) {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return nil, false, e
	}
	defer tx.Rollback(ctx)
	if !standSeedUUID(request) {
		return nil, false, standSeedConflict()
	}
	if e = standSeedRequireFullTx(ctx, tx, "users.read"); e != nil {
		return nil, false, e
	}
	var raw []byte
	var count int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM auth_access_event WHERE request_id=$1 AND actor_id=$2`, request, *mustStandSeedPrincipal(ctx).AccountID).Scan(&count); e != nil {
		return nil, false, e
	}
	if count == 0 {
		return nil, false, nil
	}
	if count != 1 {
		return nil, false, standSeedConflict()
	}
	if e = tx.QueryRow(ctx, `SELECT after_state FROM auth_access_event WHERE request_id=$1 AND actor_id=$2`, request, *mustStandSeedPrincipal(ctx).AccountID).Scan(&raw); e != nil {
		return nil, false, e
	}
	return raw, true, tx.Commit(ctx)
}

// CheckStandSeedCurrentAuthority rechecks current epoch/permissions on every
// completed replay as well; a saved success does not resurrect a revoked grant.
func (r *Repository) CheckStandSeedCurrentAuthority(ctx context.Context, permission domain.Permission) error {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, permission); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// StandSeedAccessRoleID accepts only a role claimed by the seed's own receipt.
func (r *Repository) StandSeedAccessRoleID(ctx context.Context, target, key string) (int64, error) {
	v, e := r.StandSeedOwnedObject(ctx, target, "role", key)
	return v.ObjectID, e
}

// StandSeedUATaskReceipt reads only the current authenticated actor's command
// metadata. The caller must still read the task through UATasks.Get before use.
func (r *Repository) StandSeedUATaskReceipt(ctx context.Context, request string) (domain.UATaskReceipt, bool, error) {
	var out domain.UATaskReceipt
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return out, false, e
	}
	defer tx.Rollback(ctx)
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || p.AccountID == nil || p.Mechanism != "session" || !domain.RBACEnforced(ctx) {
		return out, false, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if _, e = currentScopeAuthorization(ctx, tx, domain.UATasksSelf); e != nil {
		return out, false, e
	}
	var at time.Time
	e = tx.QueryRow(ctx, `SELECT request_id::text,task_id,applied_revision,recorded_at,action,changed FROM ua_task_command WHERE actor_id=$1 AND request_id=$2::uuid`, *p.AccountID, request).Scan(&out.RequestID, &out.TaskID, &out.AppliedRevision, &at, &out.Action, &out.Changed)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, false, nil
	}
	if e != nil {
		return out, false, e
	}
	out.RecordedAt = domain.UATimestamp(at)
	return out, true, tx.Commit(ctx)
}

func (r *Repository) StandSeedOwnedObjectByID(ctx context.Context, target, kind string, id int64) (domain.StandSeedObject, error) {
	var v domain.StandSeedObject
	e := r.pool.QueryRow(ctx, `SELECT kind,object_key,object_id,original_sha256,original_revision FROM stand_seed_object WHERE target_id=$1 AND kind=$2 AND object_id=$3`, target, kind, id).Scan(&v.Kind, &v.Key, &v.ObjectID, &v.OriginalSHA256, &v.OriginalRevision)
	if errors.Is(e, pgx.ErrNoRows) {
		e = domain.NewError(domain.Missing, "seed_owned_source_unavailable")
	}
	return v, e
}
