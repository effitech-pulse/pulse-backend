package dailyflow

import (
	"context"
	"testing"
	"time"
)

func TestDevDaily365AndPREPIsolation(t *testing.T) {
	p, e := NewDev(time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC))
	if e != nil {
		t.Fatal(e)
	}
	profile := p.Profile()
	if profile.StartDate != "2025-10-26" || profile.EndDate != "2026-10-25" || profile.CohortVersion != "dev100-v1" {
		t.Fatal(profile)
	}
	rows, e := p.Read(context.Background(), 2001, profile.StartDate, profile.EndDate)
	if e != nil || len(rows) != 365 {
		t.Fatal(len(rows), e)
	}
	if _, e = p.Read(context.Background(), 1, profile.StartDate, profile.EndDate); e == nil {
		t.Fatal("PREP binding accepted")
	}
	if _, e = NewDev(time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)); e == nil {
		t.Fatal("unclosed day accepted")
	}
}
