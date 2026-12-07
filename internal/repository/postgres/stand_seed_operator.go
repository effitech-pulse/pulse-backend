package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	sq "github.com/Masterminds/squirrel"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/jackc/pgx/v5"
)

// StandSeedDBObservation contains only current nonsecret database identities.
type StandSeedDBObservation struct {
	DatabaseIdentity     string
	Schema               string
	SchemaVersion        int
	CohortSHA256         string
	SourceProfilesSHA256 string
}

// ObserveStandSeedDatabase reads identity/cohort/source configuration in one RO snapshot.
func (r *Repository) ObserveStandSeedDatabase(ctx context.Context, cohort string) (StandSeedDBObservation, error) {
	var out StandSeedDBObservation
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = tx.QueryRow(ctx, `SELECT current_database()||'/'||(SELECT oid::text FROM pg_database WHERE datname=current_database())||'@'||COALESCE(inet_server_addr()::text,'local')||':'||COALESCE(inet_server_port()::text,'local'),current_schema(),(SELECT max(version) FROM backend_schema_migration)`).Scan(&out.DatabaseIdentity, &out.Schema, &out.SchemaVersion); e != nil {
		return out, e
	}
	if e = tx.QueryRow(ctx, `SELECT manifest_sha256 FROM app_cohort WHERE version=$1`, cohort).Scan(&out.CohortSHA256); e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, `SELECT id,config FROM telemetry_source WHERE archived_at IS NULL ORDER BY id`)
	if e != nil {
		return out, e
	}
	type pin struct {
		ID     string `json:"id"`
		SHA256 string `json:"sha256"`
	}
	pins := []pin{}
	for rows.Next() {
		var id string
		var raw []byte
		var source domain.TelemetrySource
		if e = rows.Scan(&id, &raw); e != nil {
			rows.Close()
			return out, e
		}
		if e = json.Unmarshal(raw, &source); e != nil {
			rows.Close()
			return out, e
		}
		hash, e := domain.StandSeedSourceConfigSHA256(source)
		if e != nil {
			rows.Close()
			return out, e
		}
		pins = append(pins, pin{id, hash})
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	raw, e := json.Marshal(pins)
	if e != nil {
		return out, e
	}
	sum := sha256.Sum256(raw)
	out.SourceProfilesSHA256 = hex.EncodeToString(sum[:])
	return out, tx.Commit(ctx)
}

