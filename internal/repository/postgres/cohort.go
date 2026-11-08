package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// CaptureCohort фиксирует только существующие показательные объекты без изменения их состояния.
func (r *Repository) CaptureCohort(ctx context.Context, version string) (domain.Cohort, error) {
	out := domain.Cohort{Version: version, ExpectedCount: 100}
	if strings.TrimSpace(version) != version || version == "" || len(version) > 120 {
		return out, domain.NewError(domain.Invalid, "Некорректная версия когорты")
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	if _, err = execute(ctx, tx, sq.Expr("SELECT pg_advisory_xact_lock(?)", int64(74019323))); err != nil {
		return out, err
	}
	wells, err := list[domain.Well](ctx, tx, sqlBuilder.Select(wellColumns).From("well").Where(sq.Or{sq.Eq{"fund_type": "presentation"}, sq.And{sq.GtOrEq{"unitek_id": -900099}, sq.LtOrEq{"unitek_id": -900000}}}).OrderBy("id").Suffix("FOR SHARE"))
	if err != nil {
		return out, err
	}
	if len(wells) != 100 {
		return out, domain.NewError(domain.Invalid, "Capture требует ровно 100 существующих presentation-скважин")
	}
	type binding struct {
		ID       int64
		UnitekID *int64
		ArmitsID *int64
		Revision int64
	}
	bindings := make([]binding, 0, 100)
	seen := map[int64]bool{}
	for _, w := range wells {
		if w.UnitekID == nil || *w.UnitekID < -900099 || *w.UnitekID > -900000 || seen[*w.UnitekID] || w.FundType != "presentation" || w.NGDU != -900 || w.Department != -900 {
			return out, domain.NewError(domain.Invalid, "Некорректные привязки presentation-скважин")
		}
		seen[*w.UnitekID] = true
		bindings = append(bindings, binding{w.ID, w.UnitekID, w.ArmitsID, w.Revision})
	}
	raw, err := json.Marshal(bindings)
	if err != nil {
		return out, err
	}
	digest := sha256.Sum256(raw)
	out.ManifestSHA256 = hex.EncodeToString(digest[:])
	r.uaEligibilityHookTx(ctx, tx)
	if _, err = execute(ctx, tx, sqlBuilder.Insert("app_cohort").Columns("version", "manifest_sha256").Values(version, out.ManifestSHA256)); err != nil {
		return out, translate(err)
	}
	for _, w := range wells {
		if _, err = execute(ctx, tx, sqlBuilder.Insert("app_cohort_member").Columns("version", "well_id", "unitek_id", "armits_id", "revision").Values(version, w.ID, w.UnitekID, w.ArmitsID, w.Revision)); err != nil {
			return out, err
		}
	}
	r.uaEligibilityHookTx(ctx, tx)
	return out, tx.Commit(ctx)
}

func (r *Repository) CohortMembers(ctx context.Context, version string) (domain.Cohort, []domain.Well, error) {
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return domain.Cohort{}, nil, e
	}
	defer tx.Rollback(ctx)
	c, w, e := readFundTx(ctx, tx, version, false)
	if e != nil {
		return c, nil, e
	}
	return c, w, tx.Commit(ctx)
}

type fundBinding struct {
	ID       int64  `json:"ID"`
	UnitekID *int64 `json:"UnitekID"`
	ArmitsID *int64 `json:"ArmitsID"`
	Revision int64  `json:"Revision"`
}

func fundBindingSHA(rows []fundBinding) (string, error) {
	raw, e := json.Marshal(rows)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}
