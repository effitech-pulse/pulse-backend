package service

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaUsageTestStore struct{ UAUsageStore }

func TestUAIngestSessionAndEnvelopeBoundary(t *testing.T) {
	s, e := NewUAUsage(&uaUsageTestStore{}, UAOptions{AuthMode: "local", CursorKey: bytes.Repeat([]byte{'k'}, 32)})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Ingest(domain.WithSystemPrincipal(context.Background()), domain.UAIntentBatch{CatalogVersion: domain.UACatalogVersion, CollectionToken: "forged", Events: []domain.UAIntentEvent{{EventID: "00000000-0000-4000-8000-000000000001", IntentID: "00000000-0000-4000-8000-000000000002", ActionID: "wells.apply_query", Stage: domain.UAUse}}}); e == nil {
		t.Fatal("system ingestion")
	}
	if _, e = NewUAUsage(&uaUsageTestStore{}, UAOptions{AuthMode: "local", IngestLimits: domain.UAIngestLimits{AccountEventsPerDay: 2001}}); e == nil {
		t.Fatal("expanded capacity")
	}
}
func TestUATokenSessionEpochPolicyGenerationAndExpiry(t *testing.T) {
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	key := bytes.Repeat([]byte{'k'}, 32)
	s, e := NewUAUsage(&uaUsageTestStore{}, UAOptions{AuthMode: "local", CursorKey: key, Now: func() time.Time { return now }})
	if e != nil {
		t.Fatal(e)
	}
	token := domain.UACollectionToken{Purpose: "collection", CohortID: "pilot", SubjectID: 1, Epoch: 2, SessionDigest: strings.Repeat("a", 64), PolicyVersion: "p1", Generation: 3, AppScope: "research", IssuedAt: now.Unix(), ExpiresAt: now.Add(15 * time.Minute).Unix()}
	raw, e := s.sealCollectionToken(token)
	if e != nil {
		t.Fatal(e)
	}
	decoded, e := s.readCollectionToken(raw)
	if e != nil || decoded != token {
		t.Fatal(decoded, e)
	}
	now = now.Add(15 * time.Minute)
	if _, e = s.readCollectionToken(raw); e == nil {
		t.Fatal("expired token")
	}
	if _, e = s.readCollectionToken(raw + "x"); e == nil {
		t.Fatal("corrupt token")
	}
}

func TestUAIngestHealthHasOnlyBoundedCounters(t *testing.T) {
	s, e := NewUAUsage(&uaUsageTestStore{}, UAOptions{AuthMode: "local"})
	if e != nil {
		t.Fatal(e)
	}
	s.NoteHeaderDrop()
	raw, e := json.Marshal(s.HealthSnapshot())
	if e != nil {
		t.Fatal(e)
	}
	if string(raw) != `{"invalid_action_rejected":0,"quota_rejected":0,"header_dropped":1,"unavailable":0}` {
		t.Fatal("unexpected health dimensions")
	}
}
