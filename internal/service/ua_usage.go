package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UAUsage struct {
	store                                UAUsageStore
	access                               *UAAccess
	limits                               domain.UAIngestLimits
	invalid, quota, headers, unavailable atomic.Uint64
}
type UAUsageHealth struct {
	InvalidActionRejected uint64 `json:"invalid_action_rejected"`
	QuotaRejected         uint64 `json:"quota_rejected"`
	HeaderDropped         uint64 `json:"header_dropped"`
	Unavailable           uint64 `json:"unavailable"`
}

func (s *UAUsage) HealthSnapshot() UAUsageHealth {
	return UAUsageHealth{s.invalid.Load(), s.quota.Load(), s.headers.Load(), s.unavailable.Load()}
}
func (s *UAUsage) NoteHeaderDrop() { s.headers.Add(1) }
func NewUAUsage(store UAUsageStore, opts UAOptions) (*UAUsage, error) {
	access, e := NewUAAccess(store, opts)
	if e != nil {
		return nil, e
	}
	limits, e := opts.IngestLimits.Bounded()
	if e != nil {
		return nil, e
	}
	return &UAUsage{store: store, access: access, limits: limits}, nil
}
func uaCollectionAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("UA token key must have32bytes")
	}
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	return cipher.NewGCM(block)
}
func sealUACollectionToken(key []byte, v domain.UACollectionToken) (string, error) {
	a, e := uaCollectionAEAD(key)
	if e != nil {
		return "", e
	}
	raw, e := json.Marshal(v)
	if e != nil {
		return "", e
	}
	nonce := make([]byte, a.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return "", e
	}
	out := base64.RawURLEncoding.EncodeToString(a.Seal(nonce, nonce, raw, []byte("ua-collection-v1")))
	if len(out) > 2048 {
		return "", domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return out, nil
}
func (s *UAUsage) sealCollectionToken(v domain.UACollectionToken) (string, error) {
	return sealUACollectionToken(s.access.cursorKey, v)
}
func (s *UAUsage) readCollectionToken(raw string) (domain.UACollectionToken, error) {
	fail := func() (domain.UACollectionToken, error) {
		return domain.UACollectionToken{}, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if len(raw) == 0 || len(raw) > 2048 {
		return fail()
	}
	a, e := uaCollectionAEAD(s.access.cursorKey)
	if e != nil {
		return fail()
	}
	b, e := base64.RawURLEncoding.Strict().DecodeString(raw)
	if e != nil || len(b) < a.NonceSize() {
		return fail()
	}
	plain, e := a.Open(nil, b[:a.NonceSize()], b[a.NonceSize():], []byte("ua-collection-v1"))
	if e != nil {
		return fail()
	}
	var v domain.UACollectionToken
	if json.Unmarshal(plain, &v) != nil {
		return fail()
	}
	digest, e := hex.DecodeString(v.SessionDigest)
	now := s.access.now().UTC().Unix()
	if e != nil || len(digest) != 32 || v.Purpose != "collection" || v.SubjectID <= 0 || v.Epoch <= 0 || v.Generation <= 0 || v.PolicyVersion == "" || v.CohortID == "" || v.IssuedAt > now || v.ExpiresAt-v.IssuedAt != 900 || v.ExpiresAt <= now || v.AppScope != "research" && v.AppScope != "cohort" || v.AppScope == "research" && v.CohortVersion != "" {
		return fail()
	}
	return v, nil
}
func (s *UAUsage) Ingest(ctx context.Context, in domain.UAIntentBatch) (domain.UAIngestResult, error) {
	scope, e := s.access.readScope(ctx)
	if e != nil {
		return domain.UAIngestResult{}, e
	}
	if scope.SessionDigest == "" {
		return domain.UAIngestResult{}, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if !s.access.policy.Approved {
		return domain.UAIngestResult{}, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	token, e := s.readCollectionToken(in.CollectionToken)
	if e != nil {
		return domain.UAIngestResult{}, e
	}
	if token.SubjectID != *scope.Principal.AccountID || token.Epoch != scope.Principal.Authorization.Epoch || token.SessionDigest != scope.SessionDigest || token.AppScope != scope.AppScope || token.CohortVersion != scope.CohortVersion {
		return domain.UAIngestResult{}, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if in.CatalogVersion != domain.UACatalogVersion {
		return domain.UAIngestResult{}, domain.UAErrorf(domain.Invalid, "unsupported_catalog")
	}
	if len(in.Events) < 1 || len(in.Events) > 20 {
		return domain.UAIngestResult{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	for _, event := range in.Events {
		if !uaUUID(event.EventID) || !uaUUID(event.IntentID) {
			return domain.UAIngestResult{}, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	scope.CollectionToken = token
	scope.IngestLimits = s.limits
	scope.Now = s.access.now().UTC()
	scope.Generation = token.Generation
	out, e := s.store.IngestUAIntents(ctx, scope, in)
	if e != nil {
		var limited *domain.UARateLimitError
		var ue *domain.UAError
		if errors.As(e, &limited) {
			s.quota.Add(1)
		} else if errors.As(e, &ue) && ue.Kind == domain.Unavailable {
			s.unavailable.Add(1)
		}
		return out, e
	}
	for _, v := range out.Rejected {
		if v.Code == "invalid_action" {
			s.invalid.Add(1)
		} else if v.Code == "quota_exceeded" {
			s.quota.Add(1)
		}
	}
	return out, nil
}

// ValidateRequestOrigin вызывается только явным route adapter; action задаётся серверным кодом.
func (s *UAUsage) ValidateRequestOrigin(ctx context.Context, token, intent string, action domain.UAActionID) (domain.UARequestOrigin, error) {
	if domain.ValidateUAAction(action, domain.UAUse) != nil || !uaUUID(intent) {
		return domain.UARequestOrigin{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	v, e := s.Ingest(ctx, domain.UAIntentBatch{CatalogVersion: domain.UACatalogVersion, CollectionToken: token, Events: []domain.UAIntentEvent{{EventID: intent, IntentID: intent, ActionID: action, Stage: domain.UAUse}}})
	if e != nil {
		return domain.UARequestOrigin{}, e
	}
	if len(v.Origins) != 1 {
		return domain.UARequestOrigin{}, domain.UAErrorf(domain.Limited, "quota_exceeded")
	}
	return v.Origins[0], nil
}

func (s *UAUsage) Summary(ctx context.Context, q domain.UAUsageQuery) (domain.UAUsageSummary, error) {
	if q.WindowDays == 0 {
		q.WindowDays = 28
	}
	if q.WindowDays != 7 && q.WindowDays != 28 && q.WindowDays != 90 || q.EmployeeID != nil && *q.EmployeeID <= 0 {
		return domain.UAUsageSummary{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	scope, e := s.access.readScope(ctx)
	if e != nil {
		return domain.UAUsageSummary{}, e
	}
	return s.store.ReadUAUsage(ctx, scope, q)
}

// RecordReadOutcome is called only by an explicit prepared-response adapter.
func (s *UAUsage) RecordReadOutcome(ctx context.Context, kind domain.UAOutcomeKind) {
	origin, ok := domain.CurrentUARequestOrigin(ctx)
	if !ok {
		return
	}
	scope, e := s.access.readScope(ctx)
	if e != nil {
		return
	}
	value := domain.UAOutcomeOrigin{IntentID: origin.IntentID, SubjectID: origin.SubjectID, Action: origin.ActionID, AcceptedAt: origin.AcceptedAt, CohortID: origin.CohortID, AppScope: origin.AppScope, CohortVersion: origin.CohortVersion, PolicyVersion: origin.PolicyVersion}
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	e = s.store.RecordUAReadOutcome(ctx, scope, domain.UASourceCapture{SourceKind: "read", SourceKey: fmt.Sprintf("%d:%s", origin.SubjectID, origin.IntentID), Action: origin.ActionID, Kind: kind, RecordedAt: s.access.now().UTC(), ActorKind: "personal", ActorAccountID: &origin.SubjectID, Origin: &value})
	if e != nil {
		s.unavailable.Add(1)
	}
}
