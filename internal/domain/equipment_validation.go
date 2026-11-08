package domain

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"time"
)

const EquipmentCapability = "equipment_diagnostics_v1"
const EquipmentPolicySHA256 = "sha256:76f5ff6ba1c75b4d78b27f89a0d7597c3cdb9eef5bed86e402111e441b97f152"
const EquipmentPreprocessingSHA256 = "sha256:624bbb879adb6f4b79935588a9c286feae5a7d80de6798e69c574ad596dfc7d8"
const EquipmentMaxBytes = 16 * 1024

//go:embed equipment_policy_v1.json
var equipmentPolicy []byte
var equipmentDigest = regexp.MustCompile(`^(sha256:)?[0-9a-f]{64}$`)
var equipmentTime = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|\+00:00)$`)
var equipmentSnapshot = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func EquipmentPolicyAvailable() bool {
	h := sha256.Sum256(equipmentPolicy)
	return "sha256:"+hex.EncodeToString(h[:]) == EquipmentPolicySHA256
}
func equipmentSameDigest(a, b string) bool {
	return equipmentDigest.MatchString(a) && equipmentDigest.MatchString(b) && strings.TrimPrefix(a, "sha256:") == strings.TrimPrefix(b, "sha256:")
}
func equipmentSameOptional(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
func equipmentUTC(s string) (time.Time, bool) {
	if len(s) > 64 || !equipmentTime.MatchString(s) {
		return time.Time{}, false
	}
	v, e := time.Parse(time.RFC3339Nano, s)
	_, offset := v.Zone()
	return v, e == nil && offset == 0
}
func equipmentTimeline(s string) (time.Time, bool) {
	if t, ok := equipmentUTC(s); ok {
		return t, true
	}
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999"} {
		if t, e := time.Parse(layout, s); e == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
func equipmentCount(n, total int64) bool { return n >= 0 && n <= total }
func equipmentNumber(v *float64) bool {
	return v == nil || !math.IsNaN(*v) && !math.IsInf(*v, 0)
}
func equipmentFraction(v *float64, n, valid, total int64) bool {
	return equipmentCount(n, valid) && ((valid == 0 && v == nil) || (valid > 0 && v != nil && math.Abs(*v-float64(n)/float64(total)) <= 1e-12))
}

// ValidEquipmentDiagnostics проверяет policy, latest window и связь с исходным response.
// Невалидная ветвь никогда не меняет binary verdict/risk.
func ValidEquipmentDiagnostics(r UploadResult) bool {
	d, p := r.EquipmentDiagnostics, r.Provenance
	if d == nil || p == nil || d.Identity == nil || d.Sampling == nil || len(r.Timeline) == 0 || !EquipmentPolicyAvailable() {
		return false
	}
	b, e := json.Marshal(d)
	if e != nil || len(b) > EquipmentMaxBytes {
		return false
	}
	if d.SchemaVersion != EquipmentCapability || d.PolicyID != "fast_condition_rules_v1" || !equipmentSameDigest(d.PolicySHA256, EquipmentPolicySHA256) || !equipmentSameDigest(d.PreprocessingRecipeSHA256, EquipmentPreprocessingSHA256) || d.SourceKind != "deterministic_rule" {
		return false
	}
	i := d.Identity
	if p.InputSHA256 == nil || p.SourceManifestSHA256 == nil || !equipmentSameDigest(i.InputSHA256, *p.InputSHA256) || !equipmentSameDigest(i.SourceManifestSHA256, *p.SourceManifestSHA256) || !equipmentSameOptional(i.InputSnapshotID, p.InputSnapshotID) {
		return false
	}
	if i.InputSnapshotID != nil && !equipmentSnapshot.MatchString(*i.InputSnapshotID) {
		return false
	}
	if i.InputKind != "raw_csv" && i.InputKind != "canonical_csv" || p.InputKind != "uploaded_file" && p.InputKind != "cohort_snapshot" || i.InputKind == "canonical_csv" && i.InputSnapshotID == nil || i.InputKind == "raw_csv" && (p.InputKind != "uploaded_file" || i.InputSnapshotID != nil) {
		return false
	}
	end, ok := equipmentUTC(i.WindowEnd)
	if !ok {
		return false
	}
	start, ok := equipmentUTC(i.WindowStart)
	if !ok || end.Sub(start) != 48*time.Hour {
		return false
	}
	asof, ok := equipmentUTC(i.AsOf)
	if !ok || !asof.Equal(end) {
		return false
	}
	computed, ok := equipmentUTC(i.ComputedAt)
	if !ok || computed.Before(end) {
		return false
	}
	pc, ok := equipmentUTC(p.ComputedAt)
	if !ok || !computed.Equal(pc) {
		return false
	}
	latest, ok := equipmentTimeline(r.Timeline[len(r.Timeline)-1].WindowEnd)
	if !ok || !latest.Equal(end) {
		return false
	}
	if p.AsOf != nil {
		a, ok := equipmentUTC(*p.AsOf)
		if !ok || !a.Equal(end) {
			return false
		}
	}
	s := d.Sampling
	total := s.TotalRows
	if total <= 0 || s.Denominator != "processed_rows" || s.ObservedStart == nil || s.ObservedEnd == nil {
		return false
	}
	first, ok := equipmentUTC(*s.ObservedStart)
	if !ok || first.Before(start) {
		return false
	}
	last, ok := equipmentUTC(*s.ObservedEnd)
	if !ok || last.Before(first) || last.After(end) {
		return false
	}
	if !equipmentNumber(s.MinIntervalSeconds) || !equipmentNumber(s.MaxIntervalSeconds) || s.MinIntervalSeconds != nil && *s.MinIntervalSeconds < 0 || s.MaxIntervalSeconds != nil && *s.MaxIntervalSeconds < 0 || s.MinIntervalSeconds != nil && (s.MaxIntervalSeconds == nil || *s.MinIntervalSeconds > *s.MaxIntervalSeconds) {
		return false
	}
	if len(d.Equipment) != 2 || len(d.Quality) != 1 || d.Quality[0] == nil {
		return false
	}
	anyValid, validAttention := false, true
	for index, f := range d.Equipment {
		if f == nil || (f.AssessmentValidity != "valid" && f.AssessmentValidity != "unavailable") || (f.Severity != "OK" && f.Severity != "WARN" && f.Severity != "ALARM" && f.Severity != "SKIP") {
			return false
		}
		valid := f.AssessmentValidity == "valid"
		anyValid = anyValid || valid
		if f.Severity == "WARN" || f.Severity == "ALARM" {
			validAttention = validAttention && valid
		}
		if index == 0 {
			v := f.Insulation
			if f.DetectorID != "insulation_rule/v1" || f.StableCode != "insulation_resistance" || v == nil || f.VFD != nil || v.TotalRows != total || !equipmentCount(v.ValidRRows, total) || !equipmentCount(v.ValidIRows, total) || !equipmentNumber(v.MinRKohm) || !equipmentNumber(v.MaxIDisbalancePercent) {
				return false
			}
			if valid {
				if v.MinRKohm == nil || v.ValidRRows == 0 {
					return false
				}
				want := "OK"
				if *v.MinRKohm < 30 {
					want = "ALARM"
				} else if *v.MinRKohm < 100 {
					want = "WARN"
				}
				if f.Severity != want {
					return false
				}
			}
		} else {
			v := f.VFD
			if f.DetectorID != "vfd_network_rule/v1" || f.StableCode != "vfd_network_imbalance" || v == nil || f.Insulation != nil || v.TotalRows != total || v.VoltageAvailable == nil || v.PhaseAvailable == nil || !equipmentCount(v.ValidURows, total) || !equipmentCount(v.ValidPhaseRows, total) {
				return false
			}
			for _, n := range []*float64{v.MaxUPercent, v.MaxPhaseRatio, v.FracUAbove10, v.FracUAbove5, v.FracPhaseAbove010} {
				if !equipmentNumber(n) {
					return false
				}
			}
			if *v.VoltageAvailable && (v.ValidURows == 0 || v.MaxUPercent == nil) || *v.PhaseAvailable && (v.ValidPhaseRows == 0 || v.MaxPhaseRatio == nil) {
				return false
			}
			if !equipmentFraction(v.FracUAbove10, v.UAbove10Rows, v.ValidURows, total) || !equipmentFraction(v.FracUAbove5, v.UAbove5Rows, v.ValidURows, total) || !equipmentFraction(v.FracPhaseAbove010, v.PhaseAbove010Rows, v.ValidPhaseRows, total) || v.UAbove10Rows > v.UAbove5Rows {
				return false
			}
			if valid {
				if !*v.VoltageAvailable && !*v.PhaseAvailable {
					return false
				}
				want := "OK"
				if *v.VoltageAvailable && v.FracUAbove10 != nil && *v.FracUAbove10 > .05 {
					want = "ALARM"
				} else if *v.VoltageAvailable && v.FracUAbove5 != nil && *v.FracUAbove5 > .05 || *v.PhaseAvailable && v.FracPhaseAbove010 != nil && *v.FracPhaseAbove010 > .05 {
					want = "WARN"
				}
				if f.Severity != want {
					return false
				}
			}
		}
	}
	q := d.Quality[0]
	if q.Code != "connection_loss/v1" || q.TotalRows != total || q.Validity != "VALID" && q.Validity != "INVALID" && q.Validity != "UNKNOWN" {
		return false
	}
	if q.RecordRows != nil && !equipmentCount(*q.RecordRows, total) || q.Validity == "VALID" && (q.RecordRows == nil || *q.RecordRows == 0) {
		return false
	}
	for _, n := range []*float64{q.SilenceFraction, q.MaxGapMinutes, q.SilenceThresholdMinutes, q.RunningSpanMinutes, q.SpanMinutes} {
		if !equipmentNumber(n) || n != nil && *n < 0 {
			return false
		}
	}
	if q.SilenceFraction != nil && *q.SilenceFraction > 1 {
		return false
	}
	if q.Validity == "VALID" && (r.LastWindowDataOk == nil || !*r.LastWindowDataOk) || q.Validity == "INVALID" && (r.LastWindowDataOk == nil || *r.LastWindowDataOk) {
		return false
	}
	expected := "unavailable"
	if q.Validity == "INVALID" {
		expected = "unreliable"
	} else if q.Validity == "VALID" && anyValid && validAttention {
		expected = "valid"
	}
	return d.AssessmentValidity == expected
}

// EquipmentDiagnosticsState — общий enum для HTTP/таблицы/экспорта; ML значения не участвуют.
func EquipmentDiagnosticsState(r *UploadResult) string {
	if r == nil || !ValidEquipmentDiagnostics(*r) {
		return "unavailable"
	}
	d := r.EquipmentDiagnostics
	if d.AssessmentValidity == "unreliable" {
		return "unreliable"
	}
	if d.AssessmentValidity != "valid" {
		return "unavailable"
	}
	allOK := true
	for _, f := range d.Equipment {
		if f.AssessmentValidity == "valid" && (f.Severity == "WARN" || f.Severity == "ALARM") {
			return "attention"
		}
		allOK = allOK && f.AssessmentValidity == "valid" && f.Severity == "OK"
	}
	if allOK {
		return "ok"
	}
	return "unavailable"
}

// SanitizeEquipmentDiagnostics удаляет только недоверенную аддитивную ветвь.
func SanitizeEquipmentDiagnostics(r *UploadResult) {
	if r != nil && r.EquipmentDiagnostics != nil && !ValidEquipmentDiagnostics(*r) {
		r.EquipmentDiagnostics = nil
	}
}

// UnmarshalJSON обеспечивает ту же fail-closed границу для сохранённых результатов.
// Исторический/невалидный optional envelope не препятствует чтению binary result.
func (r *UploadResult) UnmarshalJSON(data []byte) error {
	type plain UploadResult
	var v struct {
		*plain
		Equipment json.RawMessage `json:"equipment_diagnostics"`
	}
	v.plain = (*plain)(r)
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	r.EquipmentDiagnostics = nil
	if len(v.Equipment) > 0 && len(v.Equipment) <= EquipmentMaxBytes && string(v.Equipment) != "null" {
		var d EquipmentDiagnostics
		if json.Unmarshal(v.Equipment, &d) == nil {
			r.EquipmentDiagnostics = &d
			SanitizeEquipmentDiagnostics(r)
		}
	}
	return nil
}

// MarshalJSON применяет ту же границу перед сохранением и HTTP-проекцией.
func (r UploadResult) MarshalJSON() ([]byte, error) {
	type plain UploadResult
	SanitizeEquipmentDiagnostics(&r)
	return json.Marshal(plain(r))
}
