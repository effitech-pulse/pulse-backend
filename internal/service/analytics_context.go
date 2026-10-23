package service

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// AnalyticsTokens never authorizes an actor; callers must resolve current access.
type AnalyticsTokens interface {
	IssueContext(domain.AnalyticsContextClaims) (string, error)
	VerifyContext(string, domain.AnalyticsContextBinding, time.Time) (domain.AnalyticsExecutionPin, error)
	EncodeQueryCursor(domain.AnalyticsKeyset, domain.AnalyticsCursorBinding) (string, error)
	DecodeQueryCursor(string, domain.AnalyticsCursorBinding, time.Time) (domain.AnalyticsKeyset, error)
	EncodeBoardListCursor(domain.AnalyticsBoardListKey, domain.AnalyticsListBinding) (string, error)
	DecodeBoardListCursor(string, domain.AnalyticsListBinding, time.Time) (domain.AnalyticsBoardListKey, error)
	DecodeBoardListContinuation(string, domain.AnalyticsListBinding, time.Time) (domain.AnalyticsBoardListKey, time.Time, error)
	EncodeOptionsCursor(domain.AnalyticsOptionsKey, domain.AnalyticsOptionsBinding) (string, error)
	DecodeOptionsCursor(string, domain.AnalyticsOptionsBinding, time.Time) (domain.AnalyticsOptionsKey, error)
	DecodeOptionsContinuation(string, domain.AnalyticsOptionsBinding, time.Time) (domain.AnalyticsOptionsKey, time.Time, error)
}
type analyticsTokens struct{ secret []byte }

func NewAnalyticsTokens(secret []byte) (AnalyticsTokens, error) {
	if len(secret) < 32 {
		return nil, fmt.Errorf("analytics signing key must contain at least 32 bytes")
	}
	return &analyticsTokens{secret: bytes.Clone(secret)}, nil
}

const contextPurpose = "analytics-context:v1"
const queryPurpose = "analytics-query-cursor:v1"
const listPurpose = "analytics-list-cursor:v1"
const optionsPurpose = "analytics-options-cursor:v1"

