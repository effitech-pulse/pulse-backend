package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

var _ service.UAResultStore = (*Repository)(nil)

type uaSourceBranch struct {
	kind, from, key, revision, at, actor, well, permission, alias string
	joins                                                         []string
	where                                                         sq.And
}

func (r *Repository) uaSourceBranches(s domain.UAScope) []uaSourceBranch {
	out := []uaSourceBranch{
		{kind: "manual_check", from: "manual_check m", key: "m.id", revision: "0::bigint", at: "m.source_recorded_at", actor: "m.actor_account_id::text", well: "m.well_id", permission: "checks.read", alias: "m", joins: []string{"well w ON w.id=m.well_id"}, where: sq.And{sq.Eq{"m.actor_kind": "personal"}}},
		{kind: "check_review", from: "review_event e", key: "e.target_id", revision: "e.revision", at: "e.source_recorded_at", actor: "e.actor_account_id::text", well: "c.well_id", permission: "checks.read", alias: "e", joins: []string{"case_review c ON (c.kind,c.target_id)=(e.kind,e.target_id)", "manual_check m ON m.id=c.check_id AND m.id=e.target_id", "well w ON w.id=m.well_id"}, where: sq.And{sq.Eq{"e.kind": "check", "e.actor_kind": "personal", "c.file_job_id": nil, "c.alert_id": nil}, sq.Expr(`(e.before_state-ARRAY['revision','updated_at'])<>(e.after_state-ARRAY['revision','updated_at']) OR e.comment<>''`)}},
		{kind: "alert_review", from: "review_event e", key: "e.target_id", revision: "e.revision", at: "e.source_recorded_at", actor: "e.actor_account_id::text", well: "a.app_well_id", permission: "alerts.read", alias: "e", joins: []string{"case_review c ON (c.kind,c.target_id)=(e.kind,e.target_id)", "ml_alert a ON a.id=c.alert_id AND a.id::text=e.target_id", "well w ON w.id=a.app_well_id"}, where: sq.And{sq.Eq{"e.kind": "alert", "e.actor_kind": "personal", "c.file_job_id": nil, "c.check_id": nil}, sq.Expr(`(e.before_state-ARRAY['revision','updated_at'])<>(e.after_state-ARRAY['revision','updated_at']) OR e.comment<>''`)}},
		{kind: "well_event", from: "well_event e", key: "e.well_id::text", revision: "e.revision", at: "e.source_recorded_at", actor: "e.actor_account_id::text", well: "e.well_id", permission: "wells.history.read", alias: "e", joins: []string{"well w ON w.id=e.well_id"}, where: sq.And{sq.Eq{"e.actor_kind": "personal"}, sq.Expr(`(e.before_state-ARRAY['revision','updated_at'])<>(e.after_state-ARRAY['revision','updated_at'])`)}},
		{kind: "passport_receipt", from: "equipment_passport_receipt h", key: "h.id::text", revision: "0::bigint", at: "h.recorded_at", actor: "h.owner_id::text", well: "NULL::bigint", permission: "equipment_passports.read", alias: "h", where: sq.And{sq.Eq{"h.owner_id": *s.Principal.AccountID, "h.app_scope": s.AppScope, "h.cohort_version": s.CohortVersion}, sq.Expr(`CASE WHEN jsonb_typeof(h.payload->'changed_count')='number' THEN (h.payload->>'changed_count')::numeric>0 ELSE false END`)}},
		{kind: "work_event", from: "work_record_event e", key: "e.id::text", revision: "e.revision", at: "e.recorded_at", actor: "e.payload->'actor'->>'account_id'", well: "e.well_id", permission: "work_records.history.read", alias: "e", joins: []string{"work_record wr ON wr.id=e.work_id AND wr.well_id=e.well_id", "well w ON w.id=e.well_id"}},
	}
	if p := r.fileJobPolicy; p != nil && slices.Contains(p.AllowedAccountIDs, *s.Principal.AccountID) {
		fileWhere := sq.And{sq.Eq{"w.active": true, "w.archived_at": nil, "j.state": "succeeded", "j.actor_account_id": *s.Principal.AccountID, "j.pilot_run_id": p.RunID, "j.cohort_version": p.CohortVersion, "j.cohort_manifest_sha256": p.CohortManifestSHA256}, sq.Expr(`current_schema()=?`, p.TestSchema), sq.Expr(`EXISTS(SELECT 1 FROM file_job_pilot_guard g WHERE g.id AND g.run_id=? AND g.manifest_sha256=? AND g.synthetic_only)`, p.RunID, p.ManifestSHA256), sq.Expr(`EXISTS(SELECT 1 FROM app_cohort_member cm JOIN app_cohort cc ON cc.version=cm.version WHERE cm.well_id=j.well_id AND cc.version=? AND cc.manifest_sha256=?)`, p.CohortVersion, p.CohortManifestSHA256)}
		out = append(out, uaSourceBranch{kind: "file_check", from: "file_job j", key: "j.id", revision: "0::bigint", at: "j.finished_at", actor: "j.actor_account_id::text", well: "j.well_id", permission: "filechecks.read", alias: "j", joins: []string{"file_check_result fr ON fr.input_id=j.input_id", "well w ON w.id=j.well_id"}, where: append(append(sq.And{}, fileWhere...), sq.Eq{"j.ua_actor_kind": "personal"})})
		out = append(out, uaSourceBranch{kind: "file_check_review", from: "review_event e", key: "e.target_id", revision: "e.revision", at: "e.source_recorded_at", actor: "e.actor_account_id::text", well: "j.well_id", permission: "filechecks.read", alias: "e", joins: []string{"case_review c ON (c.kind,c.target_id)=(e.kind,e.target_id)", "file_job j ON j.id=c.file_job_id AND j.id=e.target_id", "file_check_result fr ON fr.input_id=j.input_id", "well w ON w.id=j.well_id"}, where: append(append(sq.And{}, fileWhere...), sq.Eq{"e.kind": "file_check", "e.actor_kind": "personal", "c.check_id": nil, "c.alert_id": nil}, sq.Expr(`(e.before_state-ARRAY['revision','updated_at'])<>(e.after_state-ARRAY['revision','updated_at']) OR e.comment<>''`))})
	}
	return out
}
func uaPassportSourceScope(a domain.AuthorizationSnapshot, s domain.UAScope) sq.Sqlizer {
	bad := sq.Or{sq.Eq{"pw.id": nil}, sq.Expr("NOT (?)", visibleWellPredicate(a, "pw"))}
	if s.AppScope == "cohort" {
		bad = append(bad, sq.NotEq{"pw.id": s.WellIDs})
	}
	q := sqlBuilder.Select("1").From("unnest(h.target_well_ids) AS uw(id)").LeftJoin("well pw ON pw.id=uw.id").Where(bad)
	return sq.Expr("NOT EXISTS(?)", q)
}
func uaSourceQuery(b uaSourceBranch, s domain.UAScope, a domain.AuthorizationSnapshot) sq.SelectBuilder {
	q := sqlBuilder.Select(b.key+" AS source_key", b.revision+" AS revision", b.at+" AS recorded_at", b.actor+" AS actor_id", b.well+" AS well_id").Column(sq.Expr("?::text AS kind", b.kind)).Column(sq.Expr("?::text||':'||"+b.key+"||':'||("+b.revision+")::text AS sort_key", b.kind)).From(b.from)
	for _, join := range b.joins {
		q = q.Join(join)
	}
	q = q.Where(b.where)
	if b.kind == "passport_receipt" {
		q = q.Where(uaPassportSourceScope(a, s))
		sourcePermission := sq.Or{}
		if a.Require("equipment_passports.update") == nil {
			sourcePermission = append(sourcePermission, sq.Eq{"h.source": "manual"})
		}
		if a.Require("equipment_passports.import") == nil {
			sourcePermission = append(sourcePermission, sq.Eq{"h.source": "excel"})
		}
		q = q.Where(sourcePermission)
	} else {
		q = q.Where(visibleWellPredicate(a, "w"))
		if s.AppScope == "cohort" {
			q = q.Where(sq.Eq{"w.id": s.WellIDs})
		}
	}
	return q
}
func (r *Repository) uaResultFrame(ctx context.Context, tx pgx.Tx, s domain.UAScope) (domain.UAAccessState, error) {
	if s.Principal.AccountID == nil {
		return domain.UAAccessState{}, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if e := uaLockUsers(ctx, tx, []int64{*s.Principal.AccountID}); e != nil {
		return domain.UAAccessState{}, e
	}
	v, e := r.uaAuthorityTx(ctx, tx, s)
	if e != nil {
		return v, e
	}
	if !v.Activation.PolicyApproved || v.Activation.PolicyVersion != s.PolicyVersion {
		return v, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	if s.Generation != 0 && s.Generation != v.Activation.Generation {
		return v, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
	}
	return v, nil
}
func (r *Repository) ListUAResults(ctx context.Context, s domain.UAScope, in domain.UAResultQuery) (out domain.UAResultRecords, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	out.Items = []domain.UAResolvedResult{}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	ids := []int64{}
	if in.EmployeeID != nil {
		ids = append(ids, *in.EmployeeID)
	}
	if s.Principal.AccountID != nil {
		ids = append(ids, *s.Principal.AccountID)
	}
	if e = uaLockUsers(ctx, tx, ids); e != nil {
		return out, e
	}
	v, e := r.uaResultFrame(ctx, tx, s)
	if e != nil {
		return out, e
	}
	subject := *s.Principal.AccountID
	if in.View == "self" {
		if !v.Activation.SelfHistory {
			return out, domain.UAErrorf(domain.Forbidden, "feature_off")
		}
		if v.Authorization.Require(domain.UAResultsSelfRead) != nil {
			return out, domain.UAErrorf(domain.Forbidden, "permission_required")
		}
	} else {
		if !v.Activation.Tasks {
			return out, domain.UAErrorf(domain.Forbidden, "feature_off")
		}
		subject = *in.EmployeeID
		if e = uaRequireGrantTx(ctx, tx, s, v.Authorization, subject, domain.UAWorkEmployeeRead); e != nil {
			return out, e
		}
	}
	if in.TaskID != nil {
		if _, e = r.uaLoadTask(ctx, tx, s, v.Authorization, *in.TaskID, false); e != nil {
			return out, e
		}
	}
	var cutoff *time.Time
	if e = tx.QueryRow(ctx, `SELECT cutoff_at FROM ua_activation WHERE id`).Scan(&cutoff); e != nil {
		return out, e
	}
	if cutoff == nil {
		return out, tx.Commit(ctx)
	}
	now := uaNow(s)
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -in.WindowDays)
	if cutoff.After(from) {
		from = *cutoff
	}
	union := []sq.Sqlizer{}
	for _, b := range r.uaSourceBranches(s) {
		if v.Authorization.Require(domain.Permission(b.permission)) != nil {
			continue
		}
		q := uaSourceQuery(b, s, v.Authorization).Where(sq.Expr(b.actor+"=?", strconv.FormatInt(subject, 10))).Where(sq.GtOrEq{b.at: from}).Where(sq.LtOrEq{b.at: now})
		union = append(union, q)
	}
	if len(union) == 0 {
		return out, tx.Commit(ctx)
	}
	query := sqlBuilder.Select("source_key", "revision", "recorded_at", "actor_id", "well_id", "kind", "sort_key").FromSelect(uaUnionSelect(union), "sources")
	if in.BeforeAt != nil {
		query = query.Where(sq.Expr("(recorded_at,sort_key)<(?,?)", *in.BeforeAt, in.BeforeKey))
	}
	query = query.OrderBy("recorded_at DESC", "sort_key DESC").Limit(uint64(in.Limit + 1))
	raw, args, e := build(query)
	if e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, raw, args...)
	if e != nil {
		return out, e
	}
	type candidate struct {
		loc   domain.UAResultLocator
		at    time.Time
		actor string
		well  *int64
		sort  string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if e = rows.Scan(&c.loc.Key, &c.loc.Revision, &c.at, &c.actor, &c.well, &c.loc.Kind, &c.sort); e != nil {
			rows.Close()
			return out, e
		}
		candidates = append(candidates, c)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	out.More = len(candidates) > in.Limit
	if out.More {
		candidates = candidates[:in.Limit]
	}
	for _, c := range candidates {
		result, e := r.resolveUAResultLocatorTx(ctx, tx, s, c.loc)
		if e != nil {
			return out, e
		}
		out.Items = append(out.Items, result)
	}
	return out, tx.Commit(ctx)
}

// uaUnionSelect retains parameterization across all static allowlisted branches.
func uaUnionSelect(branches []sq.Sqlizer) sq.SelectBuilder {
	parts := ""
	args := []any{}
	for i, b := range branches {
		if i > 0 {
			parts += " UNION ALL "
		}
		parts += "(?)"
		args = append(args, b)
	}
	return sqlBuilder.Select("*").PrefixExpr(sq.Expr("WITH ua_source_union AS ("+parts+")", args...)).From("ua_source_union")
}

func (r *Repository) resolveUAResultTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, token string) (domain.UAResolvedResult, error) {
	loc, e := readUAResultToken(ctx, tx, s, token, "result")
	if e != nil {
		return domain.UAResolvedResult{}, e
	}
	return r.resolveUAResultLocatorTx(ctx, tx, s, loc)
}
func uaSourceError(e error) error {
	if e == nil {
		return nil
	}
	var de *domain.Error
	if errors.As(e, &de) && (de.Kind == domain.Missing || de.Kind == domain.Forbidden) {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	var ue *domain.UAError
	if errors.As(e, &ue) {
		return e
	}
	return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
}
func (r *Repository) resolveUAResultLocatorTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, loc domain.UAResultLocator) (out domain.UAResolvedResult, err error) {
	defer func() { err = uaSourceError(err) }()
	a, e := authorization(ctx, tx, *s.Principal.AccountID)
	if e != nil {
		return out, e
	}
	if !a.Active || a.Epoch != s.Principal.Authorization.Epoch {
		return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	var branch *uaSourceBranch
	for _, b := range r.uaSourceBranches(s) {
		if b.kind == loc.Kind {
			copy := b
			branch = &copy
			break
		}
	}
	if branch == nil || a.Require(domain.Permission(branch.permission)) != nil || loc.Key == "" || len(loc.Key) > 512 || loc.Revision < 0 {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	q := uaSourceQuery(*branch, s, a).Where(sq.Expr(branch.key+"=?", loc.Key)).Where(sq.Expr(branch.revision+"=?", loc.Revision)).Suffix("FOR SHARE OF " + branch.alias)
	raw, args, e := build(q)
	if e != nil {
		return out, e
	}
	var actor string
	var well *int64
	var at time.Time
	var key, kind, sort string
	var revision int64
	if e = tx.QueryRow(ctx, raw, args...).Scan(&key, &revision, &at, &actor, &well, &kind, &sort); errors.Is(e, pgx.ErrNoRows) {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return out, e
	}
	actorID, e := strconv.ParseInt(actor, 10, 64)
	if e != nil || actorID <= 0 {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	var erased bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, actorID).Scan(&erased); e != nil {
		return out, e
	}
	if erased {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	employee, e := uaEmployee(ctx, tx, actorID)
	if e != nil {
		return out, e
	}
	if employee == nil {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	out = domain.UAResolvedResult{Locator: loc, ActorID: actorID, RecordedAt: at, Key: sort, Summary: domain.UAResultSummary{Kind: kind, Actor: *employee, RecordedAt: domain.UATimestamp(at), Outcome: "committed", CanLink: true}}
	if revision > 0 {
		v := strconv.FormatInt(revision, 10)
		out.Summary.ExactRevision = &v
	}
	if well != nil {
		w, e := requireScopedWellTx(ctx, tx, domain.Permission(branch.permission), *well)
		if e != nil {
			return out, e
		}
		number := w.WellNumber
		out.Summary.Well = &domain.UATaskWell{WellID: *well, Number: number}
	}
	switch kind {
	case "manual_check", "check_review", "alert_review", "well_event":
		source := "mc"
		tab := "checks"
		label := "Проверка периода"
		switch kind {
		case "check_review":
			source = "review.check"
			label = "Решение по проверке"
		case "alert_review":
			source = "review.alert"
			label = "Решение по тревоге"
		case "well_event":
			source = "well"
			tab = "history"
			label = "Изменение карточки"
		}
		eventID, e := service.EncodeEventID(domain.EventLocator{Source: source, Target: key, Revision: revision})
		if e != nil {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		out.Target = domain.UAOpenTarget{Kind: "event", EventID: eventID, WellID: *well, Tab: tab}
		out.Summary.Label = label
	case "passport_receipt":
		receiptID, e := strconv.ParseInt(key, 10, 64)
		if e != nil {
			return out, e
		}
		h, e := one[passportReceiptRecord](ctx, tx, passportReceiptQuery().Where(sq.Eq{"id": receiptID, "owner_id": *s.Principal.AccountID}))
		if e != nil {
			return out, e
		}
		if e = passportReceiptAccess(ctx, tx, domain.PassportPolicy{AppScope: s.AppScope, CohortVersion: s.CohortVersion}, a, h); e != nil {
			return out, e
		}
		out.Summary.Label = "Паспорт оборудования"
		out.Target = domain.UAOpenTarget{Kind: "passport_receipt", ReceiptID: receiptID}
	case "work_event":
		eventID, e := strconv.ParseInt(key, 10, 64)
		if e != nil {
			return out, e
		}
		row, e := one[struct {
			Payload domain.WorkEvent
			State   string
		}](ctx, tx, sqlBuilder.Select("e.payload", "w.state").From("work_record_event e").Join("work_record w ON w.id=e.work_id").Where(sq.Eq{"e.id": eventID, "e.revision": revision}).Suffix("FOR SHARE OF w"))
		if e != nil {
			return out, e
		}
		out.Voided = row.State == "voided"
		out.Summary.Label = "Запись о работе"
		out.Summary.ClaimedPerformer = row.Payload.After.Performer
		out.Target = domain.UAOpenTarget{Kind: "work_event", WellID: *well, WorkID: int64(row.Payload.WorkID), EventID: key, Revision: revision}
	case "file_check", "file_check_review":
		row, e := r.privateReviewJobTx(ctx, tx, *well, key)
		if e != nil {
			return out, e
		}
		if row.CheckID == nil {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		if kind == "file_check" {
			out.Summary.Label = "Файловая проверка"
			out.Target = domain.UAOpenTarget{Kind: "file_check", WellID: *well, CheckID: *row.CheckID}
		} else {
			out.Summary.Label = "Решение по файловой проверке"
			out.Target = domain.UAOpenTarget{Kind: "file_check_review", WellID: *well, JobID: key, ReviewRevision: revision}
		}
	default:
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	var linked bool
	canonical, _ := json.Marshal(loc)
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_task_result_link WHERE source_kind=$1 AND source_key=$2 AND removed_revision IS NULL)`, loc.Kind, string(canonical)).Scan(&linked); e != nil {
		return out, e
	}
	out.Summary.CanLink = !out.Voided && !linked
	if e = domain.ValidateUAOpenTarget(out.Target); e != nil {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	return out, nil
}
func (r *Repository) OpenUAResult(ctx context.Context, s domain.UAScope, in domain.UAOpenInput) (out domain.UAOpenTarget, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	// Decrypt before locking: task tokens use the same sorted user → UA → task → source order as commands.
	token, e := readUAResultPayload(ctx, tx, s, in.OpenToken, "")
	if e != nil {
		return out, e
	}
	if token.Purpose == "task_open" {
		if token.TaskID <= 0 || token.LinkID <= 0 {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		ids, e := r.uaLockTaskParticipants(ctx, tx, s, token.TaskID, nil)
		if e != nil {
			return out, e
		}
		v, e := r.uaTaskFrame(ctx, tx, s, ids, false)
		if e != nil {
			return out, e
		}
		if token.Generation != v.Activation.Generation {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		task, e := r.uaLoadTask(ctx, tx, s, v.Authorization, token.TaskID, true)
		if e != nil {
			return out, e
		}
		if !uaContainsID(ids, task.AssigneeID) {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		var raw []byte
		if e = tx.QueryRow(ctx, `SELECT protected_locator FROM ua_task_result_link WHERE task_id=$1 AND link_id=$2`, task.ID, token.LinkID).Scan(&raw); errors.Is(e, pgx.ErrNoRows) {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		if e != nil {
			return out, e
		}
		var loc domain.UAResultLocator
		if len(raw) > 2048 || json.Unmarshal(raw, &loc) != nil || loc != token.Locator {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		result, e := r.resolveUAResultLocatorTx(ctx, tx, s, loc)
		if e != nil {
			return out, e
		}
		return result.Target, tx.Commit(ctx)
	}
	if token.Purpose != "open" || token.TaskID != 0 || token.LinkID != 0 {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	v, e := r.uaResultFrame(ctx, tx, s)
	if e != nil {
		return out, e
	}
	if token.Generation != v.Activation.Generation {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	result, e := r.resolveUAResultLocatorTx(ctx, tx, s, token.Locator)
	if e != nil {
		return out, e
	}
	if result.ActorID == *s.Principal.AccountID && v.Activation.SelfHistory && v.Authorization.Require(domain.UAResultsSelfRead) == nil {
	} else {
		if !v.Activation.Tasks {
			return out, domain.UAErrorf(domain.Forbidden, "feature_off")
		}
		if e = uaRequireGrantTx(ctx, tx, s, v.Authorization, result.ActorID, domain.UAWorkEmployeeRead); e != nil {
			return out, e
		}
	}
	return result.Target, tx.Commit(ctx)
}
