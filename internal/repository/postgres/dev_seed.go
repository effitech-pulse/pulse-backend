package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
)

// ApplyDevScaffold фиксирует scaffold и поток COPY одной транзакцией в отдельной схеме.
func (r *Repository) ApplyDevScaffold(ctx context.Context, p domain.DevSeedPlan, credentials []domain.DevCredential, targetID string) (out domain.DevSeedResult, err error) {
	if err = domain.ValidateDevSeedPlan(p); err != nil {
		return out, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(74019399)"); err != nil {
		return out, err
	}
	var schema string
	var version int
	if err = tx.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil || schema != "dev_stand" {
		return out, fmt.Errorf("dev seed requires exact dedicated schema dev_stand")
	}
	if err = tx.QueryRow(ctx, "SELECT max(version) FROM backend_schema_migration").Scan(&version); err != nil || version < 22 || version > migrations.CurrentVersion {
		return out, fmt.Errorf("explicit compatible dev schema migration required")
	}
	var fingerprint, target, state, phase, credentialHash string
	var counts []byte
	credentialRaw, _ := json.Marshal(credentials)
	credentialSum := sha256.Sum256(credentialRaw)
	credentialFingerprint := hex.EncodeToString(credentialSum[:])
	err = tx.QueryRow(ctx, `SELECT fingerprint,target_id::text,state,phase,counts,COALESCE(counts->>'credential_sha256','') FROM dev_seed_manifest WHERE dataset_version=$1`, p.DatasetVersion).Scan(&fingerprint, &target, &state, &phase, &counts, &credentialHash)
	if err == nil {
		if fingerprint != p.Fingerprint || target != targetID || credentialHash != credentialFingerprint {
			return out, fmt.Errorf("dev dataset identity conflict")
		}
		if state != "ready" {
			for _, c := range credentials {
				var hash string
				e := tx.QueryRow(ctx, "SELECT password_hash FROM auth_user WHERE login=$1", c.Login).Scan(&hash)
				if e == nil && bcrypt.CompareHashAndPassword([]byte(hash), []byte(c.Password)) != nil {
					return out, fmt.Errorf("pending credential conflict")
				}
				if e != nil && !errors.Is(e, pgx.ErrNoRows) {
					return out, e
				}
			}
		}
		var saved struct {
			Measurements int64 `json:"measurements"`
		}
		if err = json.Unmarshal(counts, &saved); err != nil {
			return out, err
		}
		return domain.DevSeedResult{NoOp: true, State: state, Phase: phase, Measurements: saved.Measurements, DatasetID: p.DatasetVersion, TargetID: targetID, ScientificStatus: "not_assessed"}, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	if err = devPristine(ctx, tx); err != nil {
		return out, err
	}
	if len(credentials) != 10 {
		return out, fmt.Errorf("exact10 credentials required")
	}
	for i, c := range credentials {
		if c.Login != p.Personas[i].Login || len(c.Password) < 15 || len(c.Password) > 72 {
			return out, fmt.Errorf("invalid credential binding")
		}
	}
	options, _ := json.Marshal(p)
	if _, err = tx.Exec(ctx, `INSERT INTO dev_seed_manifest(dataset_version,target_id,recipe_version,fingerprint,options,state) VALUES($1,$2,$3,$4,$5,'pending')`, p.DatasetVersion, targetID, p.RecipeVersion, p.Fingerprint, options); err != nil {
		return out, err
	}
	for _, n := range []int{9101, 9102} {
		if _, err = execute(ctx, tx, sqlBuilder.Insert("ngdu").Columns("id", "name").Values(n, fmt.Sprintf("ДЕМО НГДУ %d", n))); err != nil {
			return out, err
		}
	}
	for _, n := range []int{9111, 9112, 9113, 9121, 9122, 9123} {
		if _, err = execute(ctx, tx, sqlBuilder.Insert("department").Columns("id", "name").Values(n, fmt.Sprintf("ДЕМО ЦДНГ %d", n))); err != nil {
			return out, err
		}
	}
	r.uaEligibilityHookTx(ctx, tx)
	if _, err = tx.Exec(ctx, `INSERT INTO app_cohort(version,manifest_sha256)VALUES($1,$2)`, p.DatasetVersion, p.CohortHash); err != nil {
		return out, err
	}
	for _, m := range p.Members {
		if _, err = tx.Exec(ctx, `INSERT INTO well(id,unitek_id,armits_id,well_number,ngdu,department,fund_type) OVERRIDING SYSTEM VALUE VALUES($1,$2,$3,$4,$5,$6,'presentation')`, m.WellID, m.UnitekID, m.ArmitsID, m.Number, m.NGDU, m.Department); err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app_cohort_member(version,well_id,unitek_id,armits_id,revision)VALUES($1,$2,$3,$4,1)`, p.DatasetVersion, m.WellID, m.UnitekID, m.ArmitsID); err != nil {
			return out, err
		}
		seq := func(yield func([]any, error) bool) {
			e := domain.StreamDevTelemetry(ctx, p, m.Ordinal, func(row domain.DevMeasurement) error {
				raw, e := json.Marshal(row.Values)
				if e != nil {
					return e
				}
				if !yield([]any{"pulse:" + strconv.FormatInt(m.WellID, 10), row.At, raw, "synthetic", "dev_seed_v2"}, nil) {
					return context.Canceled
				}
				return nil
			})
			if e != nil {
				yield(nil, e)
			}
		}
		next, stop := iter.Pull2(seq)
		source := &devCopySource{next: next}
		n, e := tx.CopyFrom(ctx, pgx.Identifier{"telemetry_measurement"}, []string{"well_id", "measured_at", "values", "quality", "source_id"}, source)
		stop()
		if e != nil {
			return out, e
		}
		out.Measurements += n
	}
	hash, e := bcrypt.GenerateFromPassword([]byte(credentials[0].Password), 12)
	if e != nil {
		return out, e
	}
	if _, err = tx.Exec(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope,organization_scope) VALUES($1,$2,$3,'admin','{"funds":["operational","presentation"]}','{"kind":"organization","ngdu_id":null,"department_id":null}')`, credentials[0].Login, p.Personas[0].Name, string(hash)); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO auth_user_role SELECT u.id,r.id FROM auth_user u CROSS JOIN auth_role r WHERE r.builtin_key='admin'`); err != nil {
		return out, err
	}

	// Accepted pristine bootstrap authority: only sole admin before any session.
	var adminID, roleID int64
	if err = tx.QueryRow(ctx, "SELECT id FROM auth_user WHERE login='demo.admin'").Scan(&adminID); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, `INSERT INTO auth_role(name,description)VALUES('dev.seed.bootstrap.work.v1','Explicit pristine dev bootstrap work authority') RETURNING id`).Scan(&roleID); err != nil {
		return out, err
	}
	keys := []domain.Permission{"wells.read", "work_records.read", "work_records.update", "work_records.history.read", "work_records.import", "work_records.export"}
	slices.Sort(keys)
	for _, key := range keys {
		if _, err = tx.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)VALUES($1,$2)`, roleID, key); err != nil {
			return out, err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO auth_user_role(user_id,role_id)VALUES($1,$2)`, adminID, roleID); err != nil {
		return out, err
	}
	binding := struct {
		AdminID     int64               `json:"admin_id"`
		RoleID      int64               `json:"role_id"`
		Permissions []domain.Permission `json:"permissions"`
		Fingerprint string              `json:"fingerprint"`
	}{AdminID: adminID, RoleID: roleID, Permissions: keys}
	raw, _ := json.Marshal(binding)
	sum := sha256.Sum256(raw)
	binding.Fingerprint = hex.EncodeToString(sum[:])
	raw, _ = json.Marshal(binding)
	keySum := sha256.Sum256([]byte(p.Fingerprint + "|bootstrap-work"))
	keySum[6] = (keySum[6] & 15) | 0x50
	keySum[8] = (keySum[8] & 63) | 0x80
	requestID := fmt.Sprintf("%x-%x-%x-%x-%x", keySum[:4], keySum[4:6], keySum[6:8], keySum[8:10], keySum[10:16])
	if _, err = tx.Exec(ctx, `INSERT INTO dev_seed_operation(dataset_version,operation_key,kind,request_id,state,receipt)VALUES($1,'bootstrap-work','bootstrap-authority',$2,'completed',$3)`, p.DatasetVersion, requestID, raw); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `UPDATE dev_seed_manifest SET counts=jsonb_build_object('bootstrap_authority',$1::jsonb) WHERE dataset_version=$2`, raw, p.DatasetVersion); err != nil {
		return out, err
	}
	if _, err = tx.Exec(ctx, `UPDATE dev_seed_manifest SET phase='domain',counts=counts||jsonb_build_object('measurements',$1::bigint,'credential_sha256',$3::text),updated_at=clock_timestamp() WHERE dataset_version=$2`, out.Measurements, p.DatasetVersion, credentialFingerprint); err != nil {
		return out, err
	}
	out.State, out.Phase = "pending", "domain"
	out.DatasetID, out.TargetID, out.ScientificStatus = p.DatasetVersion, targetID, "not_assessed"
	r.uaEligibilityHookTx(ctx, tx)
	return out, tx.Commit(ctx)
}

type devCopySource struct {
	next func() ([]any, error, bool)
	row  []any
	err  error
}

func (s *devCopySource) Next() bool {
	var ok bool
	s.row, s.err, ok = s.next()
	return ok && s.err == nil
}
func (s *devCopySource) Values() ([]any, error) { return s.row, s.err }
func (s *devCopySource) Err() error             { return s.err }

func devPristine(ctx context.Context, tx pgx.Tx) error {
	rows, e := tx.Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname=current_schema() ORDER BY tablename`)
	if e != nil {
		return e
	}
	var tables []string
	for rows.Next() {
		var s string
		if e = rows.Scan(&s); e != nil {
			rows.Close()
			return e
		}
		tables = append(tables, s)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	allowed := map[string]bool{"alembic_version": true, "backend_schema_migration": true, "auth_role": true, "auth_role_permission": true, "auth_rbac_state": true, "file_input_budget": true, "file_job_runtime": true, "notification_activation": true, "work_record_activation": true, "ua_activation": true, "ua_task_review_tracking": true}
	for _, s := range tables {
		if _, e = tx.Exec(ctx, "LOCK TABLE "+pgx.Identifier{s}.Sanitize()+" IN ACCESS EXCLUSIVE MODE"); e != nil {
			return e
		}
		if allowed[s] {
			continue
		}
		var n int64
		if e = tx.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{s}.Sanitize()).Scan(&n); e != nil {
			return e
		}
		if n != 0 {
			return fmt.Errorf("foreign rows in %s", s)
		}
	}
	var pristine bool
	if e = tx.QueryRow(ctx, `SELECT (SELECT count(*)=1 AND bool_and(budget_key='global' AND retained_bytes=0 AND retained_count=0) FROM file_input_budget) AND (SELECT count(*)=1 AND bool_and(key='execution' AND job_id IS NULL AND fence IS NULL AND lease_until IS NULL) FROM file_job_runtime) AND (SELECT count(*)=1 AND bool_and(revision=1 AND activated_at IS NULL) FROM auth_rbac_state) AND (SELECT count(*)=1 AND bool_and(activated_at IS NULL) FROM notification_activation) AND (SELECT count(*)=1 AND bool_and(mode='off' AND generation=0 AND activation_id IS NULL) FROM work_record_activation) AND (SELECT count(*)=1 AND bool_and(id AND generation=1 AND NOT(tasks OR self_history OR collection OR manager_usage OR product OR feedback OR policy_approved OR restore_ready) AND policy_version='' AND catalog_version='ua-catalog-v1' AND org_timezone='Europe/Moscow' AND cutoff_at IS NULL AND ledger_watermark=0 AND ledger_digest='') FROM ua_activation) AND (SELECT count(*)=1 AND bool_and(t.id AND t.started_at=m.applied_at) FROM ua_task_review_tracking t CROSS JOIN backend_schema_migration m WHERE m.version=37) AND (SELECT count(*)=3 AND bool_and(revision=1 AND description='' AND name=CASE builtin_key WHEN 'admin' THEN 'Администратор' WHEN 'technologist' THEN 'Технолог' WHEN 'viewer' THEN 'Наблюдатель' ELSE '' END) FROM auth_role) AND (SELECT array_agg(version ORDER BY version)=$1::integer[] FROM backend_schema_migration) AND (SELECT count(*)=1 AND bool_and(version_num='0012_ml_run_drift') FROM alembic_version)`, migrations.RegisteredVersions()).Scan(&pristine); e != nil || !pristine {
		return fmt.Errorf("changed migration singleton baseline: %w", e)
	}
	for _, key := range []string{"admin", "technologist", "viewer"} {
		rows, e := tx.Query(ctx, `SELECT permission_key FROM auth_role_permission p JOIN auth_role r ON r.id=p.role_id WHERE r.builtin_key=$1 ORDER BY permission_key`, key)
		if e != nil {
			return e
		}
		var actual []domain.Permission
		for rows.Next() {
			var k domain.Permission
			if e = rows.Scan(&k); e != nil {
				rows.Close()
				return e
			}
			actual = append(actual, k)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		want := domain.BuiltinAccessPermissions(key)
		slices.Sort(actual)
		slices.Sort(want)
		if !slices.Equal(actual, want) {
			return fmt.Errorf("builtin permission drift")
		}
	}
	return nil
}
