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
