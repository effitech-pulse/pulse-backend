package service

import (
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestAnalyticsContextTokenRejectsTamperAndRebinding(t *testing.T) {
	signer, err := NewAnalyticsTokens([]byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	binding := domain.AnalyticsContextBinding{Actor: "account:1", Namespace: "account", BoardID: "board", Revision: "1", ScopeRevision: "scope", CohortVersion: "v1", CatalogRevision: "catalog"}
	pin := domain.AnalyticsExecutionPin{DefinitionRevision: "1", EvaluatedAt: now}
	token, err := signer.IssueContext(domain.AnalyticsContextClaims{Binding: binding, Pin: pin, ExpiresAt: now.Add(15 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := signer.VerifyContext(token, binding, now)
	if err != nil || !got.EvaluatedAt.Equal(now) {
		t.Fatal(got, err)
	}
	for _, change := range []func(*domain.AnalyticsContextBinding){
		func(b *domain.AnalyticsContextBinding) { b.Actor = "account:2" },
		func(b *domain.AnalyticsContextBinding) { b.Namespace = "legacy_workspace" },
		func(b *domain.AnalyticsContextBinding) { b.BoardID = "other" },
		func(b *domain.AnalyticsContextBinding) { b.Revision = "2" },
		func(b *domain.AnalyticsContextBinding) { b.ScopeRevision = "other" },
		func(b *domain.AnalyticsContextBinding) { b.CohortVersion = "other" },
		func(b *domain.AnalyticsContextBinding) { b.CatalogRevision = "other" },
	} {
		bad := binding
		change(&bad)
		if _, err = signer.VerifyContext(token, bad, now); err == nil {
			t.Fatal("accepted rebinding", bad)
		}
	}
	if _, err = signer.VerifyContext(token+"x", binding, now); err == nil {
		t.Fatal("tamper accepted")
	}
	if _, err = signer.VerifyContext(token, binding, now.Add(16*time.Minute)); err == nil {
		t.Fatal("expiry accepted")
	}
}
func TestAnalyticsCursorPurposeQueryAndRotation(t *testing.T) {
	signer, _ := NewAnalyticsTokens([]byte(strings.Repeat("a", 32)))
	rotated, _ := NewAnalyticsTokens([]byte(strings.Repeat("b", 32)))
	now := time.Now().UTC()
	binding := domain.AnalyticsCursorBinding{Context: domain.AnalyticsContextBinding{Actor: "a"}, WidgetID: "w", ContextDigest: "context", QueryDigest: "query", ExpiresAt: now.Add(time.Minute)}
	key := domain.AnalyticsKeyset{Values: []domain.AnalyticsKeyValue{{Kind: "id", String: "9007199254740993"}}}
	token, err := signer.EncodeQueryCursor(key, binding)
	if err != nil {
		t.Fatal(err)
	}
	got, err := signer.DecodeQueryCursor(token, binding, now)
	if err != nil || got.Values[0].String != key.Values[0].String {
		t.Fatal(got, err)
	}
	changed := binding
	changed.QueryDigest = "changed"
	if _, err = signer.DecodeQueryCursor(token, changed, now); err == nil {
		t.Fatal("query changed")
	}
	if _, err = rotated.DecodeQueryCursor(token, binding, now); err == nil {
		t.Fatal("rotation accepted")
	}
	if _, err = signer.VerifyContext(token, binding.Context, now); err == nil {
		t.Fatal("query as context")
	}
	list := domain.AnalyticsListBinding{Actor: "a", ExpiresAt: binding.ExpiresAt}
	if _, err = signer.DecodeBoardListCursor(token, list, now); err == nil {
		t.Fatal("query as list")
	}
	if _, err = signer.DecodeOptionsCursor(token, domain.AnalyticsOptionsBinding{List: list}, now); err == nil {
		t.Fatal("query as options")
	}
}

func TestAnalyticsOptionsCursorBindsScopeCatalogAndSearch(t *testing.T) {
	signer, _ := NewAnalyticsTokens([]byte(strings.Repeat("a", 32)))
	now := time.Now().UTC()
	binding := domain.AnalyticsOptionsBinding{List: domain.AnalyticsListBinding{Actor: "account:1", Namespace: "account", ScopeRevision: "scope", CohortVersion: "cohort", ExpiresAt: now.Add(time.Minute)}, CatalogRevision: "catalog", RequestDigest: "field:well.id:searchA"}
	token, err := signer.EncodeOptionsCursor(domain.AnalyticsOptionsKey{ID: "9007199254740993"}, binding)
	if err != nil {
		t.Fatal(err)
	}
	key, err := signer.DecodeOptionsCursor(token, binding, now)
	if err != nil || key.ID != "9007199254740993" {
		t.Fatal(key, err)
	}
	for _, change := range []func(*domain.AnalyticsOptionsBinding){func(b *domain.AnalyticsOptionsBinding) { b.List.ScopeRevision = "shrunk" }, func(b *domain.AnalyticsOptionsBinding) { b.CatalogRevision = "new" }, func(b *domain.AnalyticsOptionsBinding) { b.RequestDigest = "searchB" }} {
		bad := binding
		change(&bad)
		if _, err = signer.DecodeOptionsCursor(token, bad, now); err == nil {
			t.Fatal("rebound options")
		}
	}
	if _, err = signer.DecodeOptionsCursor(token, binding, now.Add(time.Minute)); err == nil {
		t.Fatal("expired options")
	}
	if _, err = signer.DecodeBoardListCursor(token, binding.List, now); err == nil {
		t.Fatal("options as list")
	}
	list, err := signer.EncodeBoardListCursor(domain.AnalyticsBoardListKey{UpdatedAt: now, ID: "board"}, binding.List)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = signer.DecodeBoardListCursor(list, binding.List, now); err != nil {
		t.Fatal(err)
	}
	if _, err = signer.DecodeOptionsCursor(list, binding, now); err == nil {
		t.Fatal("list as options")
	}
}
