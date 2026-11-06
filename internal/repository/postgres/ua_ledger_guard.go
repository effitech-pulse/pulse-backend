package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (r *Repository) WithUALedgerGuard(ledger domain.UAReadLedgerGuard) *Repository {
	r.uaCapture.ledgerRequired = true
	r.uaCapture.ledger = ledger
	return r
}
func (r *Repository) uaLedgerGuardTx(ctx context.Context, tx pgx.Tx) error {
	if !r.uaCapture.ledgerRequired {
		return nil
	}
	if r.uaCapture.ledger == nil {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	current, e := r.uaCapture.ledger.TryCurrent(ctx)
	if e != nil {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	var saved domain.UALedgerWatermark
	if e = tx.QueryRow(ctx, `SELECT ledger_watermark,ledger_digest FROM ua_activation WHERE id`).Scan(&saved.Sequence, &saved.Digest); e != nil {
		return e
	}
	if current != saved {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return nil
}