func analyticsProblem(code string) error { return domain.NewError(domain.Kind(code), code) }
func analyticsDigest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (s *analyticsTokens) sign(purpose string, value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(purpose + "\x00" + payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}
func (s *analyticsTokens) verify(token, purpose string, out any) error {
	if len(token) > 32768 {
		return analyticsProblem("context_expired")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return analyticsProblem("context_expired")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return analyticsProblem("context_expired")
	}
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(purpose + "\x00" + parts[0]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return analyticsProblem("context_expired")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return analyticsProblem("context_expired")
	}
	if json.Unmarshal(raw, out) != nil {
		return analyticsProblem("context_expired")
	}
	return nil
}
func (s *analyticsTokens) IssueContext(c domain.AnalyticsContextClaims) (string, error) {
	if c.Pin.EvaluatedAt.IsZero() || !c.ExpiresAt.Equal(c.Pin.EvaluatedAt.Add(15*time.Minute)) {
		return "", analyticsProblem("context_expired")
	}
	return s.sign(contextPurpose, c)
}
func (s *analyticsTokens) VerifyContext(token string, b domain.AnalyticsContextBinding, now time.Time) (domain.AnalyticsExecutionPin, error) {
	var c domain.AnalyticsContextClaims
	if err := s.verify(token, contextPurpose, &c); err != nil {
		return c.Pin, err
	}
	if !now.Before(c.ExpiresAt) || c.Pin.EvaluatedAt.After(now) || !c.ExpiresAt.Equal(c.Pin.EvaluatedAt.Add(15*time.Minute)) {
		return domain.AnalyticsExecutionPin{}, analyticsProblem("context_expired")
	}
	if c.Binding.Actor != b.Actor || c.Binding.Namespace != b.Namespace || c.Binding.ScopeRevision != b.ScopeRevision || c.Binding.CohortVersion != b.CohortVersion {
		return domain.AnalyticsExecutionPin{}, analyticsProblem("scope_changed")
	}
	if c.Binding.Revision != b.Revision {
		return domain.AnalyticsExecutionPin{}, analyticsProblem("revision_conflict")
	}
	if c.Binding.CatalogRevision != b.CatalogRevision {
		return domain.AnalyticsExecutionPin{}, analyticsProblem("catalog_changed")
	}
	if c.Binding != b || c.Pin.DefinitionRevision != b.Revision {
		return domain.AnalyticsExecutionPin{}, analyticsProblem("context_expired")
	}
	return c.Pin, nil
}

type analyticsCursorEnvelope[T any, B any] struct {
	Key     T
	Binding B
}

func (s *analyticsTokens) EncodeQueryCursor(k domain.AnalyticsKeyset, b domain.AnalyticsCursorBinding) (string, error) {
	return s.sign(queryPurpose, analyticsCursorEnvelope[domain.AnalyticsKeyset, domain.AnalyticsCursorBinding]{k, b})
}
func (s *analyticsTokens) DecodeQueryCursor(t string, b domain.AnalyticsCursorBinding, n time.Time) (domain.AnalyticsKeyset, error) {
	var c analyticsCursorEnvelope[domain.AnalyticsKeyset, domain.AnalyticsCursorBinding]
	if e := s.verify(t, queryPurpose, &c); e != nil {
		return c.Key, e
	}
	// Expiry is issued with the cursor, never refreshed by a caller on decode.
	b.ExpiresAt = c.Binding.ExpiresAt
	if c.Binding != b || !n.Before(c.Binding.ExpiresAt) {
		return domain.AnalyticsKeyset{}, analyticsProblem("context_expired")
	}
	return c.Key, nil
}
func (s *analyticsTokens) EncodeBoardListCursor(k domain.AnalyticsBoardListKey, b domain.AnalyticsListBinding) (string, error) {
	return s.sign(listPurpose, analyticsCursorEnvelope[domain.AnalyticsBoardListKey, domain.AnalyticsListBinding]{k, b})
}
func (s *analyticsTokens) DecodeBoardListCursor(t string, b domain.AnalyticsListBinding, n time.Time) (domain.AnalyticsBoardListKey, error) {
	k, _, e := s.DecodeBoardListContinuation(t, b, n)
	return k, e
}

// DecodeBoardListContinuation returns the verified expiry for the next page.
func (s *analyticsTokens) DecodeBoardListContinuation(t string, b domain.AnalyticsListBinding, n time.Time) (domain.AnalyticsBoardListKey, time.Time, error) {
	var c analyticsCursorEnvelope[domain.AnalyticsBoardListKey, domain.AnalyticsListBinding]
	if e := s.verify(t, listPurpose, &c); e != nil {
		return domain.AnalyticsBoardListKey{}, time.Time{}, e
	}
	b.ExpiresAt = c.Binding.ExpiresAt
	if c.Binding != b || !n.Before(c.Binding.ExpiresAt) {
		return domain.AnalyticsBoardListKey{}, time.Time{}, analyticsProblem("context_expired")
	}
	return c.Key, c.Binding.ExpiresAt, nil
}
func (s *analyticsTokens) EncodeOptionsCursor(k domain.AnalyticsOptionsKey, b domain.AnalyticsOptionsBinding) (string, error) {
	return s.sign(optionsPurpose, analyticsCursorEnvelope[domain.AnalyticsOptionsKey, domain.AnalyticsOptionsBinding]{k, b})
}
func (s *analyticsTokens) DecodeOptionsCursor(t string, b domain.AnalyticsOptionsBinding, n time.Time) (domain.AnalyticsOptionsKey, error) {
	k, _, e := s.DecodeOptionsContinuation(t, b, n)
	return k, e
}

// DecodeOptionsContinuation returns only the signed, verified original expiry.
func (s *analyticsTokens) DecodeOptionsContinuation(t string, b domain.AnalyticsOptionsBinding, n time.Time) (domain.AnalyticsOptionsKey, time.Time, error) {
	var c analyticsCursorEnvelope[domain.AnalyticsOptionsKey, domain.AnalyticsOptionsBinding]
	if e := s.verify(t, optionsPurpose, &c); e != nil {
		return domain.AnalyticsOptionsKey{}, time.Time{}, e
	}
	b.List.ExpiresAt = c.Binding.List.ExpiresAt
	if c.Binding != b || !n.Before(c.Binding.List.ExpiresAt) {
		return domain.AnalyticsOptionsKey{}, time.Time{}, analyticsProblem("context_expired")
	}
	return c.Key, c.Binding.List.ExpiresAt, nil
}
