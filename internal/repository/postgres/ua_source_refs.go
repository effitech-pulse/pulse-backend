package postgres

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/jackc/pgx/v5"
)

// uaSourceAttribution не читает UA gates/ledger; source commit остаётся независимым.
func uaSourceAttribution(ctx context.Context) (string, *int64, time.Time) {
	at := time.Now().UTC().Truncate(time.Microsecond)
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok {
		return "unknown", nil, at
	}
	if p.Mechanism == "system" || p.Mechanism == "system_ml" || p.Mechanism == "system_collect" {
		return "system", nil, at
	}
	if p.Authenticated && p.Mechanism == "session" && p.AccountID != nil && *p.AccountID > 0 && p.Authorization != nil && p.Authorization.AccountID == *p.AccountID && domain.RBACEnforced(ctx) && !p.CompatibilityAuthority() {
		id := *p.AccountID
		return "personal", &id, at
	}
	if p.Authenticated || p.CompatibilityAuthority() {
		return "shared", nil, at
	}
	return "unknown", nil, at
}
func uaTokenAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	return cipher.NewGCM(block)
}
func readUAResultToken(ctx context.Context, tx pgx.Tx, s domain.UAScope, raw, purpose string) (domain.UAResultLocator, error) {
	v, e := readUAResultPayload(ctx, tx, s, raw, purpose)
	return v.Locator, e
}
func readUAResultPayload(ctx context.Context, tx pgx.Tx, s domain.UAScope, raw, purpose string) (domain.UAResultToken, error) {
	fail := func() (domain.UAResultToken, error) {
		return domain.UAResultToken{}, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if len(raw) == 0 || len(raw) > 2048 || s.Principal.AccountID == nil || s.Principal.Authorization == nil {
		return fail()
	}
	a, e := uaTokenAEAD(s.TokenKey)
	if e != nil {
		return domain.UAResultToken{}, e
	}
	b, e := base64.RawURLEncoding.Strict().DecodeString(raw)
	if e != nil || len(b) < a.NonceSize() {
		return fail()
	}
	plain, e := a.Open(nil, b[:a.NonceSize()], b[a.NonceSize():], []byte("ua-result-v1"))
	if e != nil {
		return fail()
	}
	var v domain.UAResultToken
	if e = json.Unmarshal(plain, &v); e != nil {
		return fail()
	}
	var generation int64
	if e = tx.QueryRow(ctx, `SELECT generation FROM ua_activation WHERE id`).Scan(&generation); e != nil {
		return domain.UAResultToken{}, e
	}
	if (purpose != "" && v.Purpose != purpose) || v.AppScope != s.AppScope || v.CohortVersion != s.CohortVersion || v.ActorID != *s.Principal.AccountID || v.Epoch != s.Principal.Authorization.Epoch || v.Generation != generation || v.Expires <= uaNow(s).Unix() {
		return fail()
	}
	return v, nil
}

// Stored locators contain only bounded exact identity, never source content or a bearer token.
func sealUAResultToken(ctx context.Context, tx pgx.Tx, s domain.UAScope, loc domain.UAResultLocator, purpose string, taskID, linkID int64) (string, error) {
	a, e := uaTokenAEAD(s.TokenKey)
	if e != nil {
		return "", e
	}
	var generation int64
	if e = tx.QueryRow(ctx, `SELECT generation FROM ua_activation WHERE id`).Scan(&generation); e != nil {
		return "", e
	}
	raw, e := json.Marshal(domain.UAResultToken{AppScope: s.AppScope, CohortVersion: s.CohortVersion, TaskID: taskID, LinkID: linkID, Purpose: purpose, ActorID: *s.Principal.AccountID, Epoch: s.Principal.Authorization.Epoch, Generation: generation, Expires: uaNow(s).Add(30 * time.Minute).Unix(), Locator: loc})
	if e != nil {
		return "", e
	}
	nonce := make([]byte, a.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return "", e
	}
	return base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, raw, []byte("ua-result-v1"))), nil
}
func (r *Repository) redactUALinkTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, taskID, linkID int64) (domain.UAResultLink, error) {
	out := domain.UAResultLink{LinkID: linkID, Availability: "unavailable"}
	var raw []byte
	e := tx.QueryRow(ctx, `SELECT protected_locator FROM ua_task_result_link WHERE task_id=$1 AND link_id=$2`, taskID, linkID).Scan(&raw)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, nil
	}
	if e != nil {
		return out, e
	}
	var loc domain.UAResultLocator
	if len(raw) > 2048 || json.Unmarshal(raw, &loc) != nil {
		return out, nil
	}
	result, e := r.resolveUAResultLocatorTx(ctx, tx, s, loc)
	if e != nil {
		var ue *domain.UAError
		if errors.As(e, &ue) && ue.Kind == domain.Missing {
			return out, nil
		}
		return out, e
	}
	out.Availability = "available"
	if result.Voided {
		out.Availability = "voided"
	}
	out.Result = &result.Summary
	out.Result.CanLink = false
	out.Result.ResultToken, e = sealUAResultToken(ctx, tx, s, loc, "result", 0, 0)
	if e != nil {
		return out, e
	}
	out.Result.OpenToken, e = sealUAResultToken(ctx, tx, s, loc, "task_open", taskID, linkID)
	return out, e
}
func (r *Repository) uaTaskLinks(ctx context.Context, tx pgx.Tx, s domain.UAScope, taskID int64) ([]domain.UAResultLink, error) {
	ids, e := list[struct {
		ID int64 `json:"link_id"`
	}](ctx, tx, sqlBuilder.Select("link_id").From("ua_task_result_link").Where(sq.Eq{"task_id": taskID, "removed_revision": nil}).OrderBy("link_id"))
	if e != nil {
		return nil, e
	}
	out := make([]domain.UAResultLink, 0, len(ids))
	for _, id := range ids {
		v, e := r.redactUALinkTx(ctx, tx, s, taskID, id.ID)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, nil
}
func (r *Repository) uaMutateTaskLink(ctx context.Context, tx pgx.Tx, s domain.UAScope, t domain.UATask, in domain.UATaskCommand) error {
	if in.Action == "unlink" {
		tag, e := tx.Exec(ctx, `UPDATE ua_task_result_link SET removed_revision=$3 WHERE task_id=$1 AND link_id=$2 AND removed_revision IS NULL`, t.ID, in.LinkID, t.Revision+1)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		return nil
	}
	if in.Action != "link" {
		return nil
	}
	if len(t.Links) >= 20 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	result, e := r.resolveUAResultTx(ctx, tx, s, in.ResultToken)
	if e != nil {
		return e
	}
	if result.Voided {
		return domain.UAErrorf(domain.Duplicate, "result_unavailable")
	}
	var cutoff *time.Time
	if e = tx.QueryRow(ctx, `SELECT cutoff_at FROM ua_activation WHERE id`).Scan(&cutoff); e != nil {
		return e
	}
	if cutoff == nil || result.RecordedAt.Before(*cutoff) {
		return domain.UAErrorf(domain.Duplicate, "result_unavailable")
	}
	raw, e := json.Marshal(result.Locator)
	if e != nil {
		return e
	}
	tag, e := tx.Exec(ctx, `INSERT INTO ua_task_result_link(task_id,source_kind,source_key,protected_locator,actor_account_id,created_revision)VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(source_kind,source_key)WHERE removed_revision IS NULL DO NOTHING`, t.ID, result.Locator.Kind, string(raw), raw, result.ActorID, t.Revision+1)
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return domain.UAErrorf(domain.Duplicate, "result_already_linked")
	}
	return nil
}
