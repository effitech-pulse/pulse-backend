package domain

import (
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"
)

func TestStandSeedContentFixture(t *testing.T) {
	raw, e := os.ReadFile("testdata/stand_seed_content_v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var fixture struct {
		Target string              `json:"target_id"`
		Recipe string              `json:"recipe_sha256"`
		Well   int64               `json:"well_id"`
		At     time.Time           `json:"measured_at"`
		Values map[string]*float64 `json:"values"`
		Bytes  string              `json:"expected_bytes_hex"`
		Digest string              `json:"expected_sha256"`
	}
	if e = json.Unmarshal(raw, &fixture); e != nil {
		t.Fatal(e)
	}
	b, e := standSeedContentBytes(fixture.Target, fixture.Recipe, fixture.Well, fixture.At, fixture.Values, "")
	if e != nil {
		t.Fatal(e)
	}
	if hex.EncodeToString(b) != fixture.Bytes {
		t.Fatal("binary wire drift")
	}
	got, e := StandSeedContentSHA256(fixture.Target, fixture.Recipe, fixture.Well, fixture.At, fixture.Values, "")
	if e != nil || got != fixture.Digest {
		t.Fatal("cross-language digest mismatch", got, e)
	}
	marker := 9999.
	fixture.Values["R_izol"] = &marker
	if got, e = StandSeedContentSHA256(fixture.Target, fixture.Recipe, fixture.Well, fixture.At, fixture.Values, ""); e != nil || got != fixture.Digest {
		t.Fatal("sentinel not cleaned before hash")
	}
	for _, kind := range []string{"missing", "unknown", "nan", "quality", "submicrosecond"} {
		t.Run(kind, func(t *testing.T) {
			values := map[string]*float64{}
			for k, v := range fixture.Values {
				values[k] = v
			}
			at := fixture.At
			quality := ""
			switch kind {
			case "missing":
				delete(values, "Ia")
			case "unknown":
				values["risk"] = nil
			case "nan":
				n := math.NaN()
				values["Ia"] = &n
			case "quality":
				quality = "{}"
			case "submicrosecond":
				at = at.Add(time.Nanosecond)
			}
			if _, e := StandSeedContentSHA256(fixture.Target, fixture.Recipe, fixture.Well, at, values, quality); e == nil {
				t.Fatal("invalid row accepted")
			}
		})
	}
}

func TestStandSeedSourcePreparation(t *testing.T) {
	s := TelemetrySource{ID: "stand-source", ProfileVersion: 7, Status: "paused", Kind: "json_pull", Endpoint: "http://stand-data:8092/v1/stream", WellIdentity: "unitek", RecordsPath: "points", WellField: "well_id", TimeField: "timestamp", IntervalSeconds: 60, Mappings: StandSeedMappings()}
	preview, e := PreviewStandSeedSource(s)
	if e != nil || preview.Before.ProfileVersion != 7 || preview.After.ProfileVersion != 8 || preview.After.Status != "running" || preview.Preparation.PreviousConfigSHA256 == preview.ConfigSHA256 {
		t.Fatal("exact before/after preparation required", e)
	}
	if s.Status != "paused" || s.ProfileVersion != 7 {
		t.Fatal("preview mutated source")
	}
	changed := s
	changed.Status = "running"
	if _, e = PreviewStandSeedSource(changed); e == nil {
		t.Fatal("running source accepted")
	}
	changed = s
	changed.Mappings = append([]Mapping(nil), s.Mappings...)
	changed.Mappings[6].Unit = "Ом"
	if _, e = PreviewStandSeedSource(changed); e == nil {
		t.Fatal("wrong physical units accepted")
	}
	changed = s
	changed.LastMeasured = new(time.Time)
	if _, e = PreviewStandSeedSource(changed); e == nil {
		t.Fatal("consumed source accepted")
	}
}

func TestStandSeedRetentionSevenDaysAndTwelveHourPause(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 15, 45, 0, 0, time.UTC)
	epoch := t0.Add(-90 * 24 * time.Hour)
	if StandSeedRetentionEligible(t0.Add(-24*time.Hour), epoch, t0.Add(time.Hour)) {
		t.Fatal("original45minute hour removed as minute")
	}
	if !StandSeedRetentionEligible(t0.Add(-24*time.Hour+15*time.Minute), epoch, t0.Add(time.Hour)) {
		t.Fatal("UTC00 incorrectly preserved instead of epoch hour")
	}
	if StandSeedRetentionEligible(t0.Add(-24*time.Hour+time.Minute), epoch, t0.Add(time.Minute)) {
		t.Fatal("exact24hour boundary removed")
	}
	initial := []time.Time{}
	for at := epoch; at.Before(t0.Add(-24 * time.Hour)); at = at.Add(time.Hour) {
		initial = append(initial, at)
	}
	for at := t0.Add(-24 * time.Hour); at.Before(t0); at = at.Add(time.Minute) {
		initial = append(initial, at)
	}
	retained := append([]time.Time(nil), initial...)
	previous := t0
	for day := 0; day <= 7; day++ {
		now := t0.Add(time.Duration(day) * 24 * time.Hour)
		for at := previous; at.Before(now); at = at.Add(time.Minute) {
			retained = append(retained, at)
		}
		kept := retained[:0]
		for _, at := range retained {
			if !StandSeedRetentionEligible(at, epoch, now) {
				kept = append(kept, at)
			}
		}
		retained = kept
		if len(retained) != 3576 || !retained[0].Equal(epoch.Add(time.Duration(day)*24*time.Hour)) {
			t.Fatal("seven day rolling point identity/cardinality", day, len(retained), retained[0])
		}
		previous = now
	}
	held := append([]time.Time(nil), initial...)
	end := t0.Add(12 * time.Hour)
	for at := t0; at.Before(end); at = at.Add(time.Minute) {
		held = append(held, at)
	}
	unique := map[time.Time]bool{}
	for _, at := range held {
		if unique[at] {
			t.Fatal("duplicate timestamp in full-pause cardinality", at)
		}
		unique[at] = true
	}
	// Selective hold [now-36h,now-24h) overlaps12 already retained epoch-hour
	// slots, so720 protected minutes contribute708 additional unique points.
	startHold, endHold := end.Add(-36*time.Hour), end.Add(-24*time.Hour)
	selective, heldCount, retainedHours := 0, 0, 0
	for _, at := range held {
		inHold := !at.Before(startHold) && at.Before(endHold)
		eligible := StandSeedRetentionEligible(at, epoch, end)
		if inHold {
			heldCount++
			if !eligible {
				retainedHours++
			}
		}
		if inHold || !eligible {
			selective++
		}
	}
	if selective != 4284 || heldCount != 720 || retainedHours != 12 {
		t.Fatal("selective hold overlap/dedup", selective, heldCount, retainedHours)
	}
	if len(held) != 4296 {
		t.Fatal("12hour transient forecast changed", len(held))
	}
	after := 0
	for _, at := range held {
		if !StandSeedRetentionEligible(at, epoch, end) {
			after++
		}
	}
	if after != 3576 {
		t.Fatal("hold release cannot catch up", after)
	}
}
