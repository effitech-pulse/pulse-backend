package integration

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"sort"
	"strconv"
	"time"
)

// All capacity helpers are test-only. They do not change application budgets or source identity.
func capacityDSNAllowed(raw string) bool {
	return standSeedDSNAllowed(raw, "/pulse_standseed_capacity_test")
}
func capacityLoopback(raw string) (string, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("exact native loopback origin required")
	}
	port, e := strconv.Atoi(u.Port())
	if e != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("bounded native loopback port required")
	}
	return net.JoinHostPort("127.0.0.1", u.Port()), nil
}

type capacityPage struct {
	SourceProfileVersion     int        `json:"source_profile_version"`
	CursorBefore             *time.Time `json:"cursor_before,omitempty"`
	Since                    string     `json:"since"`
	CursorAfter              *time.Time `json:"cursor_after,omitempty"`
	HTTPStatus               int        `json:"http_status"`
	BodyBytes                int64      `json:"body_bytes"`
	BodySHA256               string     `json:"body_sha256"`
	FetchMS                  float64    `json:"fetch_ms"`
	CommitMS                 float64    `json:"commit_ms"`
	CycleMS                  float64    `json:"cycle_ms"`
	InputRows                int        `json:"input_rows"`
	IndependentlyHashChecked int        `json:"independently_hash_checked"`
	Accepted                 int        `json:"accepted"`
	Duplicates               int        `json:"duplicates"`
	Rejected                 int        `json:"rejected"`
	ErrorCode                string     `json:"error_code,omitempty"`
}

func capacityP95(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	a := append([]float64(nil), v...)
	sort.Float64s(a)
	return a[int(math.Ceil(.95*float64(len(a))))-1]
}
func capacityPerformance(pages []capacityPage, newRows int64, seconds float64) []string {
	why := []string{}
	if newRows < 30000 {
		why = append(why, "new_rows")
	}
	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) || float64(newRows)/seconds < 250 {
		why = append(why, "net_rate")
	}
	fetch, commit := []float64{}, []float64{}
	for _, p := range pages {
		fetch = append(fetch, p.FetchMS)
		commit = append(commit, p.CommitMS)
		if p.ErrorCode != "" {
			why = append(why, "page_error")
		}
		if p.BodyBytes <= 0 || p.BodyBytes >= 6*1024*1024 {
			why = append(why, "body_size")
		}
	}
	if len(pages) == 0 {
		why = append(why, "no_pages")
	}
	if capacityP95(fetch) >= 15000 {
		why = append(why, "fetch_p95")
	}
	if capacityP95(commit) >= 4000 {
		why = append(why, "commit_p95")
	}
	return why
}

type capacityDiskForecast struct {
	OperationalProjectedBytes  int64   `json:"operational_projected_bytes"`
	UpstreamProjectedBytes     int64   `json:"upstream_projected_bytes"`
	CopiesWithinCap            bool    `json:"copies_within_6gib_cap"`
	TransientKeysPerCopy       int64   `json:"transient_keys_per_copy"`
	OperationalBytesPerRow     float64 `json:"operational_bytes_per_row"`
	UpstreamPostACKBytesPerRow float64 `json:"upstream_post_ack_bytes_per_row"`
	FixedTablesBytes           int64   `json:"fixed_tables_bytes"`
	RequiredBytes              int64   `json:"required_bytes"`
	FreshFreeBytes             int64   `json:"fresh_free_bytes"`
	ActualBackupBytes          int64   `json:"actual_backup_bytes"`
	Fits                       bool    `json:"fits"`
}

func capacityForecast(opRows, upRows, opDelta, upDelta, fixed, backup, free int64) (capacityDiskForecast, error) {
	f := capacityDiskForecast{TransientKeysPerCopy: 4296000, FixedTablesBytes: fixed, FreshFreeBytes: free, ActualBackupBytes: backup}
	if opRows <= 0 || upRows <= 0 || opDelta < 0 || upDelta < 0 || fixed < 0 || backup <= 0 || free <= 0 {
		return f, fmt.Errorf("measured positive row/disk evidence required")
	}
	f.OperationalBytesPerRow = float64(opDelta) / float64(opRows)
	f.UpstreamPostACKBytesPerRow = float64(upDelta) / float64(upRows)
	scaled := math.Ceil(1.35*(f.OperationalBytesPerRow+f.UpstreamPostACKBytesPerRow)*4296000 + 1.35*float64(fixed))
	reserve := int64(2*(1<<30) + 2*(512<<20) + 2*(1<<30) + 8*(1<<30))
	if backup > math.MaxInt64-reserve || math.IsInf(scaled, 0) || scaled >= float64(math.MaxInt64-backup-reserve) {
		return f, fmt.Errorf("forecast overflow")
	}
	f.RequiredBytes = int64(scaled) + backup + reserve
	f.OperationalProjectedBytes = int64(math.Ceil(f.OperationalBytesPerRow * 4296000))
	f.UpstreamProjectedBytes = int64(math.Ceil(f.UpstreamPostACKBytesPerRow * 4296000))
	f.CopiesWithinCap = f.OperationalProjectedBytes <= 6*(1<<30) && f.UpstreamProjectedBytes <= 6*(1<<30)
	f.Fits = free >= f.RequiredBytes && f.CopiesWithinCap
	return f, nil
}

func capacityProgressAccounted(before, after capacitySnapshot, pages []capacityPage) bool {
	if before.Cursor == nil || after.Cursor == nil || after.SourceProfile != before.SourceProfile || after.SourceConfigSHA256 != before.SourceConfigSHA256 {
		return false
	}
	expected := before.Cursor
	var accepted int64
	for _, page := range pages {
		accepted += int64(page.Accepted)
		if page.CursorAfter != nil {
			expected = page.CursorAfter
		}
	}
	return after.OperationalRows-before.OperationalRows == accepted && after.Cursor.Equal(*expected)
}
