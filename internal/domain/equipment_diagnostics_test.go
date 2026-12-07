package domain

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
)

func equipmentFixture(t *testing.T) UploadResult {
	t.Helper()
	b, err := os.ReadFile("testdata/equipment_norm_alarm.json")
	if err != nil {
		t.Fatal(err)
	}
	var r UploadResult
	if err = json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEquipmentDiagnosticsBindingAndIndependentAttention(t *testing.T) {
	r := equipmentFixture(t)
	if !ValidEquipmentDiagnostics(r) || EquipmentDiagnosticsState(&r) != "attention" || r.Verdict != "norm" {
		t.Fatal("valid rule alarm lost or binary changed")
	}
	for _, test := range []struct {
		name   string
		mutate func(*UploadResult)
	}{
		{"input", func(r *UploadResult) {
			r.EquipmentDiagnostics.Identity.InputSHA256 = "sha256:" + string(make([]byte, 64))
		}},
		{"snapshot absence", func(r *UploadResult) { v := "foreign"; r.EquipmentDiagnostics.Identity.InputSnapshotID = &v }},
		{"source", func(r *UploadResult) {
			r.EquipmentDiagnostics.Identity.SourceManifestSHA256 = r.EquipmentDiagnostics.Identity.InputSHA256
		}},
		{"policy", func(r *UploadResult) {
			r.EquipmentDiagnostics.PolicySHA256 = r.EquipmentDiagnostics.Identity.InputSHA256
		}},
		{"nan", func(r *UploadResult) { v := math.NaN(); r.EquipmentDiagnostics.Equipment[0].Insulation.MinRKohm = &v }},
		{"window nanosecond", func(r *UploadResult) { r.EquipmentDiagnostics.Identity.WindowEnd = "2026-11-08T15:45:00.000000001Z" }},
		{"time truncation", func(r *UploadResult) { r.EquipmentDiagnostics.Identity.WindowEnd = "2026-11-08T15:45:00.0000000001Z" }},
		{"missing provenance", func(r *UploadResult) { r.Provenance = nil }},
		{"false quality", func(r *UploadResult) { v := false; r.LastWindowDataOk = &v }},
		{"fraction", func(r *UploadResult) { v := 0.1; r.EquipmentDiagnostics.Equipment[1].VFD.FracUAbove10 = &v }},
		{"wrong oneof", func(r *UploadResult) {
			r.EquipmentDiagnostics.Equipment[1].Insulation = r.EquipmentDiagnostics.Equipment[0].Insulation
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := equipmentFixture(t)
			test.mutate(&r)
			if ValidEquipmentDiagnostics(r) || EquipmentDiagnosticsState(&r) != "unavailable" {
				t.Fatal("untrusted diagnostics admitted")
			}
			if r.Verdict != "norm" {
				t.Fatal("binary changed")
			}
		})
	}
}

func TestEquipmentPersistenceFailsClosedWithoutLosingBinary(t *testing.T) {
	r := equipmentFixture(t)
	original := r.LatestRisk
	r.EquipmentDiagnostics.PolicyID = "unknown"
	b, e := json.Marshal(r)
	if e != nil {
		t.Fatal(e)
	}
	var read UploadResult
	if e = json.Unmarshal(b, &read); e != nil || read.EquipmentDiagnostics != nil || read.LatestRisk != original || read.Verdict != "norm" {
		t.Fatal("persistence admitted policy or lost binary", e)
	}
	var raw map[string]json.RawMessage
	if e = json.Unmarshal(b, &raw); e != nil {
		t.Fatal(e)
	}
	raw["equipment_diagnostics"] = json.RawMessage(`{"schema_version":true}`)
	b, _ = json.Marshal(raw)
	if e = json.Unmarshal(b, &read); e != nil || read.EquipmentDiagnostics != nil || read.LatestRisk != original {
		t.Fatal("malformed optional prevented legacy read", e)
	}
}

func TestEquipmentNanosecondsPartialAndUnreliable(t *testing.T) {
	r := equipmentFixture(t)
	d := r.EquipmentDiagnostics
	d.Identity.WindowEnd = "2026-11-08T15:45:00.123456789Z"
	d.Identity.AsOf = d.Identity.WindowEnd
	d.Identity.WindowStart = "2026-11-06T15:45:00.123456789Z"
	r.Timeline[len(r.Timeline)-1].WindowEnd = d.Identity.WindowEnd
	*d.Sampling.ObservedStart = d.Identity.WindowStart
	if !ValidEquipmentDiagnostics(r) {
		t.Fatal("nanosecond precision dropped")
	}
	d.Equipment[1].AssessmentValidity = "unavailable"
	d.Equipment[1].Severity = "SKIP"
	if EquipmentDiagnosticsState(&r) != "attention" {
		t.Fatal("partial unavailable hid valid alarm")
	}
	d.Quality[0].Validity = "INVALID"
	d.AssessmentValidity = "unreliable"
	v := false
	r.LastWindowDataOk = &v
	if EquipmentDiagnosticsState(&r) != "unreliable" {
		t.Fatal("invalid quality rendered attention")
	}
	d.Quality[0].Validity = "UNKNOWN"
	d.AssessmentValidity = "unavailable"
	if EquipmentDiagnosticsState(&r) != "unavailable" {
		t.Fatal("unknown quality became OK")
	}
}

func TestEquipmentOversizeAndNullRemainUnavailable(t *testing.T) {
	r := equipmentFixture(t)
	d := r.EquipmentDiagnostics
	d.Identity.ComputedAt = strings.Repeat("x", EquipmentMaxBytes)
	if ValidEquipmentDiagnostics(r) {
		t.Fatal("oversize admitted")
	}
	b, e := json.Marshal(r)
	if e != nil {
		t.Fatal(e)
	}
	var v map[string]json.RawMessage
	_ = json.Unmarshal(b, &v)
	v["equipment_diagnostics"] = json.RawMessage(`null`)
	b, _ = json.Marshal(v)
	var read UploadResult
	if e = json.Unmarshal(b, &read); e != nil || read.EquipmentDiagnostics != nil || read.Verdict != "norm" {
		t.Fatal("null changed legacy result", e)
	}
}

func TestEquipmentUnavailableVoltageFalseDoesNotHideValidPhaseWarning(t *testing.T) {
	r := equipmentFixture(t)
	v := r.EquipmentDiagnostics.Equipment[1].VFD
	no := false
	v.VoltageAvailable = &no
	v.ValidURows = 0
	v.UAbove10Rows = 0
	v.UAbove5Rows = 0
	v.MaxUPercent = nil
	v.FracUAbove10 = nil
	v.FracUAbove5 = nil
	if EquipmentDiagnosticsState(&r) != "attention" {
		t.Fatal("false voltage availability hid valid other evidence")
	}
	b, e := json.Marshal(r)
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(b, []byte(`"voltage_available":false`)) {
		t.Fatal("explicit false lost")
	}
	var saved UploadResult
	if e = json.Unmarshal(b, &saved); e != nil || saved.EquipmentDiagnostics.Equipment[1].VFD.VoltageAvailable == nil || *saved.EquipmentDiagnostics.Equipment[1].VFD.VoltageAvailable {
		t.Fatal("optional false changed on persistence", e)
	}
}
