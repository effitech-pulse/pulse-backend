package postgres

import (
	"context"
	"encoding/json"
	"slices"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// PublishStandSeedUAContext публикует только committed exact old100→fleet1100/account allowlist.
// Binding и completed receipt фиксируются атомарно, без UPDATE старых UA rows.
func (r *Repository) PublishStandSeedUAContext(ctx context.Context, op domain.StandSeedOperation, in domain.StandSeedContextCapture) error {
	if in.ActiveVersion != "stand-fleet-v1" || in.SourceVersion != "dev100-v1" || len(in.ActorIDs) == 0 || len(in.ActorIDs) > 100 || op.Key != "ua-context:dev100-v1:stand-fleet-v1" {
		return standSeedConflict()
	}
	for i, id := range in.ActorIDs {
		if id <= 0 || i > 0 && id <= in.ActorIDs[i-1] {
			return standSeedConflict()
		}
	}
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	saved, e := loadStandSeedOperationTx(ctx, tx, op.TargetID, op.Key)
	if e != nil {
		return e
	}
	if e = checkStandSeedOperation(saved, op); e != nil {
		return e
	}
	raw, e := json.Marshal(in)
	if e != nil {
		return e
	}
	var same bool
	if e = tx.QueryRow(ctx, `SELECT request->'body'=$3::jsonb FROM stand_seed_operation WHERE target_id=$1 AND operation_key=$2`, op.TargetID, op.Key, raw).Scan(&same); e != nil {
		return e
	}
	if !same {
		return standSeedConflict()
	}
	source, sourceWells, e := readFundTx(ctx, tx, in.SourceVersion, true)
	if e != nil {
		return e
	}
	active, activeWells, e := readFundTx(ctx, tx, in.ActiveVersion, true)
	if e != nil {
		return e
	}
	if source.ExpectedCount != 100 || active.ExpectedCount != 1100 || source.ManifestSHA256 != in.SourceSHA256 || active.ManifestSHA256 != in.ActiveSHA256 || !standSeedSubset(sourceWells, activeWells) {
		return standSeedConflict()
	}
	receipt := domain.StandSeedReceipt{ReceiptID: op.Request.RequestID, Payload: raw, Objects: []domain.StandSeedObject{}}
	if saved.State == "completed" {
		if e = completeStandSeedOperationTx(ctx, tx, op, receipt); e != nil {
			return e
		}
		return tx.Commit(ctx)
	}
	if _, e = execute(ctx, tx, sqlBuilder.Insert("stand_seed_source_binding").Columns("target_id", "active_version", "source_version", "source_sha256", "active_sha256", "operation_key").Values(op.TargetID, in.ActiveVersion, in.SourceVersion, in.SourceSHA256, in.ActiveSHA256, op.Key)); e != nil {
		return translate(e)
	}
	for _, id := range in.ActorIDs {
		// Explicit actor list is committed by operator, not inferred from the new cohort.
		if _, e = execute(ctx, tx, sqlBuilder.Insert("stand_seed_context_binding").Columns("target_id", "active_version", "source_version", "actor_id").Values(op.TargetID, in.ActiveVersion, in.SourceVersion, id)); e != nil {
			return translate(e)
		}
	}
	if e = completeStandSeedOperationTx(ctx, tx, op, receipt); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func standSeedSubset(source, active []domain.Well) bool {
	byID := make(map[int64]domain.Well, len(active))
	for _, w := range active {
		byID[w.ID] = w
	}
	for _, s := range source {
		a, ok := byID[s.ID]
		if !ok || !sameFundID(s.UnitekID, a.UnitekID) || !sameFundID(s.ArmitsID, a.ArmitsID) {
			return false
		}
	}
	return true
}
func resolveStandSeedUAContextTx(ctx context.Context, tx pgx.Tx, activeVersion string, actor int64, a domain.AuthorizationSnapshot) (domain.UAScope, error) {
	out := domain.UAScope{AppScope: "cohort", ActiveCohortVersion: activeVersion, CohortVersion: activeVersion}
	active, wells, e := readFundTx(ctx, tx, activeVersion, false)
	if e != nil {
		return out, e
	}
	rows, e := list[struct {
		Source    string `json:"source_version"`
		SourceSHA string `json:"source_sha256"`
		ActiveSHA string `json:"active_sha256"`
		State     string `json:"state"`
	}](ctx, tx, sqlBuilder.Select("s.source_version,s.source_sha256,s.active_sha256,o.state").From("stand_seed_context_binding b").Join("stand_seed_source_binding s ON s.target_id=b.target_id AND s.active_version=b.active_version AND s.source_version=b.source_version").Join("stand_seed_operation o ON o.target_id=s.target_id AND o.operation_key=s.operation_key").Where(sq.Eq{"b.active_version": activeVersion, "b.actor_id": actor}))
	if e != nil {
		return out, e
	}
	if len(rows) > 0 {
		b := rows[0]
		source, old, e := readFundTx(ctx, tx, b.Source, false)
		if e != nil {
			return out, e
		}
		if len(rows) != 1 || activeVersion != "stand-fleet-v1" || b.Source != "dev100-v1" || active.ExpectedCount != 1100 || source.ExpectedCount != 100 || b.State != "completed" || active.ManifestSHA256 != b.ActiveSHA || source.ManifestSHA256 != b.SourceSHA || !standSeedSubset(old, wells) {
			return out, standSeedConflict()
		}
		out.CohortVersion = b.Source
		wells = old
	}
	intersection := false
	for _, w := range wells {
		out.WellIDs = append(out.WellIDs, w.ID)
		if a.AllowsWell(w) {
			intersection = true
		}
	}
	if !intersection {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	return out, nil
}

// ResolveStandSeedUAContext не принимает source version или account authority из wire.
func (r *Repository) ResolveStandSeedUAContext(ctx context.Context, activeVersion string, actor int64) (domain.UAScope, error) {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || p.AccountID == nil || *p.AccountID != actor || p.Authorization == nil || !domain.RBACEnforced(ctx) || p.CompatibilityAuthority() {
		return domain.UAScope{}, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return domain.UAScope{}, e
	}
	defer tx.Rollback(ctx)
	a, e := authorization(ctx, tx, actor)
	if e != nil {
		return domain.UAScope{}, e
	}
	if !a.Active || a.Epoch != p.Authorization.Epoch {
		return domain.UAScope{}, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	out, e := resolveStandSeedUAContextTx(ctx, tx, activeVersion, actor, a)
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// validateStandSeedUAContextTx повторяет source/current binding проверку в самой UA операции.
func (r *Repository) validateStandSeedUAContextTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot) error {
	active := s.ActiveCohortVersion
	if r.uaCapture.appScope == "cohort" && r.uaCapture.cohortVersion != "" {
		if s.AppScope != "cohort" || active != r.uaCapture.cohortVersion {
			return domain.UAErrorf(domain.Forbidden, "permission_required")
		}
	}
	if active == "" {
		return nil
	}
	expected, e := resolveStandSeedUAContextTx(ctx, tx, active, *s.Principal.AccountID, a)
	if e != nil {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	ids := slices.Clone(s.WellIDs)
	slices.Sort(ids)
	if s.AppScope != "cohort" || s.CohortVersion != expected.CohortVersion || !slices.Equal(ids, expected.WellIDs) {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	return nil
}

// standSeedProducerVersionsTx допускает только опубликованный exact source, не wildcard истории.
func (r *Repository) standSeedProducerVersionsTx(ctx context.Context, tx pgx.Tx) ([]string, error) {
	versions := []string{r.uaCapture.cohortVersion}
	if r.uaCapture.appScope != "cohort" {
		return versions, nil
	}
	bindings, e := list[struct {
		Source    string `json:"source_version"`
		SourceSHA string `json:"source_sha256"`
		ActiveSHA string `json:"active_sha256"`
		State     string `json:"state"`
	}](ctx, tx, sqlBuilder.Select("b.source_version,b.source_sha256,b.active_sha256,o.state").From("stand_seed_source_binding b").Join("stand_seed_operation o ON o.target_id=b.target_id AND o.operation_key=b.operation_key").Where(sq.Eq{"b.active_version": r.uaCapture.cohortVersion}))
	if e != nil {
		return nil, e
	}
	if len(bindings) == 0 {
		return versions, nil
	}
	if len(bindings) != 1 || r.uaCapture.cohortVersion != "stand-fleet-v1" {
		return nil, standSeedConflict()
	}
	b := bindings[0]
	if b.Source != "dev100-v1" || b.State != "completed" {
		return nil, standSeedConflict()
	}
	active, w, e := readFundTx(ctx, tx, r.uaCapture.cohortVersion, false)
	if e != nil {
		return nil, e
	}
	source, old, e := readFundTx(ctx, tx, b.Source, false)
	if e != nil {
		return nil, e
	}
	if active.ExpectedCount != 1100 || source.ExpectedCount != 100 || active.ManifestSHA256 != b.ActiveSHA || source.ManifestSHA256 != b.SourceSHA || !standSeedSubset(old, w) {
		return nil, standSeedConflict()
	}
	return append(versions, b.Source), nil
}

// uaEnrollmentContextPredicate использует только exact account binding принятого active target.
func (r *Repository) uaEnrollmentContextPredicate(alias string) sq.Sqlizer {
	if r.uaCapture.appScope != "cohort" {
		return sq.Eq{alias + ".cohort_version": r.uaCapture.cohortVersion}
	}
	active := r.uaCapture.cohortVersion
	return sq.Or{
		sq.And{sq.Eq{alias + ".cohort_version": active}, sq.Expr(`NOT EXISTS(SELECT 1 FROM stand_seed_context_binding b WHERE b.active_version=? AND b.actor_id=`+alias+`.subject_id)`, active)},
		sq.Expr(`EXISTS(SELECT 1 FROM stand_seed_context_binding b WHERE b.active_version=? AND b.actor_id=`+alias+`.subject_id AND b.source_version=`+alias+`.cohort_version)`, active),
	}
}
