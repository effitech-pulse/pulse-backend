package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func operatingDigest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func operatingAuthority(ctx context.Context, tx pgx.Tx, permissions ...domain.Permission) (domain.AuthorizationSnapshot, domain.PassportActor, error) {
	if !domain.RBACEnforced(ctx) {
		return domain.AuthorizationSnapshot{}, domain.PassportActor{}, domain.OperatingError(domain.Forbidden, "operating_require_enforce")
	}
	a, actor, e := passportAuthority(ctx, tx, permissions...)
	if e != nil {
		return a, actor, e
	}
	if hash := domain.OperatingSessionHash(ctx); hash != "" {
		var valid bool
		e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM auth_session WHERE token_hash=$1 AND user_id=$2 AND authz_epoch=$3 AND expires_at>clock_timestamp())`, hash, a.AccountID, a.Epoch).Scan(&valid)
		if e != nil {
			return a, actor, e
		}
		if !valid {
			return a, actor, domain.OperatingError(domain.Unauthorized, "session_expired")
		}
	}
	return a, actor, nil
}
func (r *Repository) ValidateOperatingReports(ctx context.Context) error {
	var ready bool
	e := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=27) AND to_regclass('operating_timeline') IS NOT NULL AND to_regclass('operating_interval') IS NOT NULL AND to_regclass('operating_event') IS NOT NULL AND to_regclass('operating_receipt') IS NOT NULL`).Scan(&ready)
	if e != nil {
		return e
	}
	if !ready {
		return domain.OperatingError(domain.Unavailable, "operating_unavailable")
	}
	return nil
}
func operatingIntervalRows(ctx context.Context, tx pgx.Tx, q sq.SelectBuilder) ([]domain.OperatingInterval, error) {
	sql, args, e := build(q)
	if e != nil {
		return nil, e
	}
	rows, e := tx.Query(ctx, sql, args...)
	if e != nil {
		return nil, fmt.Errorf("operating interval query: %w", e)
	}
	defer rows.Close()
	out := []domain.OperatingInterval{}
	for rows.Next() {
		var i domain.OperatingInterval
		var from, recorded, confirmed time.Time
		var to *time.Time
		var ref *int64
		var id, well, revision int64
		var state string
		if e = rows.Scan(&id, &well, &revision, &state, &from, &to, &i.Validity, &i.Source, &recorded, &confirmed, &i.Reason, &ref); e != nil {
			return nil, e
		}
		i.ID = domain.PassportID(id)
		i.WellID = domain.PassportID(well)
		i.Revision = domain.PassportRevision(revision)
		i.State = domain.OperatingState(state)
		i.EffectiveFrom = domain.OperatingTime{Time: from}
		i.RecordedAt = domain.OperatingTime{Time: recorded}
		i.LastConfirmedAt = domain.OperatingTime{Time: confirmed}
		if to != nil {
			v := domain.OperatingTime{Time: *to}
			i.EffectiveTo = &v
		}
		var work *domain.PassportID
		if ref != nil {
			v := domain.PassportID(*ref)
			work = &v
		}
		i.WorkRef = &work
		out = append(out, i)
	}
	return out, rows.Err()
}

const operatingColumns = "id,well_id,revision,state,effective_from,effective_to,validity,source,recorded_at,last_confirmed_at,reason,work_ref"

