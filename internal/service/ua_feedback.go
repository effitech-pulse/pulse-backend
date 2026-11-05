package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *UAUsage) feedbackScope(ctx context.Context) (domain.UAScope, error) {
	if !s.access.policy.Approved {
		return domain.UAScope{}, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	return s.access.readScope(ctx)
}
func (s *UAUsage) SubmitFeedback(ctx context.Context, in domain.UAFeedbackInput) (domain.UAFeedbackReceipt, error) {
	in.Description = strings.TrimSpace(in.Description)
	if !uaUUID(in.RequestID) || !domain.UATaskText(in.Description, 1, 500) || (in.Category != "missing" && in.Category != "difficult" && in.Category != "remove") {
		return domain.UAFeedbackReceipt{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	feature := in.Feature == "new_feature"
	for _, f := range domain.UAFeatures() {
		feature = feature || in.Feature == f
	}
	if !feature {
		return domain.UAFeedbackReceipt{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if in.AllowContact {
		if in.ContactText == nil {
			return domain.UAFeedbackReceipt{}, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		contact := strings.TrimSpace(*in.ContactText)
		if !domain.UATaskText(contact, 1, 200) {
			return domain.UAFeedbackReceipt{}, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		in.ContactText = &contact
	} else {
		in.ContactText = nil
	}
	scope, e := s.feedbackScope(ctx)
	if e != nil {
		return domain.UAFeedbackReceipt{}, e
	}
	return s.store.SubmitUAFeedback(ctx, scope, in)
}

type uaFeedbackCursor struct {
	Actor, Epoch, Generation                         int64
	AppScope, CohortVersion, PolicyVersion, CohortID string
	Limit                                            int
	ID                                               int64
	At                                               time.Time
	Expires                                          int64
}

func (s *UAUsage) ListFeedback(ctx context.Context, q domain.UAFeedbackQuery) (domain.UAFeedbackPage, error) {
	var out domain.UAFeedbackPage
	var e error
	q.Limit, e = uaLimit(q.Limit)
	if e != nil {
		return out, e
	}
	scope, e := s.feedbackScope(ctx)
	if e != nil {
		return out, e
	}
	a, e := uaCollectionAEAD(s.access.cursorKey)
	if e != nil {
		return out, e
	}
	if q.Cursor != "" {
		fail := func() (domain.UAFeedbackPage, error) {
			return out, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
		}
		if len(q.Cursor) > 2048 {
			return fail()
		}
		raw, e := base64.RawURLEncoding.Strict().DecodeString(q.Cursor)
		if e != nil || len(raw) < a.NonceSize() {
			return fail()
		}
		payload, e := a.Open(nil, raw[:a.NonceSize()], raw[a.NonceSize():], []byte("ua-feedback-cursor-v1"))
		if e != nil {
			return fail()
		}
		var cur uaFeedbackCursor
		if json.Unmarshal(payload, &cur) != nil || cur.Actor != *scope.Principal.AccountID || cur.Epoch != scope.Principal.Authorization.Epoch || cur.AppScope != scope.AppScope || cur.CohortVersion != scope.CohortVersion || cur.PolicyVersion != scope.PolicyVersion || cur.Limit != q.Limit || cur.ID <= 0 || cur.Generation <= 0 || cur.CohortID == "" || cur.At.IsZero() || cur.Expires <= scope.Now.Unix() {
			return fail()
		}
		q.AfterID = cur.ID
		q.AfterAt = cur.At
		q.BoundCohort = cur.CohortID
		scope.Generation = cur.Generation
	}
	q.Cursor = ""
	out, e = s.store.ListUAFeedback(ctx, scope, q)
	if e != nil {
		return out, e
	}
	if out.AfterID != 0 {
		cur := uaFeedbackCursor{Actor: *scope.Principal.AccountID, Epoch: scope.Principal.Authorization.Epoch, Generation: out.Generation, AppScope: scope.AppScope, CohortVersion: scope.CohortVersion, PolicyVersion: scope.PolicyVersion, CohortID: out.CohortID, Limit: q.Limit, ID: out.AfterID, At: out.AfterAt, Expires: scope.Now.Add(30 * time.Minute).Unix()}
		raw, e := json.Marshal(cur)
		if e != nil {
			return out, e
		}
		nonce := make([]byte, a.NonceSize())
		if _, e = rand.Read(nonce); e != nil {
			return out, e
		}
		token := base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, raw, []byte("ua-feedback-cursor-v1")))
		out.NextCursor = &token
	}
	return out, nil
}
func (s *UAUsage) CloseFeedback(ctx context.Context, id int64, in domain.UAFeedbackCloseInput) (domain.UAFeedbackCloseReceipt, error) {
	if id <= 0 || !uaUUID(in.RequestID) {
		return domain.UAFeedbackCloseReceipt{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	scope, e := s.feedbackScope(ctx)
	if e != nil {
		return domain.UAFeedbackCloseReceipt{}, e
	}
	return s.store.CloseUAFeedback(ctx, scope, id, in)
}
