package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

var standSeedUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var standSeedSHAPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// StandSeedChannels задаёт канонический порядок binary digest; значения — реальные SDK units.
func StandSeedChannels() []string {
	return []string{"F_out", "Ia", "Ib", "Ic", "Ped_load", "CosF", "R_izol", "Motor_winding_temperature", "Pump_intake_pressure_kgs", "Annulus_pressure", "Vibration_X", "Vibration_Y", "Vibration_Z", "I_disbalance", "U_disbalance", "DHS_state", "Pump_discharge_pressure", "Pump_intake_temperature", "Pump_discharge_flow"}
}

type StandSeedUpstreamMember struct {
	Ordinal  int   `json:"ordinal"`
	WellID   int64 `json:"well_id"`
	UnitekID int64 `json:"unitek_id"`
	ArmitsID int64 `json:"armits_id"`
}

// StandSeedBinding принимает Data recipe hash, не пересчитывая его другим JSON encoder.
type StandSeedBinding struct {
	TargetID             string                     `json:"target_id"`
	DatasetVersion       string                     `json:"dataset_version"`
	OwnedCohortVersion   string                     `json:"owned_cohort_version"`
	OwnedCohortSHA256    string                     `json:"owned_cohort_sha256"`
	ActiveCohortVersion  string                     `json:"active_cohort_version"`
	ActiveCohortSHA256   string                     `json:"active_cohort_sha256"`
	RecipeSHA256         string                     `json:"recipe_sha256"`
	PlanSHA256           string                     `json:"plan_sha256"`
	SourceID             string                     `json:"source_id"`
	SourceConfigSHA256   string                     `json:"source_config_sha256"`
	SourceProfileVersion int                        `json:"source_profile_version"`
	Epoch                time.Time                  `json:"epoch"`
	T0                   time.Time                  `json:"t0"`
	Members              []StandSeedUpstreamMember  `json:"members"`
	SourcePreparation    StandSeedSourcePreparation `json:"source_preparation"`
}
type StandSeedCollectionReport struct {
	Cycles     int        `json:"cycles"`
	Accepted   int64      `json:"accepted"`
	Duplicates int64      `json:"duplicates"`
	Watermark  *time.Time `json:"watermark"`
	Status     string     `json:"status"`
	Reason     string     `json:"reason"`
}
type StandSeedRetentionReport struct {
	OperationalDeleted int    `json:"operational_deleted"`
	UpstreamDeleted    int    `json:"upstream_deleted"`
	Held               int    `json:"held"`
	Conflicts          int    `json:"conflicts"`
	Status             string `json:"status"`
}

// CleanStandSeedValues отделяет sentinel датчика от валидного нуля до hash/scale.
func CleanStandSeedValues(values map[string]*float64, quality string) (map[string]*float64, error) {
	channels := StandSeedChannels()
	if len(values) != len(channels) || quality != "" {
		return nil, fmt.Errorf("exact19 stand channels and empty quality required")
	}
	clean := make(map[string]*float64, len(channels))
	for _, key := range channels {
		value, present := values[key]
		if !present {
			return nil, fmt.Errorf("missing stand channel")
		}
		if value == nil || key == "R_izol" && *value == 9999 {
			clean[key] = nil
			continue
		}
		if math.IsNaN(*value) || math.IsInf(*value, 0) {
			return nil, fmt.Errorf("nonfinite stand channel")
		}
		v := *value
		if v == 0 {
			v = 0
		}
		clean[key] = &v
	}
	return clean, nil
}
func standSeedContentBytes(target, recipe string, well int64, at time.Time, values map[string]*float64, quality string) ([]byte, error) {
	if !standSeedUUIDPattern.MatchString(target) || !standSeedSHAPattern.MatchString(recipe) || at.Nanosecond()%1000 != 0 || !time.UnixMicro(at.UnixMicro()).Equal(at) {
		return nil, fmt.Errorf("invalid stand content identity")
	}
	clean, e := CleanStandSeedValues(values, quality)
	if e != nil {
		return nil, e
	}
	targetRaw, _ := hex.DecodeString(strings.ReplaceAll(target, "-", ""))
	recipeRaw, _ := hex.DecodeString(recipe)
	b := bytes.NewBuffer(make([]byte, 0, 320))
	b.WriteString("stand-seed-content-v1\x00")
	b.Write(targetRaw)
	b.Write(recipeRaw)
	_ = binary.Write(b, binary.BigEndian, well)
	_ = binary.Write(b, binary.BigEndian, at.UnixMicro())
	_ = binary.Write(b, binary.BigEndian, uint32(0))
	for _, key := range StandSeedChannels() {
		v := clean[key]
		if v == nil {
			b.WriteByte(0)
		} else {
			b.WriteByte(1)
			_ = binary.Write(b, binary.BigEndian, math.Float64bits(*v))
		}
	}
	return b.Bytes(), nil
}
func StandSeedContentSHA256(target, recipe string, well int64, at time.Time, values map[string]*float64, quality string) (string, error) {
	raw, e := standSeedContentBytes(target, recipe, well, at, values, quality)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}

