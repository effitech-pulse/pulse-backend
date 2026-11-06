package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UAResults struct {
	store UAResultStore
	pager *UATasks
}

func NewUAResults(store UAResultStore, opts UAOptions) (*UAResults, error) {
	pager, e := NewUATasks(store, opts)
	if e != nil {
		return nil, e
	}
	return &UAResults{store: store, pager: pager}, nil
}
func (s *UAResults) token(scope domain.UAScope, loc domain.UAResultLocator, purpose string) (string, error) {
	value := domain.UAResultToken{AppScope: scope.AppScope, CohortVersion: scope.CohortVersion, Purpose: purpose, ActorID: *scope.Principal.AccountID, Epoch: scope.Principal.Authorization.Epoch, Generation: scope.Generation, Expires: scope.Now.Add(30 * time.Minute).Unix(), Locator: loc}
	raw, e := json.Marshal(value)
	if e != nil {
		return "", e
	}
	nonce := make([]byte, s.pager.aead.NonceSize())
	if _, e = io.ReadFull(rand.Reader, nonce); e != nil {
		return "", e
	}
	return base64.RawURLEncoding.EncodeToString(s.pager.aead.Seal(nonce, nonce, raw, []byte("ua-result-v1"))), nil
}
func (s *UAResults) List(ctx context.Context, q domain.UAResultQuery) (domain.UAResultPage, error) {
	out := domain.UAResultPage{Items: []domain.UAResultSummary{}}
	var e error
	q.Limit, e = uaLimit(q.Limit)
	if e != nil {
		return out, e
	}
	if q.WindowDays == 0 {
		q.WindowDays = 28
	}
	if q.View != "self" && q.View != "manager" || q.View == "self" && q.EmployeeID != nil || q.View == "manager" && (q.EmployeeID == nil || *q.EmployeeID <= 0) || q.WindowDays != 7 && q.WindowDays != 28 && q.WindowDays != 90 || q.TaskID != nil && *q.TaskID <= 0 {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	raw := q.Cursor
	q.Cursor = ""
	q.BeforeAt = nil
	q.BeforeKey = ""
	scope, cur, e := s.pager.pageScope(ctx, "results", q, raw)
	if e != nil {
		return out, e
	}
	if cur.ID != 0 {
		parts := strings.SplitN(cur.Date, "|", 2)
		if len(parts) != 2 {
			return out, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
		}
		at, e := time.Parse(time.RFC3339Nano, parts[0])
		if e != nil {
			return out, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
		}
		q.BeforeAt = &at
		q.BeforeKey = parts[1]
	}
	rows, e := s.store.ListUAResults(ctx, scope, q)
	if e != nil {
		return out, e
	}
	for _, row := range rows.Items {
		v := row.Summary
		v.ResultToken, e = s.token(scope, row.Locator, "result")
		if e != nil {
			return out, e
		}
		v.OpenToken, e = s.token(scope, row.Locator, "open")
		if e != nil {
			return out, e
		}
		out.Items = append(out.Items, v)
	}
	if rows.More && len(rows.Items) > 0 {
		last := rows.Items[len(rows.Items)-1]
		out.NextCursor, e = s.pager.seal(cur, 1, last.RecordedAt.UTC().Format(time.RFC3339Nano)+"|"+last.Key)
	}
	return out, e
}
func (s *UAResults) Open(ctx context.Context, in domain.UAOpenInput) (domain.UAOpenTarget, error) {
	scope, e := s.pager.access.readScope(ctx)
	if e != nil {
		return domain.UAOpenTarget{}, e
	}
	if !s.pager.access.policy.Approved {
		return domain.UAOpenTarget{}, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	scope.Now = s.pager.access.now().UTC()
	scope.TokenKey = s.pager.access.cursorKey
	if len(in.OpenToken) == 0 || len(in.OpenToken) > 2048 {
		return domain.UAOpenTarget{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return s.store.OpenUAResult(ctx, scope, in)
}
