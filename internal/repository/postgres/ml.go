package postgres

import (
	"context"
	"errors"
	"log/slog"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

const runLock int64 = 74019321

// lease владеет выделенным соединением до освобождения advisory lock.
type lease struct {
	conn       *pgxpool.Conn
	repository *Repository
}

func (l *lease) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := execute(ctx, l.conn, sq.Expr("SELECT pg_advisory_unlock(?)", runLock)); err != nil {
		slog.ErrorContext(ctx, "unlock failed", "error_code", "operation_failed")
		raw := l.conn.Hijack()
		_ = raw.Close(ctx)
		return
	}
	l.conn.Release()
}

func (r *Repository) Reserve(ctx context.Context) (service.RunLease, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Release()
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	if err = cohortGate(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		conn.Release()
		var de *domain.Error
		if errors.As(err, &de) && de.Kind == domain.Limited {
			return nil, false, nil
		}
		return nil, false, err
	}
	active, err := activeCohort(ctx, tx)
	if err != nil {
		_ = tx.Rollback(ctx)
		conn.Release()
		return nil, false, err
	}
	if active {
		_ = tx.Rollback(ctx)
		conn.Release()
		return nil, false, nil
	}
	var acquired bool
	if err = tx.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", runLock).Scan(&acquired); err != nil {
		_ = tx.Rollback(ctx)
		conn.Release()
		return nil, false, err
	}
	if !acquired {
		_ = tx.Rollback(ctx)
		conn.Release()
		return nil, false, nil
	}
	if err = tx.Commit(ctx); err != nil {
		(&lease{conn: conn}).Close()
		return nil, false, err
	}

	return &lease{conn: conn, repository: r}, true, nil
}

func (r *Repository) Running(ctx context.Context) (bool, error) {
	held, acquired, err := r.Reserve(ctx)
	if err != nil {
		return false, err
	}
	if acquired {
		held.Close()
	}
	return !acquired, nil
}

