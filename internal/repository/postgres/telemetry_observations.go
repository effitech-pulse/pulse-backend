package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func deviationStoreError(e error) error {
	if e == nil {
		return nil
	}
	var ua *domain.UAError
	if errors.As(e, &ua) {
		return e
	}
	var de *domain.Error
	if errors.As(e, &de) {
		var op *domain.PassportError
		if errors.As(e, &op) {
			return domain.UAErrorf(de.Kind, op.Code)
		}
		if de.Kind == domain.Forbidden || de.Kind == domain.Unauthorized || de.Kind == domain.Missing {
			return domain.UAErrorf(de.Kind, "resource_unavailable")
		}
	}
	return uaStoreError(e)
}
func observationAccessTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, o domain.TelemetryObservation, permission domain.Permission, lockSource bool) error {
	var erased bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, o.AuthorID).Scan(&erased); e != nil {
		return e
	}
	if erased {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}

	if a.Require(permission, "telemetry.read", "integrations.read") != nil {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if _, e := passportWells(ctx, tx, deviationPolicy(s), a, []domain.PassportID{domain.PassportID(o.WellID)}, false); e != nil {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	var raw []byte
	// Read projections validate the current source snapshot without nesting locks
	// on other sources while a deviation assignment owns its primary source UPDATE.
	// Source/channel existence is data availability, not an independent user grant.
	sourceSQL := `SELECT config FROM telemetry_source WHERE id=$1`
	if lockSource {
		sourceSQL += ` FOR SHARE`
	}
	if e := tx.QueryRow(ctx, sourceSQL, o.SourceID).Scan(&raw); e != nil {
		if errors.Is(e, pgx.ErrNoRows) {
			return domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		return e
	}
	var source domain.TelemetrySource
	if e := json.Unmarshal(raw, &source); e != nil {
		return e
	}
	channels := []string{}
	for _, mapping := range source.Mappings {
		channels = append(channels, mapping.Parameter)
	}
	for _, channel := range o.Channels {
		if !slices.Contains(channels, channel) {
			return domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
	}
	var linked bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM telemetry_source_measurement WHERE source_id=$1 AND well_id=$2)`, o.SourceID, "pulse:"+strconv.FormatInt(o.WellID, 10)).Scan(&linked); e != nil {
		return e
	}
	if !linked {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	return nil
}

const observationColumns = "observation_id,well_id,source_id,channels,from_at,to_at,comment,author_id,recorded_at"

func scanObservation(row pgx.Row) (o domain.TelemetryObservation, e error) {
	e = row.Scan(&o.ID, &o.WellID, &o.SourceID, &o.Channels, &o.From, &o.To, &o.Comment, &o.AuthorID, &o.RecordedAt)
	return o, e
}
func (r *Repository) CreateTelemetryObservation(ctx context.Context, s domain.UAScope, in domain.TelemetryObservationCreate) (out domain.TelemetryObservation, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = deviationStoreError(err) }()
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	a, _, e := operatingAuthority(ctx, tx, "telemetry.observations.create")
	if e != nil {
		return out, e
	}
	out = domain.TelemetryObservation{WellID: in.WellID, SourceID: in.SourceID, Channels: in.Channels, From: in.From, To: in.To, Comment: in.Comment, AuthorID: a.AccountID}
	if e = observationAccessTx(ctx, tx, s, a, out, "telemetry.observations.create", true); e != nil {
		return out, e
	}
	if e = uaCommandLock(ctx, tx, a.AccountID, in.RequestID); e != nil {
		return out, e
	}
	fp := uaTaskFingerprint("observation_create", 0, in)
	var saved []byte
	var id int64
	e = tx.QueryRow(ctx, `SELECT observation_id,fingerprint FROM telemetry_observation WHERE author_id=$1 AND request_id=$2::uuid`, a.AccountID, in.RequestID).Scan(&id, &saved)
	if e == nil {
		if !bytes.Equal(saved, fp) {
			return out, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
		}
		out, e = scanObservation(tx.QueryRow(ctx, `SELECT `+observationColumns+` FROM telemetry_observation WHERE observation_id=$1 AND app_scope=$2 AND cohort_version=$3`, id, s.AppScope, s.CohortVersion))
		if e != nil {
			return out, e
		}
		return out, tx.Commit(ctx)
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	if in.From.Nanosecond()%1000 != 0 || in.To.Nanosecond()%1000 != 0 {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if e = observationNewSelectionTx(ctx, tx, out); e != nil {
		return out, e
	}
	out, e = scanObservation(tx.QueryRow(ctx, `INSERT INTO telemetry_observation(app_scope,cohort_version,well_id,source_id,channels,from_at,to_at,comment,author_id,request_id,fingerprint)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::uuid,$11)RETURNING `+observationColumns, s.AppScope, s.CohortVersion, in.WellID, in.SourceID, in.Channels, in.From, in.To, in.Comment, a.AccountID, in.RequestID, fp))
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func (r *Repository) ReadTelemetryObservations(ctx context.Context, s domain.UAScope, well, id int64, source string, export bool) (out domain.TelemetryObservationPage, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = deviationStoreError(err) }()
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	permission := domain.Permission("telemetry.observations.read")
	if export {
		permission = "telemetry.observations.export"
	}
	a, _, e := operatingAuthority(ctx, tx, permission)
	if e != nil {
		return out, e
	}
	q := sqlBuilder.Select(observationColumns).From("telemetry_observation").Where(sq.Eq{"app_scope": s.AppScope, "cohort_version": s.CohortVersion}).Where(sq.Expr("NOT EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=telemetry_observation.author_id)")).OrderBy("observation_id DESC").Limit(1001)
	if well > 0 {
		q = q.Where(sq.Eq{"well_id": well})
	}
	if id > 0 {
		q = q.Where(sq.Eq{"observation_id": id})
	}
	if source != "" {
		q = q.Where(sq.Eq{"source_id": source})
	}
	raw, args, e := build(q)
	if e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, raw, args...)
	if e != nil {
		return out, e
	}
	values := []domain.TelemetryObservation{}
	for rows.Next() {
		o, e := scanObservation(rows)
		if e != nil {
			rows.Close()
			return out, e
		}
		values = append(values, o)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	if len(values) > 1000 {
		return out, domain.UAErrorf(domain.Invalid, "observation_export_limit")
	}
	out.Items = []domain.TelemetryObservation{}
	for _, o := range values {
		if e = observationAccessTx(ctx, tx, s, a, o, permission, false); e != nil {
			return out, e
		}
		out.Items = append(out.Items, o)
	}
	if id > 0 && len(out.Items) == 0 {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	return out, tx.Commit(ctx)
}
func (r *Repository) deviationTaskObservationsTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, id int64) ([]domain.TelemetryObservation, error) {
	out := []domain.TelemetryObservation{}
	a, e := authorization(ctx, tx, *s.Principal.AccountID)
	if e != nil {
		return nil, e
	}
	if a.Require("telemetry.observations.read") != nil {
		return out, nil
	}
	rows, e := tx.Query(ctx, `SELECT `+observationColumns+` FROM telemetry_observation o JOIN ua_deviation_observation l USING(observation_id) WHERE l.task_id=$1 AND l.removed_revision IS NULL ORDER BY observation_id`, id)
	if e != nil {
		return nil, e
	}
	values := []domain.TelemetryObservation{}
	for rows.Next() {
		o, e := scanObservation(rows)
		if e != nil {
			rows.Close()
			return nil, e
		}
		values = append(values, o)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	for _, o := range values {
		if e = observationAccessTx(ctx, tx, s, a, o, "telemetry.observations.read", false); e == nil {
			out = append(out, o)
		} else {
			var ua *domain.UAError
			if !errors.As(e, &ua) {
				return nil, e
			}
		}
	}
	return out, nil
}
func (r *Repository) ApplyDeviationObservation(ctx context.Context, s domain.UAScope, id int64, in domain.DeviationObservationCommand) (out domain.UATaskCommandResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = deviationStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	ids, e := r.uaLockTaskParticipants(ctx, tx, s, id, nil)
	if e != nil {
		return out, e
	}
	v, e := r.uaTaskFrame(ctx, tx, s, ids, true)
	if e != nil {
		return out, e
	}
	if e = lockDeviationTaskCase(ctx, tx, id); e != nil {
		return out, e
	}
	task, e := r.uaLoadTask(ctx, tx, s, v.Authorization, id, true)
	if e != nil {
		return out, e
	}
	if task.DeviationContext == nil {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if !uaContainsID(ids, task.AssigneeID) {
		return out, domain.UAErrorf(domain.Duplicate, "revision_conflict")
	}
	actor := *s.Principal.AccountID
	if actor != task.AssigneeID || v.Authorization.Require(domain.UATasksSelf) != nil {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	observation, e := scanObservation(tx.QueryRow(ctx, `SELECT `+observationColumns+` FROM telemetry_observation WHERE observation_id=$1 AND app_scope=$2 AND cohort_version=$3`, in.ObservationID, s.AppScope, s.CohortVersion))
	if errors.Is(e, pgx.ErrNoRows) {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return out, e
	}
	if observation.WellID != int64(task.DeviationContext.WellID) {
		return out, domain.UAErrorf(domain.Invalid, "observation_well_mismatch")
	}
	if e = observationAccessTx(ctx, tx, s, v.Authorization, observation, "telemetry.observations.read", true); e != nil {
		return out, e
	}
	if e = uaCommandLock(ctx, tx, actor, in.RequestID); e != nil {
		return out, e
	}
	fp := uaTaskFingerprint("deviation_observation", id, in)
	receipt, replay, e := uaTaskReplay(ctx, tx, actor, in.RequestID, fp)
	if e != nil {
		return out, e
	}
	if replay {
		return domain.UATaskCommandResult{Receipt: receipt, Task: task, Replay: true}, tx.Commit(ctx)
	}
	if task.Status != "assigned" && task.Status != "in_progress" {
		return out, domain.UAErrorf(domain.Duplicate, "invalid_transition")
	}
	if task.Revision != in.ExpectedRevision {
		return out, domain.UAErrorf(domain.Duplicate, "revision_conflict")
	}
	revision := task.Revision + 1
	changed := false
	action := "link"
	if in.Action == "link_observation" {
		tag, e := tx.Exec(ctx, `INSERT INTO ua_deviation_observation(task_id,observation_id,created_revision)VALUES($1,$2,$3)ON CONFLICT(task_id,observation_id)WHERE removed_revision IS NULL DO NOTHING`, id, in.ObservationID, revision)
		if e != nil {
			return out, e
		}
		changed = tag.RowsAffected() > 0
	} else {
		action = "unlink"
		tag, e := tx.Exec(ctx, `UPDATE ua_deviation_observation SET removed_revision=$3 WHERE task_id=$1 AND observation_id=$2 AND removed_revision IS NULL`, id, in.ObservationID, revision)
		if e != nil {
			return out, e
		}
		changed = tag.RowsAffected() > 0
	}
	before := task
	if changed {
		if _, e = tx.Exec(ctx, `UPDATE ua_task SET revision=$2,updated_at=$3 WHERE task_id=$1`, id, revision, uaNow(s)); e != nil {
			return out, e
		}
		task, e = r.uaLoadTask(ctx, tx, s, v.Authorization, id, false)
		if e != nil {
			return out, e
		}
		if e = uaSaveTaskEvent(ctx, tx, actor, action, in.Reason, &before, task, uaNow(s)); e != nil {
			return out, e
		}
	}
	receipt, e = r.uaSaveTaskReceipt(ctx, tx, actor, in.RequestID, in.Action, task, changed, fp, uaNow(s))
	if e != nil {
		return out, e
	}
	return domain.UATaskCommandResult{Receipt: receipt, Task: task}, tx.Commit(ctx)
}

// Новая проверка не переинтерпретирует сохранённые snapshots и idempotent replay.
func observationNewSelectionTx(ctx context.Context, tx pgx.Tx, o domain.TelemetryObservation) error {
	query, args, e := build(sqlBuilder.Select("config").From("telemetry_source").Where(sq.Eq{"id": o.SourceID}))
	if e != nil {
		return e
	}
	var raw []byte
	if e := tx.QueryRow(ctx, query, args...).Scan(&raw); e != nil {
		return e
	}
	var source domain.TelemetrySource
	if e := json.Unmarshal(raw, &source); e != nil {
		return e
	}
	for _, key := range o.Channels {
		if !slices.ContainsFunc(source.Mappings, func(m domain.Mapping) bool { return m.Parameter == key && domain.TelemetryMeasurementMapping(m) }) {
			return domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
	}
	q := sqlBuilder.Select("count(DISTINCT v.key)").From("telemetry_source_measurement m").
		Join("LATERAL jsonb_each(m.values) v ON jsonb_typeof(v.value)='number'").
		Where(sq.Eq{"m.source_id": o.SourceID, "m.well_id": "pulse:" + strconv.FormatInt(o.WellID, 10), "v.key": o.Channels})
	query, args, e = build(q)
	if e != nil {
		return e
	}
	var count int
	if e := tx.QueryRow(ctx, query, args...).Scan(&count); e != nil {
		return e
	}
	if count != len(o.Channels) {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	return nil
}
