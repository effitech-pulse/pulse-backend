package postgres

import (
	"context"
	"encoding/json"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (r *Repository) OperatingCapabilities(ctx context.Context, policy domain.OperatingPolicy) (domain.OperatingCapabilities, error) {
	v := domain.OperatingCapabilities{SchemaVersion: domain.OperatingSchemaVersion, Timezone: "Europe/Moscow", Limits: domain.OperatingLimits{MaxPeriodDays: 366, MaxWells: 10000, MaxIntervals: 200000, MaxPageSize: 200}}
	if e := r.ValidateOperatingReports(ctx); e != nil {
		return v, e
	}
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return v, e
	}
	defer tx.Rollback(ctx)
	a, _, e := operatingAuthority(ctx, tx)
	if e != nil {
		return v, e
	}
	v.CanRead = a.Require("operating_reports.read") == nil
	v.Enabled = v.CanRead
	v.CanUpdate = a.Require("operating_states.update") == nil
	v.CanExport = a.Require("operating_reports.export") == nil
	if !v.CanRead {
		v.Reason = "permission_required"
	}
	return v, tx.Commit(ctx)
}
func (r *Repository) ReadOperatingSnapshot(ctx context.Context, p domain.OperatingPolicy, q domain.OperatingQuery) (domain.OperatingSnapshot, error) {
	return r.readOperatingSnapshot(ctx, p, q, false)
}
func (r *Repository) readOperatingSnapshot(ctx context.Context, p domain.OperatingPolicy, q domain.OperatingQuery, includeCurrent bool, permissions ...domain.Permission) (domain.OperatingSnapshot, error) {
	out := domain.OperatingSnapshot{Wells: []domain.OperatingWell{}, Intervals: []domain.OperatingInterval{}}
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	permissions = append(permissions, "operating_reports.read")
	a, _, e := operatingAuthority(ctx, tx, permissions...)
	if e != nil {
		return out, e
	}
	if p.AppScope != "research" && p.AppScope != "cohort" || p.AppScope == "cohort" && p.CohortVersion == "" {
		return out, domain.OperatingError(domain.Unavailable, "operating_unavailable")
	}
	query := sqlBuilder.Select("w.id,w.well_number,w.ngdu,w.department,w.active,w.archived_at,COALESCE(t.revision,0),n.name,d.name,w.revision,w.fund_type,w.unitek_id,w.armits_id").From("well w").LeftJoin("operating_timeline t ON t.well_id=w.id").LeftJoin("ngdu n ON n.id=w.ngdu").LeftJoin("department d ON d.id=w.department").Where(visibleWellPredicate(a, "w"))
	if p.AppScope == "cohort" {
		query = query.Where(sq.Expr("w.id IN (?)", sqlBuilder.Select("well_id").From("app_cohort_member").Where(sq.Eq{"version": p.CohortVersion})))
	}
	// Archive is a well-selection predicate, applied before fetching/capping inputs.
	for _, filter := range q.Query.Filters {
		if filter.Field == "archived" && len(filter.Values) == 1 {
			var archived bool
			if e := json.Unmarshal(filter.Values[0], &archived); e != nil {
				return out, domain.OperatingError(domain.Invalid, "validation_error")
			}
			if archived {
				query = query.Where(sq.NotEq{"w.archived_at": nil})
			} else {
				query = query.Where(sq.Eq{"w.archived_at": nil})
			}
		}
	}
	if !q.Selection.IncludeArchived {
		query = query.Where(sq.Eq{"w.archived_at": nil})
	}
	if len(q.Selection.WellIDs) > 0 {
		ids := []int64{}
		for _, v := range q.Selection.WellIDs {
			ids = append(ids, int64(v))
		}
		query = query.Where(sq.Eq{"w.id": ids})
	}
	if len(q.Selection.NGDUIDs) > 0 {
		ids := []int64{}
		for _, v := range q.Selection.NGDUIDs {
			ids = append(ids, int64(v))
		}
		query = query.Where(sq.Eq{"w.ngdu": ids})
	}
	if len(q.Selection.DepartmentIDs) > 0 {
		ids := []int64{}
		for _, v := range q.Selection.DepartmentIDs {
			ids = append(ids, int64(v))
		}
		query = query.Where(sq.Eq{"w.department": ids})
	}
	if q.Selection.Search != "" {
		query = query.Where(sq.Expr("strpos(lower(COALESCE(w.well_number,'')),lower(?))>0", q.Selection.Search))
	}
	sql, args, e := build(query.OrderBy("w.id").Limit(10001))
	if e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, sql, args...)
	if e != nil {
		return out, e
	}
	ids := []int64{}
	type sourceWell struct {
		ID, Revision   int64
		Fund           string
		Unitek, Armits *int64
	}
	sourceWells := []sourceWell{}
	for rows.Next() {
		var id, ngdu, department, revision, wellRevision int64
		var fund string
		var unitek, armits *int64
		var number, ngduName, departmentName *string
		var active bool
		var archived *time.Time
		if e = rows.Scan(&id, &number, &ngdu, &department, &active, &archived, &revision, &ngduName, &departmentName, &wellRevision, &fund, &unitek, &armits); e != nil {
			rows.Close()
			return out, e
		}
		w := domain.OperatingWell{WellID: domain.PassportID(id), WellNumber: number, Active: active, TimelineRevision: domain.PassportRevision(revision)}
		if archived != nil {
			v := domain.OperatingTime{Time: *archived}
			w.ArchivedAt = &v
		}
		if ngdu > 0 && ngduName != nil {
			w.NGDU = &domain.OperatingReference{ID: domain.PassportID(ngdu), Name: *ngduName}
		}
		if department > 0 && departmentName != nil {
			w.Department = &domain.OperatingReference{ID: domain.PassportID(department), Name: *departmentName}
		}
		out.Wells = append(out.Wells, w)
		ids = append(ids, id)
		sourceWells = append(sourceWells, sourceWell{id, wellRevision, fund, unitek, armits})
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	if len(out.Wells) > 10000 {
		return out, domain.OperatingError(domain.Invalid, "report_too_large")
	}
	if len(ids) > 0 {
		intervals := sqlBuilder.Select(operatingColumns).From("operating_interval").Where(sq.Eq{"well_id": ids, "validity": "recorded"})
		if q.Mode == "current" {
			intervals = intervals.Where(sq.LtOrEq{"effective_from": q.AsOf.Time}).Where(sq.Or{sq.Eq{"effective_to": nil}, sq.Gt{"effective_to": q.AsOf.Time}})
		} else {
			intervals = intervals.Where(sq.Lt{"effective_from": q.To.Time}).Where(sq.Or{sq.Eq{"effective_to": nil}, sq.Gt{"effective_to": q.From.Time}})
		}
		out.Intervals, e = operatingIntervalRows(ctx, tx, intervals.OrderBy("well_id,effective_from,id").Limit(200001))
		if e != nil {
			return out, e
		}
		if len(out.Intervals) > 200000 {
			return out, domain.OperatingError(domain.Invalid, "report_too_large")
		}
	}
	if includeCurrent && len(ids) > 0 {
		now := time.Now().UTC().Truncate(time.Microsecond)
		out.CurrentIntervals, e = operatingIntervalRows(ctx, tx, sqlBuilder.Select(operatingColumns).From("operating_interval").Where(sq.Eq{"well_id": ids, "validity": "recorded"}).Where(sq.LtOrEq{"effective_from": now}).Where(sq.Or{sq.Eq{"effective_to": nil}, sq.Gt{"effective_to": now}}).OrderBy("well_id,effective_from,id").Limit(200001))
		if e != nil {
			return out, e
		}
	}
	if q.SourceFields != nil {
		if e = a.Require("integrations.read", "telemetry.read"); e != nil {
			return out, domain.OperatingError(domain.Forbidden, "permission_required")
		}
		wellIDs := make([]domain.PassportID, len(ids))
		for n, id := range ids {
			wellIDs[n] = domain.PassportID(id)
		}
		out.SourceFields, e = readOperatingSourceFieldsTx(ctx, tx, *q.SourceFields, wellIDs, q.AsOf.Time)
		if e != nil {
			return out, e
		}
	}
	out.CanReadWork = a.Require("work_records.read") == nil
	var captured time.Time
	if e = tx.QueryRow(ctx, "SELECT transaction_timestamp()").Scan(&captured); e != nil {
		return out, e
	}
	out.CapturedAt = domain.OperatingTime{Time: captured}
	redacted := make([]domain.OperatingInterval, len(out.Intervals))
	for n, i := range out.Intervals {
		redacted[n] = domain.RedactOperatingInterval(i, out.CanReadWork)
	}
	source := p.AppScope + ":" + p.CohortVersion
	sourceIdentity := operatingDigest(sourceWells)
	if p.AppScope == "cohort" {
		members, e := list[struct{ ID int64 }](ctx, tx, sqlBuilder.Select("well_id AS id").From("app_cohort_member").Where(sq.Eq{"version": p.CohortVersion}).OrderBy("well_id"))
		if e != nil {
			return out, e
		}
		sourceIdentity += "/" + operatingDigest(members)
	}
	fingerprint := operatingDigest(struct {
		Authority      domain.AuthorizationSnapshot
		Source         string
		SourceIdentity string
		Wells          []domain.OperatingWell
		Intervals      []domain.OperatingInterval
		SourceFields   domain.OperatingSourceSnapshot
	}{a, source, sourceIdentity, out.Wells, redacted, out.SourceFields})
	out.Guard = domain.OperatingGuard{Fingerprint: fingerprint, Authority: a, Wells: out.Wells, Query: q, Source: source, SessionHash: domain.OperatingSessionHash(ctx)}
	return out, tx.Commit(ctx)
}
func (r *Repository) RevalidateOperatingGuard(ctx context.Context, p domain.OperatingPolicy, g domain.OperatingGuard, permissions ...domain.Permission) error {
	if g.Source != p.AppScope+":"+p.CohortVersion {
		return domain.OperatingError(domain.Duplicate, "source_changed")
	}
	if g.Query.Mode == "history" {
		fresh, e := r.ReadOperatingHistory(ctx, p, g.Query.Selection.WellIDs[0], g.IntervalID, domain.OperatingHistoryRequest{PageSize: 1})
		if e != nil {
			return e
		}
		if fresh.Guard.Fingerprint != g.Fingerprint {
			return domain.OperatingError(domain.Invalid, "cursor_restart_required")
		}
		return nil
	}
	fresh, e := r.readOperatingSnapshot(ctx, p, g.Query, false, permissions...)
	if e != nil {
		return e
	}
	if fresh.Guard.Fingerprint != g.Fingerprint {
		return domain.OperatingError(domain.Duplicate, "report_changed")
	}
	return nil
}
func (r *Repository) ReadOperatingTimeline(ctx context.Context, p domain.OperatingPolicy, id domain.PassportID, request domain.OperatingTimelineRequest) (domain.OperatingTimelineSnapshot, error) {
	q := domain.OperatingQuery{Mode: "period", Timezone: "Europe/Moscow", From: &request.From, To: &request.To, Selection: domain.OperatingSelection{WellIDs: []domain.PassportID{id}, IncludeArchived: true}}
	snapshot, e := r.readOperatingSnapshot(ctx, p, q, true)
	out := domain.OperatingTimelineSnapshot{Snapshot: snapshot}
	if e != nil {
		return out, e
	}
	if len(snapshot.Wells) != 1 {
		return out, domain.OperatingError(domain.Missing, "not_found")
	}
	out.Well = snapshot.Wells[0]
	out.CurrentInterval, e = domain.OperatingCurrentAssertion(snapshot.CurrentIntervals, snapshot.CanReadWork)
	return out, e
}
func (r *Repository) ReadOperatingHistory(ctx context.Context, p domain.OperatingPolicy, well, id domain.PassportID, req domain.OperatingHistoryRequest) (domain.OperatingHistoryPage, error) {
	out := domain.OperatingHistoryPage{Items: []domain.OperatingEvent{}}
	if req.PageSize == 0 {
		req.PageSize = 50
	}
	if req.PageSize < 1 || req.PageSize > 200 {
		return out, domain.OperatingError(domain.Invalid, "validation_error")
	}
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	a, _, e := operatingAuthority(ctx, tx, "operating_reports.read")
	if e != nil {
		return out, e
	}
	wells, e := passportWells(ctx, tx, p, a, []domain.PassportID{well}, false)
	if e != nil {
		return out, e
	}
	intervals, e := operatingIntervalRows(ctx, tx, sqlBuilder.Select(operatingColumns).From("operating_interval").Where(sq.Eq{"well_id": int64(well), "id": int64(id)}))
	if e != nil {
		return out, e
	}
	if len(intervals) != 1 {
		return out, domain.OperatingError(domain.Missing, "not_found")
	}
	fingerprint := operatingDigest(struct {
		A        domain.AuthorizationSnapshot
		Well     domain.Well
		ID       domain.PassportID
		Revision domain.PassportRevision
	}{a, wells[0], id, intervals[0].Revision})
	out.Guard = domain.OperatingGuard{Fingerprint: fingerprint, Authority: a, Source: p.AppScope + ":" + p.CohortVersion, IntervalID: id, Query: domain.OperatingQuery{Mode: "history", Selection: domain.OperatingSelection{WellIDs: []domain.PassportID{well}}}}
	offset, e := domain.DecodeOperatingHistoryCursor(req.Cursor, fingerprint, intervals[0].Revision)
	if e != nil {
		return out, e
	}
	query := sqlBuilder.Select("id,well_id,interval_id,action,revision,timeline_revision,effective_at,recorded_at,actor,reason,before_payload,after_payload,request_id::text").From("operating_event").Where(sq.Eq{"well_id": int64(well), "interval_id": int64(id)}).OrderBy("revision DESC,id DESC").Limit(uint64(req.PageSize + 1)).Offset(uint64(offset))
	sql, args, e := build(query)
	if e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, sql, args...)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var ev domain.OperatingEvent
		var eventID, wellID, intervalID, revision, timeline int64
		var effective, recorded time.Time
		var actor, before, after []byte
		if e = rows.Scan(&eventID, &wellID, &intervalID, &ev.Action, &revision, &timeline, &effective, &recorded, &actor, &ev.Reason, &before, &after, &ev.RequestID); e != nil {
			return out, e
		}
		ev.ID = domain.PassportID(eventID)
		ev.WellID = domain.PassportID(wellID)
		ev.IntervalID = domain.PassportID(intervalID)
		ev.Revision = domain.PassportRevision(revision)
		ev.TimelineRevision = domain.PassportRevision(timeline)
		ev.EffectiveAt = domain.OperatingTime{Time: effective}
		ev.RecordedAt = domain.OperatingTime{Time: recorded}
		if e = json.Unmarshal(actor, &ev.Actor); e != nil {
			return out, e
		}
		if e = json.Unmarshal(before, &ev.Before); e != nil {
			return out, e
		}
		if e = json.Unmarshal(after, &ev.After); e != nil {
			return out, e
		}
		allowed := a.Require("work_records.read") == nil
		ev.After = domain.RedactOperatingInterval(ev.After, allowed)
		if ev.Before != nil {
			v := domain.RedactOperatingInterval(*ev.Before, allowed)
			ev.Before = &v
		}
		out.Items = append(out.Items, ev)
	}
	if e = rows.Err(); e != nil {
		return out, e
	}
	if len(out.Items) > req.PageSize {
		out.Items = out.Items[:req.PageSize]
		cursor := domain.EncodeOperatingHistoryCursor(fingerprint, offset+req.PageSize)
		out.NextCursor = &cursor
	}
	return out, tx.Commit(ctx)
}