// StandSeedSourcePreparation — exact preflight tuple; POST fields remain in binding.
type StandSeedSourcePreparation struct {
	PreviousProfileVersion int    `json:"previous_profile_version"`
	PreviousConfigSHA256   string `json:"previous_config_sha256"`
}
type StandSeedSourcePreview struct {
	Before       TelemetrySource            `json:"before"`
	After        TelemetrySource            `json:"after"`
	Preparation  StandSeedSourcePreparation `json:"preparation"`
	ConfigSHA256 string                     `json:"config_sha256"`
}

func StandSeedMappings() []Mapping {
	units := []string{"Гц", "А", "А", "А", "%", "", "кОм", "°C", "ат", "атм", "g", "g", "g", "%", "%", "", "ат", "°C", "м³/сут"}
	out := make([]Mapping, 0, 19)
	for i, k := range StandSeedChannels() {
		m := Mapping{Field: "values." + k, Parameter: k, Unit: units[i], Scale: 1}
		if k == "R_izol" {
			m.Missing = "9999"
		}
		out = append(out, m)
	}
	return out
}

// StandSeedSourceConfigSHA256 hashes the typed configuration, including status/profile.
// Runtime cursor/error fields are deliberately outside configuration identity.
func StandSeedSourceConfigSHA256(s TelemetrySource) (string, error) {
	s.LastReceived = nil
	s.LastMeasured = nil
	s.Error = ""
	s.EncryptedSecret = ""
	raw, e := json.Marshal(s)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}
func ValidateStandSeedSource(s TelemetrySource) error {
	if s.ID == "" || s.ProfileVersion < 1 || s.Kind != "json_pull" || s.Endpoint != "http://stand-data:8092/v1/stream" || s.WellIdentity != "unitek" || s.IntervalSeconds != 60 || s.RecordsPath != "points" || s.WellField != "well_id" || s.TimeField != "timestamp" || s.TableName != "" {
		return fmt.Errorf("exact stand Connector profile required")
	}
	expected := StandSeedMappings()
	if len(s.Mappings) != len(expected) {
		return fmt.Errorf("exact19 mappings required")
	}
	byKey := make(map[string]Mapping, 19)
	for _, m := range expected {
		byKey[m.Parameter] = m
	}
	for _, m := range s.Mappings {
		v, ok := byKey[m.Parameter]
		if !ok || m != v {
			return fmt.Errorf("stand mapping mismatch")
		}
		delete(byKey, m.Parameter)
	}
	return nil
}
func PreviewStandSeedSource(s TelemetrySource) (StandSeedSourcePreview, error) {
	var p StandSeedSourcePreview
	if e := ValidateStandSeedSource(s); e != nil {
		return p, e
	}
	if s.Status != "paused" || s.LastReceived != nil || s.LastMeasured != nil || s.Error != "" {
		return p, fmt.Errorf("paused empty source required")
	}
	before, e := StandSeedSourceConfigSHA256(s)
	if e != nil {
		return p, e
	}
	p.Before = s
	p.After = s
	p.After.Status = "running"
	p.After.ProfileVersion++
	p.Preparation = StandSeedSourcePreparation{PreviousProfileVersion: s.ProfileVersion, PreviousConfigSHA256: before}
	p.ConfigSHA256, e = StandSeedSourceConfigSHA256(p.After)
	return p, e
}

// StandSeedCollectionProgress is persisted evidence, not an HTTP has_more promise.
type StandSeedCollectionProgress struct {
	SourceID       string     `json:"source_id"`
	Cursor         *time.Time `json:"cursor"`
	AvailableUntil time.Time  `json:"available_until"`
	Accepted       int64      `json:"accepted"`
	Backlog        bool       `json:"backlog"`
	HistoryReady   bool       `json:"history_ready"`
	CollectionMode string     `json:"collection_mode"`
}

type StandSeedRetentionPolicy struct {
	TargetID     string `json:"target_id"`
	RecipeSHA256 string `json:"recipe_sha256"`
	Policy       string `json:"policy"`
}

// StandSeedRetentionEligible preserves original epoch-aligned hour points, never averages.
func StandSeedRetentionEligible(at, epoch, serverNow time.Time) bool {
	now := serverNow.UTC().Truncate(time.Minute)
	if at.Before(epoch) || at.After(now) || !at.Equal(at.Truncate(time.Minute)) {
		return false
	}
	hourly := (at.Unix()-epoch.Unix())%3600 == 0
	if hourly {
		return at.Before(now.Add(-90 * 24 * time.Hour))
	}
	return at.Before(now.Add(-24 * time.Hour))
}
