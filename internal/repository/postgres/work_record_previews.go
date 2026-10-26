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
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type workPreviewPayload struct {
	Preview    domain.WorkPreview
	Provenance domain.PassportProvenance
}
type workPreviewHeader struct {
	ID            domain.PassportID `json:"id"`
	OwnerID       int64             `json:"owner_id"`
	Epoch         int64             `json:"epoch"`
	AppScope      string            `json:"app_scope"`
	CohortVersion string            `json:"cohort_version"`
	Source        domain.PassportSource
	Generation    domain.PassportRevision `json:"generation"`
	TargetWellIDs []int64                 `json:"target_well_ids"`
	Digest        string
	ExpiresAt     time.Time  `json:"expires_at"`
	CancelledAt   *time.Time `json:"cancelled_at"`
	Expired       bool
	Consumed      bool
	Payload       json.RawMessage
}

func workHeader(ctx context.Context, tx pgx.Tx, owner int64, id domain.PassportID, lock bool) (workPreviewHeader, error) {
	if lock {
		if _, e := one[struct{ ID int64 }](ctx, tx, sqlBuilder.Select("id").From("work_preview").Where(sq.Eq{"id": int64(id), "owner_id": owner}).Suffix("FOR UPDATE")); e != nil {
			return workPreviewHeader{}, e
		}
	}
	return one[workPreviewHeader](ctx, tx, sqlBuilder.Select("id::text AS id,owner_id,epoch,app_scope,cohort_version,source,generation::text AS generation,target_well_ids,digest,expires_at,cancelled_at,expires_at<=clock_timestamp() AS expired,payload", "EXISTS(SELECT 1 FROM work_receipt WHERE preview_id=work_preview.id) AS consumed").From("work_preview").Where(sq.Eq{"id": int64(id), "owner_id": owner}))
}
func workPreviewAccess(ctx context.Context, tx pgx.Tx, policy domain.WorkPolicy, a domain.AuthorizationSnapshot, h workPreviewHeader) (workPreviewPayload, error) {
	var saved workPreviewPayload
	if e := a.Require(workPermission(h.Source)); e != nil {
		return saved, e
	}
	if policy.AppScope != h.AppScope || policy.CohortVersion != h.CohortVersion {
		return saved, domain.WorkError(domain.Missing, "preview_unavailable")
	}
	ids := []domain.PassportID{}
	for _, id := range h.TargetWellIDs {
		ids = append(ids, domain.PassportID(id))
	}
	if _, e := passportWells(ctx, tx, policy, a, ids, false); e != nil {
		return saved, e
	}
	if h.Consumed {
		receipt, e := one[workReceiptHeader](ctx, tx, workReceiptQuery().Where(sq.Eq{"owner_id": a.AccountID, "preview_id": int64(h.ID)}))
		if e != nil {
			return saved, e
		}
		if e = workReceiptAccess(ctx, tx, policy, a, receipt); e != nil {
			return saved, e
		}
		return saved, &domain.WorkPreviewRetiredError{ReceiptID: receipt.Payload.ID, Err: domain.WorkError(domain.Missing, "preview_consumed")}
	}
	if h.Expired || h.CancelledAt != nil || len(h.Payload) == 0 || string(h.Payload) == "null" {
		return saved, domain.WorkError(domain.Missing, "preview_expired")
	}
	if h.Epoch != a.Epoch {
		return saved, domain.WorkError(domain.Duplicate, "preview_epoch_changed")
	}
	if e := json.Unmarshal(h.Payload, &saved); e != nil {
		return saved, e
	}
	return saved, nil
}
func (r *Repository) PrepareWork(ctx context.Context, policy domain.WorkPolicy, in domain.WorkChangeSet, source domain.PassportProvenance, today domain.PassportDate) (domain.WorkPreview, error) {
	var zero domain.WorkPreview
	if e := workSourceValid(in, source); e != nil {
		return zero, e
	}
	if len(in.Rows) < 1 || len(in.Rows) > 300 {
		return zero, domain.WorkError(domain.Invalid, "file_limit_exceeded")
	}
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	a, _, e := passportAuthority(ctx, tx, workPermission(source.Source))
	if e != nil {
		return zero, e
	}
	activation, e := workActivation(ctx, tx)
	if e != nil {
		return zero, e
	}
	if e = workActive(activation); e != nil {
		return zero, e
	}
	bases, e := workBasis(ctx, tx, policy, a, in, true)
	if e != nil {
		return zero, e
	}
	prepared, e := domain.PrepareWorkChanges(in, bases, today)
	if e != nil {
		return zero, e
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(74019327)`); e != nil {
		return zero, e
	}
	total, own, size, e := workPreviewUsage(ctx, tx, a.AccountID)
	if e != nil {
		return zero, e
	}
	if total >= 16 || own >= 2 {
		return zero, domain.WorkError(domain.Limited, "preview_quota_exceeded")
	}
	if source.Source == "excel" {
		for i := range prepared.Issues {
			if prepared.Issues[i].Code == "reason_required" {
				field := "meta.correction_reason"
				prepared.Issues[i].Field = &field
			}
		}
	}
	id, stamp, e := workStamp(ctx, tx, "work_preview_id_seq")
	if e != nil {
		return zero, e
	}
	expires := stamp.Add(30 * time.Minute)
	raw, e := json.Marshal(struct {
		Commands   domain.WorkChangeSet
		Owner      int64
		Epoch      int64 `json:"epoch"`
		Policy     domain.WorkPolicy
		ID         domain.PassportID
		Generation domain.PassportRevision
		Expires    time.Time
	}{prepared.ChangeSet, a.AccountID, a.Epoch, policy, id, activation.Generation, expires})
	if e != nil {
		return zero, e
	}
	sum := sha256.Sum256(raw)
	out := domain.WorkPreview{ID: id, Digest: hex.EncodeToString(sum[:]), ExpiresAt: expires, Commands: prepared.ChangeSet, WorkDiff: prepared.Diff, PassportDiff: prepared.Passport.Diff, Issues: prepared.Issues, ChangedCount: prepared.ChangedCount, UnchangedCount: prepared.UnchangedCount, Generation: activation.Generation}
	payload, e := json.Marshal(workPreviewPayload{out, source})
	if e != nil {
		return zero, e
	}
	var bytes int
	if e = tx.QueryRow(ctx, `SELECT octet_length($1::jsonb::text)`, payload).Scan(&bytes); e != nil {
		return zero, e
	}
	if bytes > 1048576 {
		return zero, domain.WorkError(domain.Invalid, "file_limit_exceeded")
	}
	if size+bytes > 16777216 {
		return zero, domain.WorkError(domain.Limited, "preview_quota_exceeded")
	}
	ids := []int64{}
	for _, id := range workIDs(in) {
		ids = append(ids, int64(id))
	}
	if _, e = execute(ctx, tx, sqlBuilder.Insert("work_preview").Columns("id", "owner_id", "epoch", "app_scope", "cohort_version", "source", "generation", "target_well_ids", "digest", "expires_at", "payload").Values(int64(id), a.AccountID, a.Epoch, policy.AppScope, policy.CohortVersion, string(source.Source), int64(activation.Generation), ids, out.Digest, expires, payload)); e != nil {
		return zero, e
	}
	return workRedactPreview(out, a.Require("equipment_passports.read") == nil), tx.Commit(ctx)
}
func workPreviewUsage(ctx context.Context, tx pgx.Tx, owner int64) (int, int, int, error) {
	var total, own, size int
	e := tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE owner_id=$1),COALESCE(sum(octet_length(payload::text)),0) FROM (SELECT owner_id,payload FROM equipment_passport_preview WHERE expires_at>clock_timestamp() AND cancelled_at IS NULL AND payload IS NOT NULL UNION ALL SELECT owner_id,payload FROM work_preview WHERE expires_at>clock_timestamp() AND cancelled_at IS NULL AND payload IS NOT NULL) p`, owner).Scan(&total, &own, &size)
	return total, own, size, e
}
func (r *Repository) ReadWorkPreview(ctx context.Context, policy domain.WorkPolicy, id domain.PassportID) (domain.WorkPreview, error) {
	var zero domain.WorkPreview
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	a, _, e := passportAuthority(ctx, tx, "work_records.read")
	if e != nil {
		return zero, e
	}
	h, e := workHeader(ctx, tx, a.AccountID, id, false)
	if e != nil {
		return zero, e
	}
	p, e := workPreviewAccess(ctx, tx, policy, a, h)
	if e != nil {
		return zero, e
	}
	activation, e := workActivation(ctx, tx)
	if e != nil {
		return zero, e
	}
	if activation.Generation != h.Generation {
		return zero, domain.WorkError(domain.Duplicate, "activation_generation_changed")
	}
	return workRedactPreview(p.Preview, a.Require("equipment_passports.read") == nil), tx.Commit(ctx)
}
func (r *Repository) CancelWorkPreview(ctx context.Context, policy domain.WorkPolicy, id domain.PassportID) error {
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	a, _, e := passportAuthority(ctx, tx, "work_records.read")
	if e != nil {
		return e
	}
	h, e := workHeader(ctx, tx, a.AccountID, id, true)
	if e != nil {
		return e
	}
	if _, e = workPreviewAccess(ctx, tx, policy, a, h); e != nil {
		return e
	}
	if _, e = execute(ctx, tx, sqlBuilder.Update("work_preview").Set("payload", nil).Set("cancelled_at", sq.Expr("clock_timestamp()")).Where(sq.Eq{"id": int64(id)})); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func (r *Repository) PurgeExpiredWorkPreviews(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, e := execute(ctx, r.pool, sqlBuilder.Update("work_preview").Set("payload", nil).Where(sq.Or{sq.Expr("expires_at<=clock_timestamp()"), sq.NotEq{"cancelled_at": nil}}).Where(sq.NotEq{"payload": nil}))
	return e
}

type workReceiptHeader struct {
	PreviewID     domain.PassportID `json:"preview_id"`
	Digest        string
	TargetWellIDs []int64 `json:"target_well_ids"`
	AppScope      string  `json:"app_scope"`
	CohortVersion string  `json:"cohort_version"`
	Source        domain.PassportSource
	Payload       domain.WorkReceipt
}

func workReceiptAccess(ctx context.Context, tx pgx.Tx, policy domain.WorkPolicy, a domain.AuthorizationSnapshot, h workReceiptHeader) error {
	if e := a.Require(workPermission(h.Source)); e != nil {
		return e
	}
	if h.AppScope != policy.AppScope || h.CohortVersion != policy.CohortVersion {
		return domain.WorkError(domain.Missing, "receipt_unavailable")
	}
	ids := []domain.PassportID{}
	for _, id := range h.TargetWellIDs {
		ids = append(ids, domain.PassportID(id))
	}
	_, e := passportWells(ctx, tx, policy, a, ids, false)
	if e != nil {
		return e
	}
	if h.Payload.Passport != nil {
		return a.Require("equipment_passports.read", "equipment_passports.update")
	}
	return nil
}
func workReceiptQuery() sq.SelectBuilder {
	return sqlBuilder.Select("preview_id::text AS preview_id,digest,target_well_ids,app_scope,cohort_version,source,payload").From("work_receipt")
}
func (r *Repository) ReadWorkReceipt(ctx context.Context, policy domain.WorkPolicy, id domain.PassportID) (domain.WorkReceipt, error) {
	var zero domain.WorkReceipt
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	a, _, e := passportAuthority(ctx, tx, "work_records.read")
	if e != nil {
		return zero, e
	}
	h, e := one[workReceiptHeader](ctx, tx, workReceiptQuery().Where(sq.Eq{"id": int64(id), "owner_id": a.AccountID}))
	if e != nil {
		return zero, e
	}
	if e = workReceiptAccess(ctx, tx, policy, a, h); e != nil {
		return zero, e
	}
	return workRedactReceipt(h.Payload, a.Require("equipment_passports.read") == nil), tx.Commit(ctx)
}
func (r *Repository) CommitWork(ctx context.Context, policy domain.WorkPolicy, in domain.WorkCommitRequest, today domain.PassportDate) (result domain.WorkReceipt, resultErr error) {
	var zero domain.WorkReceipt
	k, e := uuid.Parse(in.IdempotencyKey)
	if e != nil || k.String() != in.IdempotencyKey || in.PreviewID <= 0 {
		return zero, domain.WorkError(domain.Invalid, "invalid_commit_identity")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return zero, e
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		rollbackErr := tx.Rollback(cleanup)
		var de *domain.Error
		if resultErr != nil && !errors.As(resultErr, &de) && rollbackErr == nil {
			resultErr = &domain.PassportError{Err: &domain.Error{Kind: domain.Unavailable, Message: "commit_rolled_back", Cause: resultErr}, Code: "commit_rolled_back"}
		}
	}()
	a, actor, e := passportAuthority(ctx, tx, "work_records.read")
	if e != nil {
		return zero, e
	}
	if _, e = execute(ctx, tx, sq.Expr("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", fmt.Sprintf("work-record:%d:%s", a.AccountID, in.IdempotencyKey))); e != nil {
		return zero, e
	}
	prior, e := one[workReceiptHeader](ctx, tx, workReceiptQuery().Where(sq.Eq{"owner_id": a.AccountID, "request_id": in.IdempotencyKey}))
	if e == nil {
		if prior.PreviewID != in.PreviewID || prior.Digest != in.Digest {
			return zero, domain.WorkError(domain.Duplicate, "idempotency_conflict")
		}
		if e = workReceiptAccess(ctx, tx, policy, a, prior); e != nil {
			return zero, e
		}
		return workRedactReceipt(prior.Payload, a.Require("equipment_passports.read") == nil), workCommitTx(ctx, tx)
	}
	var de *domain.Error
	if !errors.As(e, &de) || de.Kind != domain.Missing {
		return zero, e
	}
	h, e := workHeader(ctx, tx, a.AccountID, in.PreviewID, true)
	if e != nil {
		return zero, e
	}
	saved, e := workPreviewAccess(ctx, tx, policy, a, h)
	if e != nil {
		var pe *domain.PassportError
		if errors.As(e, &pe) && pe.Code == "preview_consumed" {
			return zero, domain.WorkError(domain.Duplicate, "preview_consumed")
		}
		return zero, e
	}
	if h.Digest != in.Digest {
		return zero, domain.WorkError(domain.Duplicate, "digest_mismatch")
	}
	activation, e := workActivation(ctx, tx)
	if e != nil {
		return zero, e
	}
	if e = workActive(activation); e != nil {
		return zero, e
	}
	if activation.Generation != h.Generation {
		return zero, domain.WorkError(domain.Duplicate, "activation_generation_changed")
	}
	if e = workValidateIssues(saved.Preview.Issues, in.AcknowledgeWarnings); e != nil {
		return zero, e
	}
	basis, e := workBasis(ctx, tx, policy, a, saved.Preview.Commands, true)
	if e != nil {
		return zero, e
	}
	p, e := domain.PrepareWorkChanges(saved.Preview.Commands, basis, today)
	if e != nil {
		return zero, e
	}
	if e = workValidateIssues(p.Issues, in.AcknowledgeWarnings); e != nil {
		return zero, e
	}
	id, stamp, e := workStamp(ctx, tx, "work_receipt_id_seq")
	if e != nil {
		return zero, e
	}
	receipt := domain.WorkReceipt{ID: id, RequestID: in.IdempotencyKey, RecordedAt: stamp, Actor: actor, InputChannel: h.Source, ChangedCount: p.ChangedCount, UnchangedCount: p.UnchangedCount, Rows: []domain.WorkReceiptRow{}}
	if len(p.Passport.Diff) > 0 {
		// A server-owned passport header preserves the established event/receipt FK chain;
		// it carries no private payload or separate commit.
		pid, e := mutate[struct {
			ID domain.PassportID `json:"id"`
		}](ctx, tx, sqlBuilder.Insert("equipment_passport_preview").Columns("owner_id", "epoch", "app_scope", "cohort_version", "source", "digest", "expires_at").Values(a.AccountID, a.Epoch, policy.AppScope, policy.CohortVersion, string(h.Source), h.Digest, h.ExpiresAt).Suffix("RETURNING id::text AS id"))
		if e != nil {
			return zero, e
		}
		pr, e := passportPersistPrepared(ctx, tx, a, actor, policy, pid.ID, h.Digest, in.IdempotencyKey, saved.Provenance, basis.Passports, p.Passport)
		if e != nil {
			return zero, e
		}
		receipt.Passport = &pr
	}
	for i := range p.Diff {
		d := &p.Diff[i]
		d.After.RecordedAt = stamp
		d.After.Actor = &actor
		d.After.InputChannel = h.Source
		if d.After.Effect == "applied_replacement" && d.Before == nil {
			if receipt.Passport == nil {
				return zero, domain.WorkError(domain.Invalid, "passport_diff_missing")
			}
			if e = workAttachPassport(ctx, tx, &d.After, *receipt.Passport, d.RowKey); e != nil {
				return zero, e
			}
		}
		w, e := workPersistHead(ctx, tx, d.After)
		if e != nil {
			return zero, e
		}
		d.After = w
		if d.Before == nil {
			if e = workPersistLink(ctx, tx, w); e != nil {
				return zero, e
			}
		}
		receipt.Rows = append(receipt.Rows, domain.WorkReceiptRow{RowKey: d.RowKey, Work: w, PassportPreserved: w.State == "voided" && w.Effect == "applied_replacement"})
	}
	for _, w := range p.Unchanged {
		for _, m := range p.ChangeSet.Rows {
			if m.WellID == w.WellID && m.SourceNamespace == w.SourceNamespace && m.SourceRecordKey == w.SourceRecordKey {
				receipt.Rows = append(receipt.Rows, domain.WorkReceiptRow{RowKey: m.RowKey, Work: w, PassportPreserved: w.State == "voided" && w.Effect == "applied_replacement"})
				break
			}
		}
	}
	ids := []int64{}
	for _, id := range workIDs(p.ChangeSet) {
		ids = append(ids, int64(id))
	}
	raw, e := json.Marshal(receipt)
	if e != nil {
		return zero, e
	}
	if _, e = execute(ctx, tx, sqlBuilder.Insert("work_receipt").Columns("id", "owner_id", "request_id", "preview_id", "digest", "app_scope", "cohort_version", "source", "target_well_ids", "recorded_at", "payload").Values(int64(id), a.AccountID, in.IdempotencyKey, int64(in.PreviewID), in.Digest, policy.AppScope, policy.CohortVersion, string(h.Source), ids, stamp, raw)); e != nil {
		return zero, e
	}
	for _, d := range p.Diff {
		m := domain.WorkMutation{}
		for _, v := range p.ChangeSet.Rows {
			if v.RowKey == d.RowKey {
				m = v
				break
			}
		}
		event := domain.WorkEvent{WorkID: d.After.ID, Revision: d.After.Revision, RecordedAt: stamp, Actor: actor, Reason: m.Reason, Action: m.Action, Before: d.Before, After: d.After, ReceiptID: id, Provenance: saved.Provenance}
		if e = workPersistEvent(ctx, tx, event, nil); e != nil {
			return zero, e
		}
	}
	if _, e = execute(ctx, tx, sqlBuilder.Update("work_preview").Set("payload", nil).Where(sq.Eq{"id": int64(in.PreviewID)})); e != nil {
		return zero, e
	}
	return workRedactReceipt(receipt, a.Require("equipment_passports.read") == nil), workCommitTx(ctx, tx)
}
