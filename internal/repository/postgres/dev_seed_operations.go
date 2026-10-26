package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/jackc/pgx/v5"
	"slices"
)

func (r *Repository) DevSeedStatus(ctx context.Context, p domain.DevSeedPlan, target string) (domain.DevSeedResult, error) {
	var out domain.DevSeedResult
	var fingerprint, id string
	e := r.pool.QueryRow(ctx, `SELECT fingerprint,target_id::text,state,phase,COALESCE((counts->>'measurements')::bigint,0) FROM dev_seed_manifest WHERE dataset_version=$1`, p.DatasetVersion).Scan(&fingerprint, &id, &out.State, &out.Phase, &out.Measurements)
	if e != nil {
		return out, e
	}
	if fingerprint != p.Fingerprint || id != target {
		return out, fmt.Errorf("dev identity conflict")
	}
	out.NoOp = out.State == "ready"
	out.DatasetID, out.TargetID, out.ScientificStatus = p.DatasetVersion, target, "not_assessed"
	return out, nil
}
func (r *Repository) BeginDevOperation(ctx context.Context, dataset string, op domain.DevSeedOperation) (domain.DevSeedOperation, error) {
	_, e := r.pool.Exec(ctx, `INSERT INTO dev_seed_operation(dataset_version,operation_key,kind,request_id,state)VALUES($1,$2,$3,$4,'pending') ON CONFLICT(dataset_version,operation_key) DO NOTHING`, dataset, op.Key, op.Kind, op.RequestID)
	if e != nil {
		return op, e
	}
	var request, kind string
	e = r.pool.QueryRow(ctx, `SELECT request_id::text,kind,state,COALESCE(preview_id,0),COALESCE(digest,''),receipt FROM dev_seed_operation WHERE dataset_version=$1 AND operation_key=$2`, dataset, op.Key).Scan(&request, &kind, &op.State, &op.PreviewID, &op.Digest, &op.Receipt)
	if e == nil && (request != op.RequestID || kind != op.Kind) {
		e = fmt.Errorf("operation identity conflict")
	}
	return op, e
}
func (r *Repository) SaveDevPreview(ctx context.Context, dataset string, op domain.DevSeedOperation) error {
	tag, e := r.pool.Exec(ctx, `UPDATE dev_seed_operation SET preview_id=$3,digest=$4,updated_at=clock_timestamp() WHERE dataset_version=$1 AND operation_key=$2 AND state='pending' AND preview_id IS NULL`, dataset, op.Key, op.PreviewID, op.Digest)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("preview already bound")
	}
	return nil
}
func (r *Repository) CompleteDevOperation(ctx context.Context, dataset string, op domain.DevSeedOperation, receipt []byte) error {
	if !json.Valid(receipt) {
		return fmt.Errorf("invalid operation receipt")
	}
	tag, e := r.pool.Exec(ctx, `UPDATE dev_seed_operation SET state='completed',receipt=$3,updated_at=clock_timestamp() WHERE dataset_version=$1 AND operation_key=$2 AND request_id=$4 AND state IN ('pending','completed')`, dataset, op.Key, receipt, op.RequestID)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("operation missing")
	}
	return nil
}
func (r *Repository) CompleteDevPhase(ctx context.Context, dataset, phase string, ready bool) error {
	state := "pending"
	if ready {
		if e := r.verifyDevPeople(ctx, dataset); e != nil {
			return e
		}
		var valid bool
		e := r.pool.QueryRow(ctx, `SELECT (SELECT count(*)=10 FROM auth_user) AND (SELECT count(*)=100 FROM well) AND (SELECT count(*)=273 FROM equipment_passport_component) AND (SELECT count(*)=138 FROM work_record) AND (SELECT count(*)=2 FROM telemetry_collection_log WHERE outcome='failed') AND (SELECT count(*)=2 FROM notification_fact) AND NOT EXISTS(SELECT 1 FROM dev_seed_operation WHERE dataset_version=$1 AND state<>'completed') AND (SELECT count(*)=1 FROM auth_user_role ur JOIN auth_role r ON r.id=ur.role_id JOIN auth_user u ON u.id=ur.user_id WHERE r.name='dev.seed.bootstrap.work.v1' AND u.login='demo.admin')`, dataset).Scan(&valid)
		if e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("dev domain postcondition mismatch; seed remains pending")
		}
		state = "ready"
	}
	_, e := r.pool.Exec(ctx, `UPDATE dev_seed_manifest SET phase=$2,state=$3,updated_at=clock_timestamp() WHERE dataset_version=$1`, dataset, phase, state)
	return e
}