// CaptureStandSeedFunds preserves exactly the captured old100 and publishes owned/aggregate sets.
// Existing immutable captures are read back; they are never rewritten on resume.
func (r *Repository) CaptureStandSeedFunds(ctx context.Context, target string, p domain.StandSeedPlan, oldActors []int64) error {
	if e := r.StandSeedFreshOperatorContext(ctx); e != nil {
		return e
	}
	old, oldWells, e := r.CohortMembers(ctx, "dev100-v1")
	if e != nil || old.ExpectedCount != 100 || len(oldWells) != 100 {
		return fmt.Errorf("exact retained100 capture required")
	}
	owned := make([]domain.Well, 0, 1000)
	for _, m := range p.Members {
		object, e := r.StandSeedOwnedObject(ctx, target, "well", m.Number)
		if e != nil {
			return e
		}
		well, e := r.Well(ctx, object.ObjectID)
		if e != nil {
			return e
		}
		if well.UnitekID == nil || well.ArmitsID == nil || *well.UnitekID != m.UnitekID || *well.ArmitsID != m.ArmitsID {
			return standSeedConflict()
		}
		owned = append(owned, well)
	}
	slices.SortFunc(owned, func(a, b domain.Well) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	capture := func(version string, wells []domain.Well) (domain.Cohort, error) {
		var exists bool
		if e := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_cohort WHERE version=$1)`, version).Scan(&exists); e != nil {
			return domain.Cohort{}, e
		}
		if exists {
			existing, prior, e := r.CohortMembers(ctx, version)
			if e != nil {
				return existing, e
			}
			if len(prior) != len(wells) {
				return existing, standSeedConflict()
			}
			for i, w := range wells {
				if prior[i].ID != w.ID || !sameFundID(prior[i].UnitekID, w.UnitekID) || !sameFundID(prior[i].ArmitsID, w.ArmitsID) {
					return existing, standSeedConflict()
				}
			}
			return existing, nil
		}
		var existing domain.Cohort
		ids := []int64{}
		bindings := []fundBinding{}
		for _, w := range wells {
			ids = append(ids, w.ID)
			bindings = append(bindings, fundBinding{w.ID, w.UnitekID, w.ArmitsID, w.Revision})
		}
		hash, e := fundBindingSHA(bindings)
		if e != nil {
			return existing, e
		}
		return r.CaptureFund(ctx, domain.FundCapture{Version: version, ExpectedCount: len(ids), WellIDs: ids, ExpectedBindingSHA256: hash})
	}
	if _, e = capture("stand-seed-v1", owned); e != nil {
		return e
	}
	all := append(append([]domain.Well{}, oldWells...), owned...)
	slices.SortFunc(all, func(a, b domain.Well) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	active, e := capture("stand-fleet-v1", all)
	if e != nil {
		return e
	}
	oldActors = slices.Clone(oldActors)
	slices.Sort(oldActors)
	if len(oldActors) == 0 || len(slices.Compact(slices.Clone(oldActors))) != len(oldActors) {
		return fmt.Errorf("explicit distinct retained actor allowlist required")
	}
	in := domain.StandSeedContextCapture{ActiveVersion: active.Version, SourceVersion: old.Version, ActiveSHA256: active.ManifestSHA256, SourceSHA256: old.ManifestSHA256, ActorIDs: oldActors}
	body, _ := json.Marshal(in)
	key := "ua-context:dev100-v1:stand-fleet-v1"
	request := domain.StandSeedRequest{RequestID: service.DevOperationID(domain.DevSeedPlan{Fingerprint: p.Fingerprint}, key), Body: body}
	hash, e := domain.StandSeedRequestCommitment(request)
	if e != nil {
		return e
	}
	op, e := r.BeginStandSeedOperation(ctx, target, key, request, hash)
	if e != nil {
		return e
	}
	return r.PublishStandSeedUAContext(ctx, op, in)
}

// VerifyStandSeedPhase reads current domain state in addition to immutable receipts.
// This is a scoped domain gate; it does not claim model/storage/full-stand acceptance.
func (r *Repository) VerifyStandSeedPhase(ctx context.Context, target string, p domain.StandSeedPlan, phase string) error {
	if e := r.StandSeedFreshOperatorContext(ctx); e != nil {
		return e
	}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	ops, e := service.StandSeedDomainOperations(p)
	if e != nil {
		return e
	}
	receipts, e := list[struct {
		Key        string `json:"key"`
		Commitment string `json:"commitment"`
		State      string `json:"state"`
	}](ctx, tx, sqlBuilder.Select("operation_key AS key,commitment,state").From("stand_seed_operation").Where(sq.Eq{"target_id": target}))
	if e != nil {
		return e
	}
	completed := map[string]string{}
	for _, v := range receipts {
		if v.State == "completed" {
			completed[v.Key] = v.Commitment
		}
	}
	for _, op := range ops {
		var intent service.StandSeedDomainIntent
		if e = json.Unmarshal(op.Request.Body, &intent); e != nil {
			return e
		}
		kind := intent.Kind
		needed := kind == "ngdu" || kind == "department" || kind == "well"
		if phase == "people" || phase == "domain" || phase == "tasks" {
			needed = needed || kind == "account" || kind == "role" || kind == "authority" || kind == "profile" || kind == "manager" || kind == "employee-grant"
		}
		if phase == "domain" || phase == "tasks" {
			needed = needed || kind == "passports" || kind == "replacement" || kind == "work" || kind == "operating" || kind == "daily"
		}
		if phase == "tasks" {
			needed = needed || kind == "task"
		}
		if needed && completed[op.Key] != op.Commitment {
			return fmt.Errorf("current phase receipt incomplete: %s", op.Key)
		}
	}
	count := func(query string, want int, args ...any) error {
		var n int
		if e := tx.QueryRow(ctx, query, args...).Scan(&n); e != nil {
			return e
		}
		if n != want {
			return fmt.Errorf("current stand domain count mismatch: got%d want%d", n, want)
		}
		return nil
	}
	if phase != "catalog" && phase != "people" && phase != "domain" && phase != "tasks" {
		return fmt.Errorf("explicit domain verification phase required")
	}
	if e = count(`SELECT count(*) FROM stand_seed_object o JOIN well w ON w.id=o.object_id WHERE o.target_id=$1 AND o.kind='well' AND w.unitek_id BETWEEN -920999 AND -920000 AND w.armits_id=w.unitek_id AND w.active`, 1000, target); e != nil {
		return e
	}
	ownFund, ownWells, e := readFundTx(ctx, tx, "stand-seed-v1", false)
	if e != nil || ownFund.ExpectedCount != 1000 {
		return fmt.Errorf("current owned1000 capture unavailable")
	}
	active, activeWells, e := readFundTx(ctx, tx, "stand-fleet-v1", false)
	if e != nil || active.ExpectedCount != 1100 {
		return fmt.Errorf("current aggregate1100 capture unavailable")
	}
	old, oldWells, e := readFundTx(ctx, tx, "dev100-v1", false)
	if e != nil || old.ExpectedCount != 100 || !standSeedSubset(oldWells, activeWells) || !standSeedSubset(ownWells, activeWells) {
		return fmt.Errorf("current retained/owned source binding mismatch")
	}
	var bound bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stand_seed_source_binding b JOIN stand_seed_operation o ON o.target_id=b.target_id AND o.operation_key=b.operation_key WHERE b.target_id=$1 AND b.active_version='stand-fleet-v1' AND b.source_version='dev100-v1' AND b.active_sha256=$2 AND b.source_sha256=$3 AND o.state='completed')`, target, active.ManifestSHA256, old.ManifestSHA256).Scan(&bound); e != nil || !bound {
		return fmt.Errorf("completed current UA source binding unavailable")
	}
	if phase == "catalog" {
		return tx.Commit(ctx)
	}
	if e = count(`SELECT count(*) FROM stand_seed_object o JOIN auth_user u ON u.id=o.object_id WHERE o.target_id=$1 AND o.kind='account' AND u.active`, 81, target); e != nil {
		return e
	}
	if phase == "people" {
		return tx.Commit(ctx)
	}
	if e = count(`SELECT count(*) FROM stand_seed_object o JOIN equipment_passport p ON p.well_id=o.object_id JOIN equipment_passport_installation i ON i.passport_id=p.id AND i.status='current' WHERE o.target_id=$1 AND o.kind='well'`, 3000, target); e != nil {
		return e
	}
	if e = count(`SELECT count(*) FROM stand_seed_object o JOIN work_record w ON w.id=o.object_id WHERE o.target_id=$1 AND o.kind='work' AND w.state='recorded' AND w.source_namespace='stand_seed_v1'`, 260, target); e != nil {
		return e
	}
	if e = count(`SELECT count(*) FROM (SELECT o.object_id FROM stand_seed_object o JOIN operating_interval i ON i.well_id=o.object_id AND i.validity='recorded' WHERE o.target_id=$1 AND o.kind='well' GROUP BY o.object_id HAVING min(i.effective_from)=$2 AND max(COALESCE(i.effective_to,$3))=$3 AND sum(extract(epoch FROM COALESCE(i.effective_to,$3)-i.effective_from))=extract(epoch FROM $3::timestamptz-$2::timestamptz)) q`, 1000, target, p.Epoch, p.Config.T0); e != nil {
		return e
	}
	if e = count(`SELECT count(*) FROM stand_seed_object o JOIN stand_seed_operation op ON op.target_id=o.target_id AND op.operation_key=o.operation_key WHERE o.target_id=$1 AND o.kind='daily_flow' AND op.state='completed'`, 1000, target); e != nil {
		return e
	}
	if phase == "tasks" {
		for state, want := range map[string]int{"assigned": 32, "in_progress": 64, "completed": 64} {
			if e = count(`SELECT count(*) FROM stand_seed_object o JOIN ua_task t ON t.task_id=o.object_id WHERE o.target_id=$1 AND o.kind='task' AND t.status=$2`, want, target, state); e != nil {
				return e
			}
		}
		if e = count(`SELECT count(*) FROM stand_seed_object o JOIN ua_task t ON t.task_id=o.object_id WHERE o.target_id=$1 AND o.kind='task' AND t.status='completed' AND t.completion_kind='result'`, 16, target); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}

// StandSeedFreshOperatorContext verifies the actual session and all canonical
// permission keys without adding any missing assignment.
func (r *Repository) StandSeedFreshOperatorContext(ctx context.Context) error {
	if e := r.CheckStandSeedCurrentAuthority(ctx, "users.read"); e != nil {
		return e
	}
	principal, ok := domain.CurrentPrincipal(ctx)
	if !ok || principal.AccountID == nil {
		return domain.NewError(domain.Forbidden, "personal_seed_operator_required")
	}
	current, e := r.Authorization(ctx, *principal.AccountID)
	if e != nil {
		return e
	}
	for _, permission := range domain.PermissionCatalog() {
		if e = current.Require(permission.Key); e != nil {
			return fmt.Errorf("seed operator missing permission %s", permission.Key)
		}
	}
	return nil
}

// ValidateStandRetainedActors rejects missing/new-owned IDs before first catalog
// mutations; the operator supplies an explicit allowlist, never a wildcard.
func (r *Repository) ValidateStandRetainedActors(ctx context.Context, ids []int64) error {
	if e := r.CheckStandSeedCurrentAuthority(ctx, "users.read"); e != nil {
		return e
	}
	if len(ids) == 0 || len(ids) > 100 {
		return fmt.Errorf("bounded retained actors required")
	}
	var count int
	if e := r.pool.QueryRow(ctx, `SELECT count(*) FROM auth_user u WHERE u.id=ANY($1) AND NOT EXISTS(SELECT 1 FROM stand_seed_object o WHERE o.kind='account' AND o.object_id=u.id)`, ids).Scan(&count); e != nil {
		return e
	}
	if count != len(ids) {
		return fmt.Errorf("retained actors must be existing non-owned accounts")
	}
	return nil
}
