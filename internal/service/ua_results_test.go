package service

import (
	"context"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"strings"
	"testing"
)

type uaResultTestStore struct{ UAResultStore }

func TestUAResultSessionAndTokenBoundary(t *testing.T) {
	s, e := NewUAResults(&uaResultTestStore{}, UAOptions{AuthMode: "local", CursorKey: []byte(strings.Repeat("k", 32))})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Open(domain.WithSystemPrincipal(context.Background()), domain.UAOpenInput{OpenToken: "forged"}); e == nil {
		t.Fatal("system result reader")
	}
	for _, target := range []domain.UAOpenTarget{{Kind: "file_check", WellID: 1, CheckID: strings.Repeat("a", 32)}, {Kind: "file_check_review", WellID: 1, JobID: "q1_" + strings.Repeat("a", 32), ReviewRevision: 1}} {
		if e = domain.ValidateUAOpenTarget(target); e == nil {
			t.Fatal("noncanonical file identity")
		}
	}
}
