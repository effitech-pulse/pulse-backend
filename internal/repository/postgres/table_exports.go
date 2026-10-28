package postgres

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (r *Repository) ReadExportSnapshot(ctx context.Context, version string, run *int64) (out domain.TableExportSnapshot, err error) {
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	a, e := currentScopeAuthorization(ctx, tx, "wells.read")
	if e != nil {
		return out, e
	}
	q := sqlBuilder.Select(wellColumns).From("well").Where(visibleWellPredicate(a, ""))
	if version != "" {
		q = q.Where(sq.Expr("id IN (?)", sqlBuilder.Select("well_id").From("app_cohort_member").Where(sq.Eq{"version": version})))
	}
	out.Wells, e = list[domain.Well](ctx, tx, q.OrderBy("id"))
	if e != nil {
		return out, e
	}
	out.NGDUs, e = list[domain.Reference](ctx, tx, sqlBuilder.Select("id,name").From("ngdu").OrderBy("id"))
	if e != nil {
		return out, e
	}
	out.Departments, e = list[domain.Reference](ctx, tx, sqlBuilder.Select("id,name").From("department").OrderBy("id"))
	if e != nil {
		return out, e
	}
	if e = tx.QueryRow(ctx, "SELECT transaction_timestamp()").Scan(&out.CapturedAt); e != nil {
		return out, e
	}
	if version == "" {
		out.Alerts, e = list[domain.Alert](ctx, tx, sqlBuilder.Select("id,unitek_id,status").From("ml_alert").Where(sq.Expr("run_id = (?)", latestCompletedRun())))
		if e != nil {
			return out, e
		}
	}
	if version != "" && run != nil {
		if e = a.Require("risks.read"); e != nil {
			return out, e
		}
		latest, e := one[struct {
			ID int64 `json:"id"`
		}](ctx, tx, sqlBuilder.Select("run_id AS id").From("ml_run_snapshot").Where(sq.Eq{"cohort_version": version}).OrderBy("run_id DESC").Limit(1))
		if e != nil {
			return out, e
		}
		out.LatestRunID = &latest.ID
		if *run != latest.ID {
			if e = a.Require("cohort.runs.read"); e != nil {
				return out, e
			}
		}
		raw, e := one[struct {
			Snapshot json.RawMessage `json:"snapshot"`
		}](ctx, tx, sqlBuilder.Select("snapshot").From("ml_run_snapshot").Where(sq.Eq{"run_id": *run, "cohort_version": version}))
		if e != nil {
			return out, e
		}
		var snapshot domain.CohortSnapshot
		if e = json.Unmarshal(raw.Snapshot, &snapshot); e != nil {
			return out, e
		}
		alerts, e := list[domain.CohortAlert](ctx, tx, sqlBuilder.Select("app_well_id,id,status").From("ml_alert").Where(sq.Eq{"run_id": *run}).Where(sq.NotEq{"app_well_id": nil}))
		if e != nil {
			return out, e
		}
		statuses := map[int64]domain.CohortAlert{}
		for _, v := range alerts {
			statuses[v.AppWellID] = v
		}
		visible := map[int64]bool{}
		for _, w := range out.Wells {
			visible[w.ID] = true
		}
		filtered := []domain.CohortOutcome{}
		for _, v := range snapshot.Outcomes {
			if !visible[v.AppWellID] {
				continue
			}
			if status, ok := statuses[v.AppWellID]; ok {
				v.AlertID = &status.ID
				v.AlertStatus = &status.Status
			}
			filtered = append(filtered, v)
		}
		snapshot.Outcomes = filtered
		snapshot.Execution = nil
		snapshot.ManifestSHA256 = ""
		snapshot.Recount()
		out.Snapshot = &snapshot
	}
	return out, tx.Commit(ctx)
}