func sameFundID(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
func readFundTx(ctx context.Context, tx pgx.Tx, version string, lock bool) (domain.Cohort, []domain.Well, error) {
	c := domain.Cohort{Version: version}
	q := sqlBuilder.Select("manifest_sha256,expected_count").From("app_cohort").Where(sq.Eq{"version": version})
	if lock {
		q = q.Suffix("FOR SHARE")
	}
	row, e := one[struct {
		Manifest string `json:"manifest_sha256"`
		Expected int    `json:"expected_count"`
	}](ctx, tx, q)
	if e != nil {
		return c, nil, e
	}
	c.ManifestSHA256 = row.Manifest
	c.ExpectedCount = row.Expected
	membersQ := sqlBuilder.Select("well_id AS \"ID\",unitek_id AS \"UnitekID\",armits_id AS \"ArmitsID\",revision AS \"Revision\"").From("app_cohort_member").Where(sq.Eq{"version": version}).OrderBy("well_id")
	if lock {
		membersQ = membersQ.Suffix("FOR SHARE")
	}
	members, e := list[fundBinding](ctx, tx, membersQ)
	if e != nil {
		return c, nil, e
	}
	digest, e := fundBindingSHA(members)
	if e != nil {
		return c, nil, e
	}
	if c.ExpectedCount < 1 || c.ExpectedCount > 10000 || len(members) != c.ExpectedCount || digest != c.ManifestSHA256 {
		return c, nil, domain.NewError(domain.Unavailable, "Повреждён immutable manifest фонда")
	}
	ids := make([]int64, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.ID)
	}
	wellsQ := sqlBuilder.Select(wellColumns).From("well").Where(sq.Eq{"id": ids}).OrderBy("id")
	if lock {
		wellsQ = wellsQ.Suffix("FOR SHARE")
	}
	wells, e := list[domain.Well](ctx, tx, wellsQ)
	if e != nil {
		return c, nil, e
	}
	if len(wells) != c.ExpectedCount {
		return c, nil, domain.NewError(domain.Unavailable, "Неполный состав фонда")
	}
	for i, w := range wells {
		m := members[i]
		if w.ID != m.ID || !sameFundID(w.UnitekID, m.UnitekID) || !sameFundID(w.ArmitsID, m.ArmitsID) {
			return c, nil, domain.NewError(domain.Unavailable, "Изменена привязка фонда")
		}
	}
	return c, wells, nil
}

// CaptureFund фиксирует только явный отсортированный состав и утверждённый binding digest.
func (r *Repository) CaptureFund(ctx context.Context, in domain.FundCapture) (domain.Cohort, error) {
	c := domain.Cohort{Version: in.Version, ExpectedCount: in.ExpectedCount}
	if strings.TrimSpace(in.Version) != in.Version || in.Version == "" || len(in.Version) > 120 || in.ExpectedCount < 1 || in.ExpectedCount > 10000 || len(in.WellIDs) != in.ExpectedCount {
		return c, domain.NewError(domain.Invalid, "Некорректный manifest фонда")
	}
	for i, id := range in.WellIDs {
		if id <= 0 || i > 0 && id <= in.WellIDs[i-1] {
			return c, domain.NewError(domain.Invalid, "Нужны уникальные отсортированные ID")
		}
	}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if e != nil {
		return c, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL statement_timeout='5s'; SET LOCAL lock_timeout='2s'`); e != nil {
		return c, e
	}
	if _, e = execute(ctx, tx, sq.Expr("SELECT pg_advisory_xact_lock(?)", int64(74019323))); e != nil {
		return c, e
	}
	wells, e := list[domain.Well](ctx, tx, sqlBuilder.Select(wellColumns).From("well").Where(sq.Eq{"id": in.WellIDs}).OrderBy("id").Suffix("FOR SHARE"))
	if e != nil {
		return c, e
	}
	ids := []int64{}
	bindings := []fundBinding{}
	seen := map[int64]bool{}
	for _, w := range wells {
		if w.UnitekID == nil || w.ArmitsID == nil || seen[*w.UnitekID] {
			return c, domain.NewError(domain.Invalid, "Неоднозначные external bindings")
		}
		seen[*w.UnitekID] = true
		ids = append(ids, w.ID)
		bindings = append(bindings, fundBinding{w.ID, w.UnitekID, w.ArmitsID, w.Revision})
	}
	digest, e := fundBindingSHA(bindings)
	if e != nil {
		return c, e
	}
	if !slices.Equal(ids, in.WellIDs) || digest != in.ExpectedBindingSHA256 {
		return c, domain.NewError(domain.Invalid, "Manifest не соответствует captured bindings")
	}
	c.ManifestSHA256 = digest
	if _, e = execute(ctx, tx, sqlBuilder.Insert("app_cohort").Columns("version", "manifest_sha256", "expected_count").Values(c.Version, c.ManifestSHA256, c.ExpectedCount)); e != nil {
		return c, translate(e)
	}
	for _, w := range wells {
		if _, e = execute(ctx, tx, sqlBuilder.Insert("app_cohort_member").Columns("version", "well_id", "unitek_id", "armits_id", "revision", "namespace", "source").Values(c.Version, w.ID, w.UnitekID, w.ArmitsID, w.Revision, "ordinary", "explicit_fund_capture")); e != nil {
			return c, e
		}
	}
	r.uaEligibilityHookTx(ctx, tx)
	return c, tx.Commit(ctx)
}
