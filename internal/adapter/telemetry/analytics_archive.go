package telemetry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// AnalyticsArchiveProfile — operator attestation reviewed deployment, не remote version.
// Source pulse-data e38a978a1c25c4302bf9c5875ebb1a18dab87d6f:
// server.py sha256 5ca8b84f92f1103dae7f731b5019a8563eddaaac58c33a5761550858e08fd2f7
// archive.py sha256 3451fb9ae41ea74b9454cc76de93f3aeae8c77bf29cb6c91f56950b70e8ea713
// fleet.py sha256 c3f52f9fdbb342d82b8409f6be235bdf6a38f20548eaea91b7420373443bf6ef
const AnalyticsArchiveProfile = domain.AnalyticsArchiveManifest

var analyticsArchiveChannels = domain.AnalyticsArchiveChannels()

type AnalyticsArchive struct {
	BaseURL      string
	AllowedHosts []string
	Profile      string
}

func (a AnalyticsArchive) Available() bool {
	if a.Profile != AnalyticsArchiveProfile || a.BaseURL == "" || len(a.AllowedHosts) == 0 {
		return false
	}
	u, e := AllowedURL(a.BaseURL, a.AllowedHosts)
	return e == nil && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Scheme == "http" || u.Scheme == "https")
}

// SourceVersion раскрывает только digest адреса/manifest; URL и credentials не выходят.
func (a AnalyticsArchive) SourceVersion() string {
	sum := sha256.Sum256([]byte(a.Profile + "\n" + strings.TrimRight(a.BaseURL, "/")))
	return a.Profile + ":" + hex.EncodeToString(sum[:])
}
func archiveIncomplete() error { return domain.NewError(domain.Invalid, "incomplete_source") }
func (a AnalyticsArchive) getAnalytics(ctx context.Context, path string, query url.Values) ([]byte, error) {
	if !a.Available() {
		return nil, domain.NewError(domain.Unavailable, "archive_profile_unverified")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	u, e := AllowedURL(strings.TrimRight(a.BaseURL, "/")+path, a.AllowedHosts)
	if e != nil {
		return nil, domain.NewError(domain.Unavailable, "archive_not_configured")
	}
	u.RawQuery = query.Encode()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if e != nil {
		return nil, e
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, domain.NewError(domain.Unavailable, "source_unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, domain.NewError(domain.Unavailable, "source_unavailable")
	}
	raw, e := io.ReadAll(io.LimitReader(res.Body, 8<<20+1))
	if e != nil {
		return nil, domain.NewError(domain.Unavailable, "source_unavailable")
	}
	if len(raw) > 8<<20 {
		return nil, archiveIncomplete()
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	return raw, nil
}

// strictArchiveJSON запрещает duplicate keys на любом уровне и trailing documents.
func strictArchiveJSON(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 8 {
			return archiveIncomplete()
		}
		token, e := d.Token()
		if e != nil {
			return e
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return e
				}
				key, ok := k.(string)
				if !ok || seen[key] {
					return archiveIncomplete()
				}
				seen[key] = true
				if e = walk(depth + 1); e != nil {
					return e
				}
			}
		case '[':
			for d.More() {
				if e = walk(depth + 1); e != nil {
					return e
				}
			}
		default:
			return archiveIncomplete()
		}
		_, e = d.Token()
		return e
	}
	if e := walk(0); e != nil {
		return archiveIncomplete()
	}
	if _, e := d.Token(); e != io.EOF {
		return archiveIncomplete()
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e := d.Decode(out); e != nil {
		return archiveIncomplete()
	}
	return nil
}
func (a AnalyticsArchive) Bounds(ctx context.Context, well string) (domain.TelemetryBounds, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, e := a.getAnalytics(ctx, "/v1/bounds", url.Values{"well_id": {well}})
	if e != nil {
		return domain.TelemetryBounds{}, e
	}
	var wire struct {
		Start json.RawMessage `json:"start"`
		End   json.RawMessage `json:"end"`
	}
	if strictArchiveJSON(raw, &wire) != nil || len(wire.Start) == 0 || len(wire.End) == 0 {
		return domain.TelemetryBounds{}, archiveIncomplete()
	}
	var b domain.TelemetryBounds
	if json.Unmarshal(raw, &b) != nil || (b.Start == nil) != (b.End == nil) {
		return b, archiveIncomplete()
	}
	if b.Start != nil && b.Start.After(*b.End) {
		return b, archiveIncomplete()
	}
	if e = ctx.Err(); e != nil {
		return domain.TelemetryBounds{}, e
	}
	return b, nil
}
func (a AnalyticsArchive) ReadComplete(ctx context.Context, in domain.AnalyticsArchiveInput) (domain.AnalyticsTelemetryInputSet, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	empty := domain.AnalyticsTelemetryInputSet{}
	if !in.From.Before(in.To) || in.To.Sub(in.From) > 31*24*time.Hour || !in.From.Equal(in.From.Truncate(time.Hour)) || !in.To.Equal(in.To.Truncate(time.Hour)) || in.To.After(time.Now()) {
		return empty, archiveIncomplete()
	}
	n, e := strconv.ParseInt(in.WellID, 10, 64)
	if e != nil || strconv.FormatInt(n, 10) != in.WellID {
		return empty, archiveIncomplete()
	}
	start := in.From.Add(-time.Hour)
	raw, e := a.getAnalytics(ctx, "/v1/telemetry", url.Values{"well_id": {in.WellID}, "start": {start.UTC().Format(time.RFC3339Nano)}, "end": {in.To.UTC().Format(time.RFC3339Nano)}})
	if e != nil {
		return empty, e
	}

	return a.decodeComplete(ctx, in, raw)
}

// decodeComplete keeps non-cancellable JSON work inside the source deadline gate.
func (a AnalyticsArchive) decodeComplete(ctx context.Context, in domain.AnalyticsArchiveInput, raw []byte) (domain.AnalyticsTelemetryInputSet, error) {
	empty := domain.AnalyticsTelemetryInputSet{}
	n, _ := strconv.ParseInt(in.WellID, 10, 64)
	start := in.From.Add(-time.Hour)
	var wire struct {
		Points     json.RawMessage `json:"points"`
		Truncated  *bool           `json:"truncated"`
		Resolution *string         `json:"resolution"`
	}
	if strictArchiveJSON(raw, &wire) != nil || wire.Truncated == nil || *wire.Truncated || wire.Resolution == nil || len(wire.Points) == 0 || wire.Points[0] != '[' {
		return empty, archiveIncomplete()
	}
	expected := "1 час · последнее событие канала"
	if n >= -900099 && n <= -900000 {
		expected = "1 час"
	}
	if *wire.Resolution != expected {
		return empty, archiveIncomplete()
	}
	var points []struct {
		WellID    *string              `json:"well_id"`
		Timestamp *time.Time           `json:"timestamp"`
		Values    *map[string]*float64 `json:"values"`
		Quality   json.RawMessage      `json:"quality"`
	}
	if strictArchiveJSON(wire.Points, &points) != nil || len(points) > 746 {
		return empty, archiveIncomplete()
	}
	out := domain.AnalyticsTelemetryInputSet{Complete: true, ArchiveBytes: int64(len(raw)), CandidateCount: int64(len(points)), From: in.From, To: in.To, SourceVersion: a.SourceVersion(), Points: []domain.AnalyticsTelemetryPoint{}}
	if e := ctx.Err(); e != nil {
		return empty, e
	}
	var previous time.Time
	for _, p := range points {
		if p.WellID == nil || *p.WellID != in.WellID || p.Timestamp == nil || p.Values == nil || len(*p.Values) > 13 {
			return empty, archiveIncomplete()
		}
		tm := *p.Timestamp
		if !tm.Equal(tm.Truncate(time.Hour)) || tm.Before(start) || tm.After(in.To) || (!previous.IsZero() && !tm.After(previous)) {
			return empty, archiveIncomplete()
		}
		previous = tm
		for key := range *p.Values {
			if !slices.Contains(analyticsArchiveChannels, key) {
				return empty, archiveIncomplete()
			}
		}
		quality := ""
		if len(p.Quality) > 0 {
			if bytes.Equal(p.Quality, []byte("null")) || json.Unmarshal(p.Quality, &quality) != nil {
				return empty, archiveIncomplete()
			}
		}
		measurement := domain.Measurement{WellID: *p.WellID, Timestamp: tm, Values: *p.Values, Quality: quality}
		b, e := json.Marshal(measurement)
		if e != nil {
			return empty, archiveIncomplete()
		}
		out.InputBytes += int64(len(b))
		out.Points = append(out.Points, domain.AnalyticsTelemetryPoint{Measurement: measurement, Source: "archive", Units: "engineering"})
	}
	if e := ctx.Err(); e != nil {
		return empty, e
	}
	return out, nil
}

// SupportedChannels возвращает копию source allowlist без per-well availability promise.
func (a AnalyticsArchive) SupportedChannels() []string {
	if !a.Available() {
		return nil
	}
	return slices.Clone(analyticsArchiveChannels)
}