// ExportTelemetry читает полный разрешённый период с одним sentinel, сохраняя валидные нули.
func (r *Repository) ExportTelemetry(ctx context.Context, expected domain.Well, start, end time.Time, query domain.TableQuery, channels []string, remote []domain.Measurement, limit int) (out domain.TelemetryResult, err error) {
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	w, e := requireScopedWellTx(ctx, tx, "telemetry.read", expected.ID)
	if e != nil {
		return out, e
	}
	if w.Revision != expected.Revision || (w.UnitekID == nil) != (expected.UnitekID == nil) || w.UnitekID != nil && *w.UnitekID != *expected.UnitekID {
		return out, domain.NewError(domain.Duplicate, "table_export_source_changed")
	}
	ids := []string{"pulse:" + strconv.FormatInt(expected.ID, 10)}
	if w.UnitekID != nil {
		ids = append(ids, strconv.FormatInt(*w.UnitekID, 10))
	}
	// Both source layers are merged before filtering. A nonmatching Pulse row still shadows remote data.
	if remote == nil {
		remote = []domain.Measurement{}
	}
	raw, e := json.Marshal(remote)
	if e != nil {
		return out, e
	}
	if len(raw) > domain.MaxTableExportPayload {
		return out, &domain.ExportLimitError{Reason: "bytes"}
	}
	local := sqlBuilder.Select("well_id,measured_at,values,quality").Column(sq.Expr("CASE WHEN well_id=? THEN 2 ELSE 1 END AS export_priority", ids[0])).From("telemetry_measurement").Where(sq.Eq{"well_id": ids}).Where(sq.GtOrEq{"measured_at": start}).Where(sq.LtOrEq{"measured_at": end})
	remoteRows := sqlBuilder.Select("remote.well_id,remote.timestamp AS measured_at,remote.values,COALESCE(remote.quality,'') AS quality,0 AS export_priority").FromSelect(sqlBuilder.Select().Column(sq.Expr("?::jsonb AS payload", raw)), "input").CrossJoin(`LATERAL jsonb_to_recordset(input.payload) AS remote(well_id text,"timestamp" timestamptz,"values" jsonb,quality text)`).Where(sq.GtOrEq{"remote.timestamp": start}).Where(sq.LtOrEq{"remote.timestamp": end}).PlaceholderFormat(sq.Question)
	combined := local.SuffixExpr(sq.Expr("UNION ALL (?)", remoteRows))
	base := sqlBuilder.Select("DISTINCT ON (measured_at) well_id,measured_at,values,quality").FromSelect(combined, "merged").OrderBy("measured_at", "export_priority DESC")

	missing := sq.Or{}
	for _, channel := range channels {
		if channel == "R_izol" {
			missing = append(missing, sq.Expr("NULLIF(values->>?,'9999') IS NULL", channel))
		} else {
			missing = append(missing, sq.Expr("values->>? IS NULL", channel))
		}
	}
	projection := sqlBuilder.Select("well_id", "measured_at AS timestamp", "values").Column(sq.Expr("CASE WHEN ? THEN 'missing' ELSE COALESCE(NULLIF(quality,''),'unknown') END AS quality", missing)).FromSelect(base, "captured")
	projection = sqlBuilder.Select("well_id,timestamp,values,quality").FromSelect(projection, "report")
	rows, e := tableRows[domain.Measurement](ctx, tx, projection, "telemetry", domain.TableRequest{Query: query, PageSize: limit})
	if e != nil {
		return out, e
	}
	out.Points = rows.Items
	out.Truncated = rows.HasMore

	return out, tx.Commit(ctx)
}

