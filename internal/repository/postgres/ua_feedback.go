package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// User→UA exclusive serializer is shared by feedback admission, rate and receipt writes.
// It is acquired before authority's shared UA lock, avoiding a shared-lock upgrade cycle.
func uaFeedbackSerializeTx(ctx context.Context, tx pgx.Tx, s domain.UAScope) error {
	if s.Principal.AccountID == nil {
		return domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if e := uaLockUsers(ctx, tx, []int64{*s.Principal.AccountID}); e != nil {
		return e
	}
	var id bool
	return tx.QueryRow(ctx, `SELECT id FROM ua_activation WHERE id FOR UPDATE`).Scan(&id)
}
func (r *Repository) SubmitUAFeedback(ctx context.Context, s domain.UAScope, in domain.UAFeedbackInput) (out domain.UAFeedbackReceipt, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL jit=off`); e != nil {
		return out, e
	}
	if e = uaFeedbackSerializeTx(ctx, tx, s); e != nil {
		return out, e
	}
	state, e := r.uaAuthorityTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	if state.Authorization.Require(domain.UAFeedbackSubmit) != nil {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if !state.Activation.Feedback || !state.Activation.PolicyApproved || state.Activation.PolicyVersion != s.PolicyVersion || state.Activation.CatalogVersion != domain.UACatalogVersion {
		return out, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	cohort, e := uaFixedProductCohortTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	raw, e := json.Marshal(in)
	if e != nil {
		return out, e
	}
	fingerprint := sha256.Sum256(raw)
	var saved []byte
	var at time.Time
	var app, version, originalCohort string
	e = tx.QueryRow(ctx, `SELECT feedback_id,recorded_at,fingerprint,app_scope,cohort_version,cohort_id FROM ua_feedback WHERE actor_id=$1 AND request_id=$2::uuid`, *s.Principal.AccountID, in.RequestID).Scan(&out.FeedbackID, &at, &saved, &app, &version, &originalCohort)
	if e == nil {
		if app != s.AppScope || version != s.CohortVersion || cohort != originalCohort || !bytes.Equal(saved, fingerprint[:]) {
			return out, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
		}
		if at.Before(uaNow(s).AddDate(0, 0, -180)) {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		out.RecordedAt = domain.UATimestamp(at)
		out.Replay = true
		return out, tx.Commit(ctx)
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	// New insert admission includes nonenrolled feedback authors; authorised replay was resolved above.
	universe, e := uaProductUniverseTx(ctx, tx, s, cohort)
	if e != nil {
		return out, e
	}
	if !slices.Contains(universe, *s.Principal.AccountID) && len(universe) >= domain.UAProductMaxSubjects {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	now := uaNow(s)
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var count int
	if e = tx.QueryRow(ctx, `SELECT count(*)FROM ua_feedback WHERE actor_id=$1 AND recorded_at>=$2 AND recorded_at<$3`, *s.Principal.AccountID, day, day.AddDate(0, 0, 1)).Scan(&count); e != nil {
		return out, e
	}
	if count >= 10 {
		return out, domain.UAErrorf(domain.Limited, "quota_exceeded")
	}
	var display *string
	if in.AllowContact {
		var name string
		if e = tx.QueryRow(ctx, `SELECT name FROM auth_user WHERE id=$1`, *s.Principal.AccountID).Scan(&name); e != nil {
			return out, e
		}
		display = &name
	} else {
		in.ContactText = nil
	}
	e = tx.QueryRow(ctx, `INSERT INTO ua_feedback(actor_id,request_id,category,feature,description,contact_text,display_name,recorded_at,fingerprint,cohort_id,app_scope,cohort_version)VALUES($1,$2::uuid,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)RETURNING feedback_id`, *s.Principal.AccountID, in.RequestID, in.Category, in.Feature, in.Description, in.ContactText, display, now, fingerprint[:], cohort, s.AppScope, s.CohortVersion).Scan(&out.FeedbackID)
	if e != nil {
		return out, e
	}
	out.RecordedAt = domain.UATimestamp(now)
	return out, tx.Commit(ctx)
}
func (r *Repository) ListUAFeedback(ctx context.Context, s domain.UAScope, q domain.UAFeedbackQuery) (out domain.UAFeedbackPage, err error) {
	out.Items = []domain.UAFeedback{}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	if q.Limit < 1 || q.Limit > 100 {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL statement_timeout='3s';SET LOCAL lock_timeout='1s';SET LOCAL jit=off`); e != nil {
		return out, e
	}
	state, e := r.uaProductFrameTx(ctx, tx, s, true)
	if e != nil {
		return out, e
	}
	cohort, e := uaFixedProductCohortTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	if q.BoundCohort != "" && q.BoundCohort != cohort {
		return out, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
	}
	rows, e := tx.Query(ctx, `SELECT feedback_id,category,feature,description,recorded_at,display_name,contact_text,state FROM ua_feedback f WHERE cohort_id=$1 AND app_scope=$2 AND cohort_version=$3 AND recorded_at>=$4 AND recorded_at<=$5 AND actor_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure x WHERE x.subject_id=f.actor_id)AND($6::bigint=0 OR (recorded_at,feedback_id)<($7::timestamptz,$6::bigint))ORDER BY recorded_at DESC,feedback_id DESC LIMIT $8`, cohort, s.AppScope, s.CohortVersion, uaNow(s).AddDate(0, 0, -180), uaNow(s), q.AfterID, q.AfterAt, q.Limit+1)
	if e != nil {
		return out, e
	}
	var dates []time.Time
	for rows.Next() {
		var v domain.UAFeedback
		var at time.Time
		var name, contact *string
		if e = rows.Scan(&v.FeedbackID, &v.Category, &v.Feature, &v.Description, &at, &name, &contact, &v.State); e != nil {
			rows.Close()
			return out, e
		}
		v.RecordedAt = domain.UATimestamp(at)
		if name != nil && contact != nil && v.State == "open" {
			v.Contact = &domain.UAFeedbackContact{DisplayName: *name, ContactText: *contact}
		}
		out.Items = append(out.Items, v)
		dates = append(dates, at)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	if len(out.Items) > q.Limit {
		out.Items = out.Items[:q.Limit]
		out.AfterID = out.Items[len(out.Items)-1].FeedbackID
		out.AfterAt = dates[q.Limit-1]
	}
	out.Generation = state.Activation.Generation
	out.CohortID = cohort
	return out, tx.Commit(ctx)
}
func (r *Repository) CloseUAFeedback(ctx context.Context, s domain.UAScope, id int64, in domain.UAFeedbackCloseInput) (out domain.UAFeedbackCloseReceipt, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL jit=off`); e != nil {
		return out, e
	}
	if e = uaFeedbackSerializeTx(ctx, tx, s); e != nil {
		return out, e
	}
	if _, e = r.uaProductFrameTx(ctx, tx, s, false); e != nil {
		return out, e
	}
	cohort, e := uaFixedProductCohortTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	var closed *time.Time
	var state string
	e = tx.QueryRow(ctx, `SELECT state,closed_at FROM ua_feedback f WHERE feedback_id=$1 AND cohort_id=$2 AND app_scope=$3 AND cohort_version=$4 AND recorded_at>=$5 AND recorded_at<=$6 AND actor_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure x WHERE x.subject_id=f.actor_id)FOR UPDATE`, id, cohort, s.AppScope, s.CohortVersion, uaNow(s).AddDate(0, 0, -180), uaNow(s)).Scan(&state, &closed)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return out, e
	}
	var previousID int64
	var previousAt time.Time
	e = tx.QueryRow(ctx, `SELECT feedback_id,closed_at FROM ua_feedback_close WHERE actor_id=$1 AND request_id=$2::uuid`, *s.Principal.AccountID, in.RequestID).Scan(&previousID, &previousAt)
	if e == nil {
		if previousID != id {
			return out, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
		}
		return domain.UAFeedbackCloseReceipt{FeedbackID: id, State: "closed", ClosedAt: domain.UATimestamp(previousAt)}, tx.Commit(ctx)
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	if state == "closed" {
		if closed == nil {
			return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
		}
		return domain.UAFeedbackCloseReceipt{FeedbackID: id, State: "closed", ClosedAt: domain.UATimestamp(*closed)}, tx.Commit(ctx)
	}
	if state == "open" {
		now := uaNow(s)
		closed = &now
		if _, e = tx.Exec(ctx, `UPDATE ua_feedback SET state='closed',contact_text=NULL,display_name=NULL,closed_at=$2 WHERE feedback_id=$1`, id, now); e != nil {
			return out, e
		}
	}
	if closed == nil {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_feedback_close(actor_id,request_id,feedback_id,closed_at)VALUES($1,$2::uuid,$3,$4)`, *s.Principal.AccountID, in.RequestID, id, *closed); e != nil {
		return out, e
	}
	out = domain.UAFeedbackCloseReceipt{FeedbackID: id, State: "closed", ClosedAt: domain.UATimestamp(*closed)}
	return out, tx.Commit(ctx)
}