// WithDevSeedLock сериализует orchestration; transaction lock scaffold остаётся отдельным.
func (r *Repository) WithDevSeedLock(ctx context.Context, fn func() error) error {
	c, e := r.pool.Acquire(ctx)
	if e != nil {
		return e
	}
	defer c.Release()
	if _, e = c.Exec(ctx, `SELECT pg_advisory_lock(74019400)`); e != nil {
		return e
	}
	defer c.Exec(context.Background(), `SELECT pg_advisory_unlock(74019400)`)
	return fn()
}

// DevWorkReceipt читает штатный receipt до повторного commit, включая истёкший preview.
func (r *Repository) DevWorkReceipt(ctx context.Context, request string) ([]byte, error) {
	var raw []byte
	e := r.pool.QueryRow(ctx, `SELECT payload FROM work_receipt WHERE request_id=$1`, request).Scan(&raw)
	if e == pgx.ErrNoRows {
		return nil, nil
	}
	return raw, e
}
func (r *Repository) DevPassportReceipt(ctx context.Context, request string) ([]byte, error) {
	var raw []byte
	e := r.pool.QueryRow(ctx, `SELECT payload FROM equipment_passport_receipt WHERE request_id=$1`, request).Scan(&raw)
	if e == pgx.ErrNoRows {
		return nil, nil
	}
	return raw, e
}

func (r *Repository) DevEnrollmentReceipt(ctx context.Context, request string) ([]byte, error) {
	var raw []byte
	e := r.pool.QueryRow(ctx, `SELECT payload FROM equipment_passport_enrollment WHERE request_id=$1`, request).Scan(&raw)
	if e == pgx.ErrNoRows {
		return nil, nil
	}
	return raw, e
}
func (r *Repository) DevFailedCollectionReceipt(ctx context.Context, source string) ([]byte, error) {
	var raw []byte
	e := r.pool.QueryRow(ctx, `SELECT jsonb_build_object('id',id,'outcome',outcome,'source_id',source_id) FROM telemetry_collection_log WHERE source_id=$1 AND outcome='failed' ORDER BY id LIMIT 1`, source).Scan(&raw)
	if e == pgx.ErrNoRows {
		return nil, nil
	}
	return raw, e
}

// verifyDevPeople отказывает при pending drift; готовый seed эту проверку не повторяет.
func (r *Repository) verifyDevPeople(ctx context.Context, dataset string) error {
	var raw []byte
	if e := r.pool.QueryRow(ctx, `SELECT options FROM dev_seed_manifest WHERE dataset_version=$1`, dataset).Scan(&raw); e != nil {
		return e
	}
	var p domain.DevSeedPlan
	if e := json.Unmarshal(raw, &p); e != nil {
		return e
	}
	accounts, e := r.Accounts(ctx)
	if e != nil {
		return e
	}
	byLogin := map[string]domain.Account{}
	for _, a := range accounts {
		byLogin[a.Login] = a
	}
	admin := byLogin["demo.admin"].ID
	for _, persona := range p.Personas {
		a, ok := byLogin[persona.Login]
		if !ok || a.Name != persona.Name || !a.Active {
			return fmt.Errorf("pending account drift for %s", persona.Login)
		}
		authority, e := r.Authorization(ctx, a.ID)
		if e != nil {
			return e
		}
		actual := append([]domain.Permission{}, authority.Permissions...)
		slices.Sort(actual)
		if !slices.Equal(actual, persona.Permissions) {
			return fmt.Errorf("pending permission drift for %s", persona.Login)
		}
		if persona.NGDU == 0 {
			continue
		}
		org := authority.Organization
		if org == nil || org.NGDUID == nil || *org.NGDUID != persona.NGDU || persona.Department != 0 && (org.DepartmentID == nil || *org.DepartmentID != persona.Department) || persona.Department == 0 && org.DepartmentID != nil {
			return fmt.Errorf("pending scope drift for %s", persona.Login)
		}
		view, e := r.AccountAccessView(ctx, admin, a.ID)
		if e != nil {
			return e
		}
		profile := view.Profile
		if profile == nil || profile.JobTitle == nil || *profile.JobTitle != "Синтетический сотрудник" || profile.Workplace.Reference == nil || profile.Workplace.Reference.NGDUID != persona.NGDU {
			return fmt.Errorf("pending workplace drift for %s", persona.Login)
		}
		d := profile.Workplace.Reference.DepartmentID
		if persona.Department == 0 && d != nil || persona.Department != 0 && (d == nil || *d != persona.Department) {
			return fmt.Errorf("pending workplace department drift")
		}
		if persona.Manager != "" && (profile.ManagerID == nil || *profile.ManagerID != byLogin[persona.Manager].ID) {
			return fmt.Errorf("pending manager drift")
		}
	}
	return nil
}