func operatingMissing(e error) bool {
	var de *domain.Error
	return errors.As(e, &de) && de.Kind == domain.Missing
}
func operatingReceiptRedact(v domain.OperatingReceipt, allowed bool) domain.OperatingReceipt {
	v.Changes = append([]domain.OperatingChange{}, v.Changes...)
	for n, c := range v.Changes {
		if c.Before != nil {
			b := domain.RedactOperatingInterval(*c.Before, allowed)
			v.Changes[n].Before = &b
		}
		v.Changes[n].After = domain.RedactOperatingInterval(c.After, allowed)
	}
	return v
}
func (r *Repository) ApplyOperatingCommand(ctx context.Context, policy domain.OperatingPolicy, well domain.PassportID, c domain.OperatingCommand) (domain.OperatingReceipt, error) {
	var zero domain.OperatingReceipt
	var e error
	c, e = domain.NormalizeOperatingCommand(c)
	if e != nil {
		return zero, e
	}
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	a, actor, e := operatingAuthority(ctx, tx, "operating_states.update")
	if e != nil {
		return zero, e
	}
	// A global actor/key lock precedes the well lock: retries to a different well cannot race a receipt insert.
	if _, e = execute(ctx, tx, sq.Expr("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", fmt.Sprintf("operating:%d:%s", a.AccountID, c.RequestID))); e != nil {
		return zero, fmt.Errorf("operating key lock: %w", e)
	}
	if _, e = passportWells(ctx, tx, policy, a, []domain.PassportID{well}, true); e != nil {
		return zero, fmt.Errorf("operating scope: %w", e)
	}

	if _, e = execute(ctx, tx, sqlBuilder.Insert("operating_timeline").Columns("well_id", "revision").Values(int64(well), 0).Suffix("ON CONFLICT DO NOTHING")); e != nil {
		return zero, e
	}
	head, e := one[struct{ Revision int64 }](ctx, tx, sqlBuilder.Select("revision").From("operating_timeline").Where(sq.Eq{"well_id": int64(well)}).Suffix("FOR UPDATE"))
	if e != nil {
		return zero, e
	}
	digest := operatingDigest(struct {
		Well    domain.PassportID
		Command domain.OperatingCommand
	}{well, c})
	prior, e := one[struct {
		Digest  string
		Payload domain.OperatingReceipt
	}](ctx, tx, sqlBuilder.Select("digest,payload").From("operating_receipt").Where(sq.Eq{"actor_account_id": a.AccountID, "request_id": c.RequestID}))
	if e == nil {
		if prior.Digest != digest {
			return zero, domain.OperatingError(domain.Duplicate, "idempotency_key_reused")
		}
		return operatingReceiptRedact(prior.Payload, a.Require("work_records.read") == nil), tx.Commit(ctx)
	}
	if !operatingMissing(e) {
		return zero, e
	}
	if c.Data.WorkRef.Present {
		if e = a.Require("work_records.read"); e != nil {
			return zero, domain.OperatingError(domain.Forbidden, "permission_required")
		}
		if !c.Data.WorkRef.Null {
			ref, e := workReadRecord(ctx, tx, c.Data.WorkRef.Value)
			if e != nil || ref.WellID != well {
				return zero, domain.OperatingError(domain.Invalid, "work_reference_unavailable")
			}
		}
	}
	if domain.PassportRevision(head.Revision) != c.ExpectedTimelineRevision {
		return zero, domain.OperatingError(domain.Duplicate, "revision_conflict")
	}
	intervals, e := operatingIntervalRows(ctx, tx, sqlBuilder.Select(operatingColumns).From("operating_interval").Where(sq.Eq{"well_id": int64(well), "validity": "recorded"}).OrderBy("effective_from,id"))
	if e != nil {
		return zero, e
	}
	now := domain.OperatingTime{Time: time.Now().UTC().Truncate(time.Microsecond)}
	changes, e := domain.PrepareOperatingCommand(well, c, intervals, now)
	if e != nil {
		return zero, e
	}
	receipt := domain.OperatingReceipt{RequestID: c.RequestID, WellID: well, TimelineRevision: domain.PassportRevision(head.Revision + 1), RecordedAt: now, Changes: changes, EventIDs: []domain.PassportID{}}
	for n, change := range changes {
		v := change.After
		var end any
		var work any
		if v.EffectiveTo != nil {
			end = v.EffectiveTo.Time
		}
		if v.WorkRef != nil && *v.WorkRef != nil {
			work = int64(**v.WorkRef)
		}
		values := map[string]any{"well_id": int64(well), "revision": int64(v.Revision), "state": string(v.State), "effective_from": v.EffectiveFrom.Time, "effective_to": end, "validity": v.Validity, "source": "manual", "recorded_at": v.RecordedAt.Time, "last_confirmed_at": v.LastConfirmedAt.Time, "actor_account_id": a.AccountID, "reason": v.Reason, "work_ref": work}
		if change.Before == nil {
			row, e := mutate[struct{ ID int64 }](ctx, tx, sqlBuilder.Insert("operating_interval").SetMap(values).Suffix("RETURNING id"))
			if e != nil {
				return zero, e
			}
			v.ID = domain.PassportID(row.ID)
		} else {
			if _, e = execute(ctx, tx, sqlBuilder.Update("operating_interval").SetMap(values).Where(sq.Eq{"id": int64(v.ID)})); e != nil {
				return zero, e
			}
		}
		receipt.Changes[n].After = v
		before, _ := json.Marshal(change.Before)
		after, _ := json.Marshal(v)
		actorJSON, _ := json.Marshal(domain.OperatingActor{ID: actor.AccountID, DisplayName: actor.Name})
		effective := v.EffectiveFrom
		if c.Data.EffectiveAt.Present {
			effective = c.Data.EffectiveAt.Value
		}
		ev, e := mutate[struct{ ID int64 }](ctx, tx, sqlBuilder.Insert("operating_event").Columns("well_id", "interval_id", "action", "revision", "timeline_revision", "effective_at", "recorded_at", "actor", "reason", "before_payload", "after_payload", "request_id").Values(int64(well), int64(v.ID), c.Action, int64(v.Revision), int64(receipt.TimelineRevision), effective.Time, now.Time, actorJSON, c.Reason, before, after, c.RequestID).Suffix("RETURNING id"))
		if e != nil {
			return zero, e
		}
		receipt.EventIDs = append(receipt.EventIDs, domain.PassportID(ev.ID))
	}
	if _, e = execute(ctx, tx, sqlBuilder.Update("operating_timeline").Set("revision", int64(receipt.TimelineRevision)).Where(sq.Eq{"well_id": int64(well)})); e != nil {
		return zero, e
	}
	payload, _ := json.Marshal(receipt)
	if _, e = execute(ctx, tx, sqlBuilder.Insert("operating_receipt").Columns("actor_account_id", "request_id", "digest", "payload", "recorded_at").Values(a.AccountID, c.RequestID, digest, payload, now.Time)); e != nil {
		return zero, e
	}
	if e = tx.Commit(ctx); e != nil {
		return zero, e
	}
	return operatingReceiptRedact(receipt, a.Require("work_records.read") == nil), nil
}
