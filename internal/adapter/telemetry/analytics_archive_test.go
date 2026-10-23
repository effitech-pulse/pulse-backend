package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestAnalyticsArchiveStrictEnvelope(t *testing.T) {
	valid := `{"points":[{"well_id":"42","timestamp":"2026-10-01T00:00:00Z","values":{"F_out":0,"Ia":null}}],"truncated":false,"resolution":"1 час · последнее событие канала"}`
	for _, tc := range []struct {
		name, body string
		good       bool
	}{{"valid", valid, true}, {"duplicate timestamps", strings.Replace(valid, `],"truncated"`, `,{"well_id":"42","timestamp":"2026-10-01T00:00:00Z","values":{}}],"truncated"`, 1), false}, {"null points", `{"points":null,"truncated":false,"resolution":"1 час · последнее событие канала"}`, false}, {"partial json", valid[:len(valid)-1], false}, {"missing", strings.Replace(valid, `,"truncated":false`, "", 1), false}, {"null", strings.Replace(valid, `"truncated":false`, `"truncated":null`, 1), false}, {"true", strings.Replace(valid, `"truncated":false`, `"truncated":true`, 1), false}, {"duplicate", strings.Replace(valid, `"truncated":false`, `"truncated":false,"truncated":false`, 1), false}, {"nested duplicate", strings.Replace(valid, `"F_out":0`, `"F_out":0,"F_out":1`, 1), false}, {"unknown channel", strings.Replace(valid, `"F_out":0`, `"other":0`, 1), false}, {"wrong well", strings.Replace(valid, `"well_id":"42"`, `"well_id":"43"`, 1), false}, {"grid", strings.Replace(valid, `T00:00:00Z`, `T00:01:00Z`, 1), false}, {"shape", strings.Replace(valid, `"F_out":0`, `"F_out":false`, 1), false}, {"quality null", strings.Replace(valid, `"values":`, `"quality":null,"values":`, 1), false}, {"unknown", strings.Replace(valid, `"points":`, `"extra":1,"points":`, 1), false}, {"resolution", strings.Replace(valid, `1 час · последнее событие канала`, `raw`, 1), false}, {"oversize", strings.Repeat(" ", 8<<20) + valid, false}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/telemetry" || r.URL.Query().Get("start") != "2026-09-30T23:00:00Z" {
					t.Errorf("wrong bounded route %s", r.URL)
				}
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			a := AnalyticsArchive{BaseURL: srv.URL, AllowedHosts: []string{"127.0.0.1"}, Profile: AnalyticsArchiveProfile}
			from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
			set, e := a.ReadComplete(context.Background(), domain.AnalyticsArchiveInput{WellID: "42", From: from, To: from.Add(24 * time.Hour)})
			if tc.good {
				if e != nil || len(set.Points) != 1 || *set.Points[0].Values["F_out"] != 0 {
					t.Fatal(set, e)
				}
			} else if e == nil || len(set.Points) > 0 {
				t.Fatal("incompatible source accepted", e)
			}
		})
	}
}
func TestAnalyticsArchiveUnknownProfilesAndTimeout(t *testing.T) {
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	in := domain.AnalyticsArchiveInput{WellID: "42", From: from, To: from.Add(time.Hour)}
	for _, a := range []AnalyticsArchive{{}, {Profile: "unknown"}, {Profile: AnalyticsArchiveProfile}} {
		if _, e := a.ReadComplete(context.Background(), in); e == nil {
			t.Fatal("unconfigured source is complete")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	a := AnalyticsArchive{BaseURL: srv.URL, AllowedHosts: []string{"127.0.0.1"}, Profile: AnalyticsArchiveProfile}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, e := a.ReadComplete(ctx, in); e == nil {
		t.Fatal("timeout accepted")
	}
}
func TestAnalyticsArchiveReviewedBoundProof(t *testing.T) {
	from := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := from.Add(31 * 24 * time.Hour)
	for _, count := range []int{746, 747} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var body strings.Builder
			body.WriteString(`{"points":[`)
			for i := range count {
				if i > 0 {
					body.WriteByte(',')
				}
				fmt.Fprintf(&body, `{"well_id":"42","timestamp":%q,"values":{"F_out":0}}`, from.Add(time.Duration(i-1)*time.Hour).Format(time.RFC3339))
			}
			body.WriteString(`],"truncated":false,"resolution":"1 час · последнее событие канала"}`)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body.String()) }))
			defer srv.Close()
			a := AnalyticsArchive{BaseURL: srv.URL, AllowedHosts: []string{"127.0.0.1"}, Profile: AnalyticsArchiveProfile}
			set, e := a.ReadComplete(context.Background(), domain.AnalyticsArchiveInput{WellID: "42", From: from, To: end})
			if count == 746 {
				if e != nil || len(set.Points) != 746 || set.CandidateCount != 746 {
					t.Fatal(set, e)
				}
			} else if e == nil {
				t.Fatal("746 proof exceeded")
			}
		})
	}
}
func TestAnalyticsArchiveRejectsDecodeAfterBodyDeadline(t *testing.T) {
	rawBody := `{"points":[{"well_id":"42","timestamp":"2026-10-01T00:00:00Z","values":{"F_out":0}}],"truncated":false,"resolution":"1 час · последнее событие канала"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, rawBody) }))
	defer srv.Close()
	a := AnalyticsArchive{BaseURL: srv.URL, AllowedHosts: []string{"127.0.0.1"}, Profile: AnalyticsArchiveProfile}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	raw, e := a.getAnalytics(ctx, "/v1/telemetry", nil)
	if e != nil || ctx.Err() != nil {
		t.Fatalf("body was not received before deadline: %v", e)
	}
	<-ctx.Done()
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	out, e := a.decodeComplete(ctx, domain.AnalyticsArchiveInput{WellID: "42", From: from, To: from.Add(time.Hour)}, raw)
	if !errors.Is(e, context.DeadlineExceeded) || out.Complete || len(out.Points) != 0 {
		t.Fatalf("late decode accepted complete=%v err=%v", out.Complete, e)
	}
}
