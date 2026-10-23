package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// AnalyticsBoardStore persists prepared definitions. Cursor signing, selectors
// and application validation belong to service, not this SQL adapter.
type AnalyticsBoardStore struct{ pool *pgxpool.Pool }

func NewAnalyticsBoardStore(pool *pgxpool.Pool) *AnalyticsBoardStore {
	return &AnalyticsBoardStore{pool: pool}
}

func analyticsStoreAccess(a domain.AnalyticsAccess, allowed bool) (string, error) {
	if !a.Enabled || !allowed {
		return "", domain.NewError(domain.Forbidden, "analytics_disabled")
	}
	switch a.Namespace {
	case "account":
		if a.OwnerAccountID != nil && *a.OwnerAccountID > 0 {
			return "account:" + strconv.FormatInt(*a.OwnerAccountID, 10), nil
		}
	case "legacy_workspace":
		if a.OwnerAccountID == nil {
			return "shared", nil
		}
	}
	return "", domain.NewError(domain.Forbidden, "analytics_namespace")
}
func analyticsOwner(a domain.AnalyticsAccess) sq.Eq {
	return sq.Eq{"namespace": a.Namespace, "owner_account_id": a.OwnerAccountID}
}
func analyticsStoreMissing() error { return domain.NewError(domain.Missing, "dashboard_not_found") }
func analyticsStoreConflict(code string) error {
	return domain.NewError(domain.Duplicate, code)
}
func analyticsStoreContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 3*time.Second)
}
func analyticsBegin(ctx context.Context, pool *pgxpool.Pool) (pgx.Tx, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='3s';SET LOCAL lock_timeout='500ms'`); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}
func (s *AnalyticsBoardStore) List(ctx context.Context, a domain.AnalyticsAccess, p domain.AnalyticsBoardListPage) (domain.AnalyticsBoardListBatch, error) {
	out := domain.AnalyticsBoardListBatch{Items: []domain.AnalyticsBoardSummary{}}
	if _, err := analyticsStoreAccess(a, a.CanRead); err != nil {
		return out, err
	}
	if p.Limit == 0 {
		p.Limit = 20
	}
	if p.Limit < 1 || p.Limit > 100 {
		return out, domain.NewError(domain.Invalid, "board_page_limit")
	}
	ctx, cancel := analyticsStoreContext(ctx)
	defer cancel()
	tx, err := analyticsBegin(ctx, s.pool)
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	q := sqlBuilder.Select("id::text", "definition->>'title'", "updated_at", "revision::text", "jsonb_array_length(definition->'widgets')").From("analytics_board").Where(analyticsOwner(a)).Where(sq.Eq{"deleted_at": nil}).OrderBy("updated_at DESC", "id DESC").Limit(uint64(p.Limit + 1))
	if p.After != nil {
		q = q.Where(sq.Expr("(updated_at,id) < (?,?::uuid)", p.After.UpdatedAt, p.After.ID))
	}
	query, args, err := build(q)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var b domain.AnalyticsBoardSummary
		if err = rows.Scan(&b.ID, &b.Title, &b.UpdatedAt, &b.Revision, &b.WidgetCount); err != nil {
			rows.Close()
			return out, err
		}
		out.Items = append(out.Items, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if len(out.Items) > p.Limit {
		out.Items = out.Items[:p.Limit]
		last := out.Items[p.Limit-1]
		out.NextKey = &domain.AnalyticsBoardListKey{UpdatedAt: last.UpdatedAt, ID: last.ID}
	}
	return out, tx.Commit(ctx)
}
func analyticsReadBoard(ctx context.Context, tx pgx.Tx, a domain.AnalyticsAccess, id string, lock bool) (domain.AnalyticsBoard, error) {
	var b domain.AnalyticsBoard
	q := sqlBuilder.Select("id::text", "namespace", "definition", "revision::text", "created_at", "updated_at").From("analytics_board").Where(analyticsOwner(a)).Where(sq.Eq{"id": id, "deleted_at": nil})
	if lock {
		q = q.Suffix("FOR UPDATE")
	}
	query, args, err := build(q)
	if err != nil {
		return b, err
	}
	err = tx.QueryRow(ctx, query, args...).Scan(&b.ID, &b.Namespace, &b.Definition, &b.Revision, &b.CreatedAt, &b.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, analyticsStoreMissing()
	}
	return b, err
}
func (s *AnalyticsBoardStore) Get(ctx context.Context, a domain.AnalyticsAccess, id string) (domain.AnalyticsBoard, error) {
	if _, err := analyticsStoreAccess(a, a.CanRead); err != nil {
		return domain.AnalyticsBoard{}, err
	}
	ctx, cancel := analyticsStoreContext(ctx)
	defer cancel()
	tx, err := analyticsBegin(ctx, s.pool)
	if err != nil {
		return domain.AnalyticsBoard{}, err
	}
	defer tx.Rollback(ctx)
	b, err := analyticsReadBoard(ctx, tx, a, id, false)
	if err != nil {
		return b, err
	}
	return b, tx.Commit(ctx)
}
func (s *AnalyticsBoardStore) Mutate(ctx context.Context, a domain.AnalyticsAccess, m domain.AnalyticsMutation) (domain.AnalyticsMutationReceipt, error) {
	var receipt domain.AnalyticsMutationReceipt
	allowed := false
	switch m.Operation {
	case "create":
		allowed = a.CanCreate
	case "update":
		allowed = a.CanEdit
	case "delete":
		allowed = a.CanDelete
	default:
		return receipt, domain.NewError(domain.Invalid, "mutation_operation")
	}
	actor, err := analyticsStoreAccess(a, allowed)
	if err != nil {
		return receipt, err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return receipt, fmt.Errorf("encode prepared mutation: %w", err)
	}
	hash := sha256.Sum256(raw)
	ctx, cancel := analyticsStoreContext(ctx)
	defer cancel()
	tx, err := analyticsBegin(ctx, s.pool)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback(ctx)
	// The owner-local lock serializes quota and same-key replay; no global analytics lock.
	if _, err = execute(ctx, tx, sq.Expr("SELECT pg_advisory_xact_lock(hashtextextended(?, 164016))", "analytics:"+a.Namespace+":"+actor)); err != nil {
		return receipt, err
	}
	q := sqlBuilder.Select("request_hash", "receipt").From("analytics_mutation").Where(sq.Eq{"namespace": a.Namespace, "actor_key": actor, "request_id": m.RequestID})
	query, args, err := build(q)
	if err != nil {
		return receipt, err
	}
	var oldHash, oldReceipt []byte
	err = tx.QueryRow(ctx, query, args...).Scan(&oldHash, &oldReceipt)
	if err == nil {
		if !bytes.Equal(hash[:], oldHash) {
			return receipt, analyticsStoreConflict("analytics_idempotency_conflict")
		}
		if err = json.Unmarshal(oldReceipt, &receipt); err != nil {
			return receipt, err
		}
		return receipt, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return receipt, err
	}
	var b domain.AnalyticsBoard
	if m.Operation == "create" {
		countQ := sqlBuilder.Select("count(*)").From("analytics_board").Where(analyticsOwner(a)).Where(sq.Eq{"deleted_at": nil})
		query, args, err = build(countQ)
		if err != nil {
			return receipt, err
		}
		var count int
		if err = tx.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			return receipt, err
		}
		if count >= 100 {
			return receipt, domain.NewError(domain.Limited, "analytics_board_quota")
		}
		id := uuid.NewString()
		if _, err = execute(ctx, tx, sqlBuilder.Insert("analytics_board").Columns("id", "namespace", "owner_account_id", "definition", "schema_version", "revision").Values(id, a.Namespace, a.OwnerAccountID, m.Definition, m.Definition.SchemaVersion, 1)); err != nil {
			return receipt, err
		}
		b, err = analyticsReadBoard(ctx, tx, a, id, false)
	} else {
		b, err = analyticsReadBoard(ctx, tx, a, m.BoardID, true)
		if err != nil {
			return receipt, err
		}
		if b.Revision != m.ExpectedRevision {
			return receipt, analyticsStoreConflict("analytics_revision_conflict")
		}
		q := sqlBuilder.Update("analytics_board").Set("revision", sq.Expr("revision+1")).Set("updated_at", sq.Expr("clock_timestamp()")).Where(sq.Eq{"id": b.ID})
		if m.Operation == "delete" {
			q = q.Set("deleted_at", sq.Expr("clock_timestamp()"))
		} else {
			q = q.Set("definition", m.Definition).Set("schema_version", m.Definition.SchemaVersion)
		}
		query, args, err = build(q.Suffix("RETURNING revision::text,updated_at"))
		if err != nil {
			return receipt, err
		}
		err = tx.QueryRow(ctx, query, args...).Scan(&b.Revision, &b.UpdatedAt)
	}
	if err != nil {
		return receipt, err
	}
	receipt = domain.AnalyticsMutationReceipt{BoardID: b.ID, Revision: b.Revision, CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt, Deleted: m.Operation == "delete"}
	receiptJSON, err := json.Marshal(receipt)
	if err != nil {
		return receipt, err
	}
	_, err = execute(ctx, tx, sqlBuilder.Insert("analytics_mutation").Columns("namespace", "actor_key", "request_id", "request_hash", "board_id", "operation", "resulting_revision", "receipt").Values(a.Namespace, actor, m.RequestID, hash[:], b.ID, m.Operation, b.Revision, receiptJSON))
	if err != nil {
		return domain.AnalyticsMutationReceipt{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return domain.AnalyticsMutationReceipt{}, err
	}
	return receipt, nil
}