func (l *lease) Begin(ctx context.Context, trigger string) (int64, error) {
	return l.begin(ctx, trigger, "research", nil)
}
func (l *lease) BeginCohort(ctx context.Context, trigger, version string) (int64, error) {
	if version == "" {
		return 0, domain.NewError(domain.Invalid, "Нужна версия когорты")
	}
	return l.begin(ctx, trigger, "cohort", &version)
}
func (l *lease) begin(ctx context.Context, trigger, profile string, version *string) (int64, error) {
	return l.insertRun(ctx, trigger, profile, version, false)
}
func (l *lease) Enqueue(ctx context.Context, trigger, profile, version string) (int64, error) {
	var v *string
	if profile == "cohort" {
		if version == "" {
			return 0, domain.NewError(domain.Invalid, "Нужна версия когорты")
		}
		v = &version
	} else if profile != "research" {
		return 0, domain.NewError(domain.Invalid, "invalid_run_profile")
	}
	return l.insertRun(ctx, trigger, profile, v, true)
}
func (l *lease) insertRun(ctx context.Context, trigger, profile string, version *string, queued bool) (int64, error) {
	return l.insertRunWithReceipt(ctx, trigger, profile, version, queued, nil)
}
func (l *lease) insertRunWithReceipt(ctx context.Context, trigger, profile string, version *string, queued bool, receipt runAdmissionReceiptHook) (int64, error) {
	tx, err := l.conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	kind, snapshot, err := beginExecutionTx(ctx, tx, "runs.start", domain.ExecutionSystemML)
	if err != nil {
		return 0, err
	}
	current, err := executionAuthorityTx(ctx, tx, kind, snapshot, "runs.start", domain.ExecutionSystemML)
	if err != nil {
		return 0, err
	}
	if !current.FullApplicationScope() {
		return 0, domain.NewError(domain.Forbidden, "access_revoked")
	}
	if receipt != nil {
		id, found, e := receipt.Existing(ctx, tx)
		if e != nil {
			return 0, e
		}
		if found {
			return id, tx.Commit(ctx)
		}
	}
	if err = interruptRunsTx(ctx, tx); err != nil {
		return 0, err
	}
	status := "running"
	var started any = sq.Expr("clock_timestamp()")
	if queued {
		status = "queued"
		started = nil
	}
	insert := sqlBuilder.Insert("ml_run").Columns("status", "trigger", "started_at", "profile", "cohort_version", "execution_actor", "actor_authorization", "enqueued_at", "execution_started_at").Values(status, trigger, sq.Expr("now()"), profile, version, kind, snapshot, sq.Expr("clock_timestamp()"), started).Suffix("RETURNING id")
	query, args, err := build(insert)
	if err != nil {
		return 0, err
	}
	var id int64
	if err = tx.QueryRow(ctx, query, args...).Scan(&id); err != nil {
		return 0, err
	}
	if receipt != nil {
		if err = receipt.Record(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit(ctx)
}

func latestCompletedRun() sq.SelectBuilder {
	return sqlBuilder.Select("id").From("ml_run").Where(sq.Eq{"status": "done"}).
		OrderBy("id DESC").Limit(1)
}

func (l *lease) Persist(ctx context.Context, id int64, snapshot domain.Snapshot) error {
	tx, err := l.conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	a, err := runAuthorityTx(ctx, tx, id)
	if err != nil {
		return err
	}
	frame, err := one[struct {
		Kind    domain.ExecutionActorKind `json:"execution_actor"`
		Profile string                    `json:"profile"`
	}](ctx, tx, sqlBuilder.Select("execution_actor", "profile").From("ml_run").Where(sq.Eq{"id": id}))
	if err != nil {
		return err
	}
	var terminal string
	if err = tx.QueryRow(ctx, "SELECT status FROM ml_run WHERE id=$1 FOR UPDATE", id).Scan(&terminal); err != nil {
		return err
	}
	if terminal != "running" {
		return domain.NewError(domain.Duplicate, "Прогон уже завершён")
	}
	allowUnbound := frame.Profile == "research" && l.repository.legacyResearchUnboundAllowed(ctx, frame.Kind, a, "runs.start")
	externalIDs := []int64{}
	for _, risk := range snapshot.Wells {
		if risk.UnitekID != nil {
			externalIDs = append(externalIDs, *risk.UnitekID)
		} else if !allowUnbound {
			return domain.NewError(domain.Missing, "well_missing")
		}
	}
	wells, e := list[domain.Well](ctx, tx, sqlBuilder.Select(wellColumns).From("well").Where(sq.Eq{"unitek_id": externalIDs}).OrderBy("id").Suffix("FOR SHARE"))
	if e != nil {
		return e
	}
	mapped := map[int64]domain.Well{}
	for _, w := range wells {
		mapped[*w.UnitekID] = w
	}
	seen := map[int64]bool{}
	for _, risk := range snapshot.Wells {
		if risk.UnitekID == nil {
			continue
		}
		w, exists := mapped[*risk.UnitekID]
		if !exists {
			if allowUnbound {
				continue
			}
			return domain.NewError(domain.Missing, "well_missing")
		}
		if seen[w.ID] {
			return domain.NewError(domain.Duplicate, "duplicate mapped well")
		}
		seen[w.ID] = true
		if !a.AllowsWell(w) || !w.Active || w.ArchivedAt != nil {
			return domain.NewError(domain.Forbidden, "access_revoked")
		}
	}
	activation, err := notificationActivationTx(ctx, tx)
	if err != nil {
		return err
	}
	previousRun := latestCompletedRun().Where(sq.NotEq{"id": id})
	alerts := 0
	for _, w := range snapshot.Wells {
		if !w.Alert {
			continue
		}
		appWell := sqlBuilder.Select("id").From("well").Where("unitek_id = ?", w.UnitekID)
		previousStatus := sqlBuilder.Select("status").From("ml_alert").
			Where("unitek_id = ?", w.UnitekID).Where(sq.NotEq{"status": "new"}).
			Where(sq.Expr("run_id = (?)", previousRun)).Limit(1)
		insert := sqlBuilder.Insert("ml_alert").
			Columns("run_id", "ml_well_id", "unitek_id", "app_well_id", "oilfield", "risk", "window_end", "status").
			Values(id, w.WellID, w.UnitekID, sq.Expr("(?)", appWell), w.Oilfield, w.Risk,
				sq.Expr("?::timestamp", w.WindowEnd), sq.Expr("COALESCE((?), ?)", previousStatus, "new"))
		q, args, e := build(insert.Suffix("RETURNING id"))
		if e != nil {
			return e
		}
		var alertID int64
		if err = tx.QueryRow(ctx, q, args...).Scan(&alertID); err != nil {
			return err
		}
		if err = appendAlertNotificationTx(ctx, tx, activation, alertID); err != nil {
			return err
		}
		alerts++
	}
	finish := sqlBuilder.Update("ml_run").
		Set("status", "done").Set("finished_at", sq.Expr("now()")).
		Set("wells_scored", len(snapshot.Wells)).Set("alerts_count", alerts).
		Set("drift_verdict", snapshot.DriftVerdict).Set("drift_psi_max", snapshot.DriftPsiMax).
		Set("drift_top", snapshot.DriftTop).Where(sq.Eq{"id": id, "status": "running"})
	tag, err := execute(ctx, tx, finish)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.NewError(domain.Duplicate, "Прогон уже завершён")
	}
	return tx.Commit(ctx)
}

func (l *lease) Fail(ctx context.Context, id int64, message string) error {
	query := sqlBuilder.Update("ml_run").Set("status", "error").Set("finished_at", sq.Expr("now()")).
		Set("error", "Расчёт завершился ошибкой").Set("failure_reason_code", safeRunFailure(message)).Where(sq.Eq{"id": id, "status": []string{"queued", "running"}}).Where("NOT EXISTS (SELECT 1 FROM cohort_job WHERE cohort_job.run_id=ml_run.id)")
	_, err := execute(ctx, l.conn, query)
	return err
}

func (r *Repository) MLRuns(ctx context.Context, count int) ([]domain.MLRun, error) {
	query := sqlBuilder.Select("id,started_at AT TIME ZONE current_setting('TimeZone') AS started_at,finished_at AT TIME ZONE current_setting('TimeZone') AS finished_at,status,trigger,profile,cohort_version,wells_scored,alerts_count,error,drift_verdict,drift_psi_max,drift_top,enqueued_at,execution_started_at,failure_reason_code," + runStateSQL).
		From("ml_run").OrderBy("id DESC").Limit(uint64(count))
	rows, err := list[domain.MLRun](ctx, r.pool, query)
	for i := range rows {
		unknown := "historical_unknown"
		rows[i].ProvenanceStatus = &unknown
		if rows[i].Status == "error" {
			safe := "Расчёт завершился ошибкой"
			code := "run_failed"
			if rows[i].FailureReasonCode != nil {
				code = safeRunFailure(*rows[i].FailureReasonCode)
			}
			rows[i].Error = &safe
			rows[i].FailureReasonCode = &code
		}
	}
	return rows, err
}

func (r *Repository) LatestAlerts(ctx context.Context) ([]domain.Alert, error) {
	query := sqlBuilder.Select("id,unitek_id,status").From("ml_alert").
		Where(sq.Expr("run_id = (?)", latestCompletedRun()))
	return list[domain.Alert](ctx, r.pool, query)
}

func (r *Repository) UpdateAlert(ctx context.Context, id int64, status string) (domain.Alert, error) {
	{
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			return domain.Alert{}, err
		}
		defer tx.Rollback(ctx)
		a, err := currentScopeAuthorization(ctx, tx, "alerts.review")
		if err != nil {
			return domain.Alert{}, err
		}
		target, err := one[struct {
			WellID *int64 `json:"app_well_id"`
		}](ctx, tx, sqlBuilder.Select("app_well_id").From("ml_alert").Where(sq.Eq{"id": id}).Suffix("FOR UPDATE"))
		if err != nil {
			return domain.Alert{}, err
		}
		if target.WellID == nil {
			return domain.Alert{}, domain.NewError(domain.Missing, "Результат не найден")
		}
		w, err := one[domain.Well](ctx, tx, sqlBuilder.Select(wellColumns).From("well").Where(sq.Eq{"id": *target.WellID}).Suffix("FOR SHARE"))
		if err != nil {
			return domain.Alert{}, err
		}
		if !a.AllowsWell(w) {
			return domain.Alert{}, domain.NewError(domain.Missing, "Результат не найден")
		}
		out, err := mutate[domain.Alert](ctx, tx, sqlBuilder.Update("ml_alert").Set("status", status).Set("updated_at", sq.Expr("now()")).Where(sq.Eq{"id": id}).Suffix("RETURNING id,unitek_id,status"))
		if err != nil {
			return out, err
		}
		return out, tx.Commit(ctx)
	}

}

func (r *Repository) ModelState(ctx context.Context) (domain.ModelState, error) {
	reviewed := sqlBuilder.Select("count(*)").From("ml_alert").Where("run_id = ml_run.id").
		Where(sq.Eq{"status": []string{"confirmed", "false_positive"}})
	falseAlerts := sqlBuilder.Select("count(*)").From("ml_alert").Where("run_id = ml_run.id").
		Where(sq.Eq{"status": "false_positive"})
	query := sqlBuilder.Select("drift_verdict", "drift_psi_max").
		Column(sq.Expr("(?) AS alerts_reviewed", reviewed)).
		Column(sq.Expr("(?) AS alerts_false", falseAlerts)).
		From("ml_run").Where(sq.Eq{"status": "done"}).OrderBy("started_at DESC").Limit(1)
	rows, err := list[domain.ModelState](ctx, r.pool, query)
	if err != nil {
		return domain.ModelState{}, err
	}
	if len(rows) == 0 {
		return domain.ModelState{}, nil
	}
	return rows[0], nil
}