func (r *Repository) ExportCalculationRuns(ctx context.Context, version string, query domain.TableQuery, limit int) (out domain.TableRows[domain.MLRun], err error) {
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	permission := domain.Permission("runs.read")
	if version != "" {
		permission = "cohort.runs.read"
	}
	a, e := currentScopeAuthorization(ctx, tx, permission)
	if e != nil {
		return out, e
	}
	if e = a.Require("runs.export"); e != nil {
		return out, e
	}
	if version == "" && !a.FullApplicationScope() {
		return out, domain.NewError(domain.Forbidden, "Требуется полная область приложения")
	}
	q := sqlBuilder.Select("r.id,r.started_at AT TIME ZONE current_setting('TimeZone') AS started_at,r.finished_at AT TIME ZONE current_setting('TimeZone') AS finished_at,r.status,r.trigger,r.profile,r.cohort_version,s.snapshot_id,s.provenance_status,r.enqueued_at,r.execution_started_at,r.failure_reason_code," + runStateSQL).From("ml_run r").LeftJoin("ml_run_snapshot s ON s.run_id=r.id").Column("CASE WHEN r.status='queued' THEN NULL ELSE r.execution_started_at END AS export_started_at").Column("CASE WHEN r.execution_started_at IS NULL OR r.status='queued' THEN NULL ELSE GREATEST(0,floor(extract(epoch FROM (COALESCE(r.finished_at AT TIME ZONE current_setting('TimeZone'),transaction_timestamp())-r.execution_started_at)))) END AS duration")
	if version != "" {
		q = q.Where(sq.Eq{"r.profile": "cohort", "r.cohort_version": version})
		// The same snapshot counts only outcomes whose current wells remain visible.
		countBase := " FROM jsonb_array_elements(COALESCE(s.snapshot->'outcomes','[]'::jsonb)) o JOIN well export_w ON export_w.id=(o->>'app_well_id')::bigint WHERE "
		q = q.Column(sq.Expr("CASE WHEN s.run_id IS NULL THEN NULL ELSE (SELECT count(*)"+countBase+"? AND o->>'status'='scored') END AS wells_scored", visibleWellPredicate(a, "export_w")))
		q = q.Column(sq.Expr("CASE WHEN s.run_id IS NULL THEN NULL ELSE (SELECT count(*)"+countBase+"? AND o->'result'->>'verdict' IN ('alert','watch')) END AS alerts_count", visibleWellPredicate(a, "export_w")))
		visible, e := list[struct {
			ID int64 `json:"id"`
		}](ctx, tx, sqlBuilder.Select("id").From("well").Where(visibleWellPredicate(a, "")).Where(sq.Expr("id IN (?)", sqlBuilder.Select("well_id").From("app_cohort_member").Where(sq.Eq{"version": version}))).Limit(1))
		if e != nil {
			return out, e
		}
		if len(visible) == 0 {
			return out, tx.Commit(ctx)
		}
	} else {
		q = q.Columns("r.wells_scored", "r.alerts_count")
	}
	projection := sqlBuilder.Select("captured.*").Column("CASE state WHEN 'queued' THEN 'Ожидает запуска' WHEN 'running' THEN 'Обрабатываются данные' WHEN 'failed' THEN 'Не удалось выполнить расчёт' WHEN 'success' THEN COALESCE(wells_scored::text,'—') || ' скважин с оценкой · ' || COALESCE(alerts_count::text,'—') || ' тревог' ELSE 'Состояние недоступно' END AS result").FromSelect(q, "captured")
	projection = sqlBuilder.Select("*").FromSelect(projection, "report")
	out, e = tableRows[domain.MLRun](ctx, tx, projection, "calculation-runs", domain.TableRequest{Query: query, PageSize: limit})
	if e != nil {
		return out, e
	}

	return out, tx.Commit(ctx)
}

// ValidateFileJobExport повторяет private actor/pilot/manifest fence без чтения payload.
func (r *Repository) ValidateFileJobExport(ctx context.Context, well int64) error {
	actor, e := fileJobSession(ctx)
	if e != nil {
		return e
	}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	ok, e := r.authorizeFileJobTx(ctx, tx, actor, well, nil, "filechecks.read", false)
	if e != nil {
		return e
	}
	if !ok {
		return missingFileJob()
	}
	return tx.Commit(ctx)
}

func (r *Repository) ValidateExportWells(ctx context.Context, ids []int64, version string) error {
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	a, e := currentScopeAuthorization(ctx, tx, "wells.read")
	if e != nil {
		return e
	}
	q := sqlBuilder.Select("id").From("well").Where(sq.Eq{"id": ids}).Where(visibleWellPredicate(a, ""))
	if version != "" {
		q = q.Where(sq.Expr("id IN (?)", sqlBuilder.Select("well_id").From("app_cohort_member").Where(sq.Eq{"version": version})))
	}
	rows, e := list[struct {
		ID int64 `json:"id"`
	}](ctx, tx, q)
	if e != nil {
		return e
	}
	if len(rows) != len(ids) {
		return domain.NewError(domain.Duplicate, "table_export_source_changed")
	}
	return tx.Commit(ctx)
}
func (r *Repository) ValidateExportPeople(ctx context.Context, actor int64, ids []int64) error {
	return r.withPeople(ctx, actor, func(conn db, a domain.AuthorizationSnapshot) error {
		rows, e := list[struct {
			ID int64 `json:"id"`
		}](ctx, conn, sqlBuilder.Select("u.id").From("auth_user u").Where(sq.Eq{"u.id": ids}).Where(peopleVisiblePredicate(a, "u")))
		if e != nil {
			return e
		}
		if len(rows) != len(ids) {
			return domain.NewError(domain.Duplicate, "table_export_source_changed")
		}
		return nil
	})
}
