package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

const FundDailyJSONLimit = 2 * 1024 * 1024

// FundDailyRead задаёт один пакетный RR снимок, включая текущий разрешённый состав.
type FundDailyRead struct {
	Profile          *domain.DailyFlowProfile
	CohortVersion    string
	DepartmentID     *int64
	Telemetry        bool
	TargetID, Recipe string
	OwnedIDs         []int64
	MetadataOnly     bool
}
type FundDailySnapshot struct {
	Wells           []domain.Well
	Departments     []domain.FundDailyDepartment
	Guard           string
	SeedStart, Last time.Time
	Actuals         map[int64][]domain.DailyFlowSourceRow
	Captures        map[int64]StandSeedDailyCapture
}
type FundDailyStore interface {
	ReadFundDailySnapshot(context.Context, FundDailyRead) (FundDailySnapshot, error)
}

func (s *DailyFlow) WithFundStore(store FundDailyStore) *DailyFlow { s.fundStore = store; return s }
func fundDailyInvalid() error {
	return domain.NewError(domain.Invalid, "daily_shortfall_invalid_query")
}

// ValidateFundDailyQuery проверяет закрытую московскую календарную дату без подмены latest.
func ValidateFundDailyQuery(q domain.FundDailyQuery, now time.Time) error {
	date, e := time.Parse(time.DateOnly, q.Date)
	loc, e2 := time.LoadLocation("Europe/Moscow")
	if e != nil || e2 != nil || date.Format(time.DateOnly) != q.Date || q.Date < "2000-01-01" || q.Date > "2100-12-31" || q.Date >= now.In(loc).Format(time.DateOnly) || (q.Sort != "" && q.Sort != "asc" && q.Sort != "desc") {
		return fundDailyInvalid()
	}
	return nil
}
func fundDailyError(e error) error {
	var de *domain.Error
	if errors.As(e, &de) && (de.Kind == domain.Forbidden || de.Kind == domain.Unauthorized || de.Kind == domain.Missing) {
		return e
	}
	return dailyUnavailable()
}
func fundHash(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ReadFundJSON формирует полный отчёт и перепроверяет authority после encoding.
func (s *DailyFlow) ReadFundJSON(ctx context.Context, q domain.FundDailyQuery) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if e := ValidateFundDailyQuery(q, time.Now()); e != nil {
		return nil, e
	}
	if q.Sort == "" {
		q.Sort = "desc"
	}
	if e := requireDataPermission(ctx, "wells.read"); e != nil {
		return nil, e
	}
	if e := requireDataPermission(ctx, "telemetry.read"); e != nil {
		return nil, e
	}
	if s.fundStore == nil {
		return nil, dailyUnavailable()
	}
	req := FundDailyRead{DepartmentID: q.DepartmentID, Telemetry: s.mode == "stand_telemetry"}
	if s.catalog != nil && s.catalog.scope != nil {
		scope, ok := s.catalog.scope.(*fundScope)
		if !ok {
			return nil, dailyUnavailable()
		}
		req.CohortVersion = scope.version
	}
	if s.provider != nil {
		p := s.provider.Profile()
		req.Profile = &p
	}
	if p, ok := s.provider.(*StandDailyFlowProvider); ok {
		req.TargetID = p.target
		req.Recipe = p.recipe
		for id := range p.owned {
			req.OwnedIDs = append(req.OwnedIDs, id)
		}
		sort.Slice(req.OwnedIDs, func(i, j int) bool { return req.OwnedIDs[i] < req.OwnedIDs[j] })
	}
	req.MetadataOnly = q.DepartmentID == nil || s.mode == "off" || s.mode == ""
	snap, e := s.fundStore.ReadFundDailySnapshot(ctx, req)
	if e != nil {
		return nil, fundDailyError(e)
	}
	report, e := s.fundReport(ctx, q, snap)
	if e != nil {
		return nil, e
	}
	raw, e := marshalFundDailyReport(report)
	if e != nil || len(raw)+1 > FundDailyJSONLimit || ctx.Err() != nil {
		return nil, dailyUnavailable()
	}
	req.MetadataOnly = true
	fresh, e := s.fundStore.ReadFundDailySnapshot(ctx, req)
	if e != nil {
		return nil, fundDailyError(e)
	}
	if fresh.Guard != snap.Guard || ctx.Err() != nil {
		return nil, dailyUnavailable()
	}
	return append(raw, '\n'), nil
}
func marshalFundDailyReport(r domain.FundDailyReport) ([]byte, error) {
	type common struct {
		Enabled          bool                         `json:"enabled"`
		SchemaVersion    string                       `json:"schema_version"`
		Date             string                       `json:"date"`
		CalendarTimezone string                       `json:"calendar_timezone"`
		DepartmentID     *string                      `json:"department_id"`
		Departments      []domain.FundDailyDepartment `json:"departments"`
	}
	c := common{r.Enabled, r.SchemaVersion, r.Date, r.CalendarTimezone, r.DepartmentID, r.Departments}
	if !r.Enabled {
		return json.Marshal(struct {
			common
			Reason string `json:"reason"`
		}{c, r.Reason})
	}
	if r.DepartmentID == nil {
		return json.Marshal(struct {
			common
			State string `json:"state"`
		}{c, r.State})
	}
	return json.Marshal(r)
}
func (s *DailyFlow) fundReport(ctx context.Context, q domain.FundDailyQuery, snap FundDailySnapshot) (domain.FundDailyReport, error) {
	r := domain.FundDailyReport{Enabled: s.mode != "" && s.mode != "off", SchemaVersion: "fund-daily-shortfall-v1", Date: q.Date, CalendarTimezone: "Europe/Moscow", Departments: snap.Departments, State: "selection_required"}
	if q.DepartmentID != nil {
		v := strconv.FormatInt(*q.DepartmentID, 10)
		r.DepartmentID = &v
		found := false
		for _, d := range snap.Departments {
			found = found || d.ID == v
		}
		if !found {
			return r, domain.NewError(domain.Missing, "resource_unavailable")
		}
	}
	if !r.Enabled {
		r.Reason = "disabled"
		r.State = ""
		return r, nil
	}
	if q.DepartmentID == nil {
		return r, nil
	}
	if len(snap.Wells) > 10000 || len(snap.Wells) == 0 {
		return r, dailyUnavailable()
	}
	if s.mode != "synthetic" && s.mode != "dev_synthetic" && s.mode != "stand_synthetic" && s.mode != "stand_telemetry" {
		return r, dailyUnavailable()
	}
	r.Sort = q.Sort
	r.Quantity = "liquid_rate"
	r.Unit = "m3/day"
	r.Comparability = "test_liquid_reference_v1"
	r.ReadComplete = true
	r.Coverage = &domain.FundDailyCoverage{TotalWells: len(snap.Wells)}
	r.Summary = &domain.FundDailySummary{}
	r.Shortfalls = []domain.FundDailyRow{}
	r.Missing = []domain.FundDailyRow{}
	r.Sources = []domain.FundDailySource{}
	type canonicalWell struct {
		Well    domain.Well
		Profile domain.DailyFlowProfile
		Rows    []domain.DailyFlowSourceRow
	}
	canonical := make([]canonicalWell, 0, len(snap.Wells))
	baseProfile := domain.DailyFlowProfile{}
	memberByID := map[int64]domain.DailyFlowMember{}
	retainedProfile := domain.DailyFlowProfile{}
	if s.provider != nil {
		baseProfile = s.provider.Profile()
		for _, m := range baseProfile.Members {
			memberByID[m.WellID] = m
		}
		baseProfile.Members = nil
	}
	if stand, ok := s.provider.(*StandDailyFlowProvider); ok {
		retainedProfile = stand.retained.Profile()
		retainedProfile.Members = nil
	}
	sourceSeen := map[string]bool{}
	gaps := map[string]int64{}
	total := int64(0)
	inside := false
	sort.Slice(snap.Wells, func(i, j int) bool { return snap.Wells[i].ID < snap.Wells[j].ID })
	for _, w := range snap.Wells {
		p, scenario, rows, e := s.fundWell(ctx, q.Date, w, snap, baseProfile, retainedProfile, memberByID[w.ID])
		if e != nil {
			return r, e
		}
		switch p.RecipeVersion {
		case "daily-liquid-synthetic-v1", "dev-manual-v2", "stand-physical-v1", standTelemetryRecipe:
		default:
			return r, domain.NewError(domain.Unavailable, "daily_flow_incomparable_sources")
		}
		canonical = append(canonical, canonicalWell{w, p, rows})
		// Reuse WO-G metadata construction and comparison validation.
		v, e := dailyView(ctx, w.ID, q.Date, q.Date, p, scenario, rows)
		if e != nil {
			return r, e
		}
		source := domain.FundDailySource{DatasetVersion: p.DatasetVersion, Kind: v.Source.Kind, Synthetic: v.Source.Synthetic, Label: v.Source.Label, ExpectedDefinition: v.Source.ExpectedDefinition, RecipeVersion: p.RecipeVersion, ManifestSHA256: p.ManifestSHA256, Available: v.Available}
		if !source.Synthetic || (source.ExpectedDefinition != "synthetic_reference" && source.ExpectedDefinition != "stand_physical_nominal_without_degradation_v1" && source.ExpectedDefinition != "stand_nominal_without_degradation_v1") {
			return r, domain.NewError(domain.Unavailable, "daily_flow_incomparable_sources")
		}
		source.SourceID = fundHash(source)
		if !sourceSeen[source.SourceID] {
			sourceSeen[source.SourceID] = true
			r.Sources = append(r.Sources, source)
		}
		if r.Available == nil {
			copyRange := v.Available
			r.Available = &copyRange
		}
		if p.StartDate < r.Available.StartDate {
			r.Available.StartDate = p.StartDate
		}
		if p.EndDate > r.Available.EndDate {
			r.Available.EndDate = p.EndDate
		}
		row := domain.FundDailyRow{WellID: strconv.FormatInt(w.ID, 10), WellNumber: w.WellNumber, SourceID: source.SourceID, DatasetSHA256: p.DatasetSHA256, ScenarioCode: scenario}
		if q.Date < p.StartDate || q.Date > p.EndDate {
			row.Reason = "outside_available"
		} else {
			inside = true
			row.WellViewID = &v.ViewID
			day := v.Rows[0]
			row.Actual = day.Actual
			row.Expected = day.Expected
			if day.Actual == nil || day.Expected == nil {
				row.Reason = day.ComparisonStatus
				if day.RecordState == "missing_day" {
					row.Reason = "missing_day"
				}
			} else {
				r.Coverage.ComparableWells++
				gap := int64(0)
				for _, rawRow := range rows {
					if rawRow.Date == q.Date && rawRow.ActualHundredths != nil && rawRow.ExpectedHundredths != nil {
						gap = *rawRow.ExpectedHundredths - *rawRow.ActualHundredths
						break
					}
				}
				row.Gap = dailyNumber(&gap)
				if gap > 0 {
					if total > math.MaxInt64-gap {
						return r, dailyUnavailable()
					}
					total += gap
					gaps[row.WellID] = gap
					r.Shortfalls = append(r.Shortfalls, row)
				}
			}
		}
		if row.Reason != "" {
			r.Missing = append(r.Missing, row)
		}
	}
	r.Coverage.MissingWells = len(r.Missing)
	r.Coverage.ShortfallWells = len(r.Shortfalls)
	r.State = "ready"
	if r.Coverage.ComparableWells == 0 {
		r.State = "empty"
		reason := "no_comparable"
		if !inside {
			reason = "outside_available"
		}
		r.EmptyReason = &reason
	} else {
		r.Summary.TotalShortfall = dailyNumber(&total)
	}
	sort.Slice(r.Shortfalls, func(i, j int) bool {
		a, b := r.Shortfalls[i], r.Shortfalls[j]
		if gaps[a.WellID] != gaps[b.WellID] {
			if q.Sort == "asc" {
				return gaps[a.WellID] < gaps[b.WellID]
			}
			return gaps[a.WellID] > gaps[b.WellID]
		}
		ai, _ := strconv.ParseInt(a.WellID, 10, 64)
		bi, _ := strconv.ParseInt(b.WellID, 10, 64)
		return ai < bi
	})
	sort.Slice(r.Sources, func(i, j int) bool { return r.Sources[i].SourceID < r.Sources[j].SourceID })
	r.MixedSources = len(r.Sources) > 1
	r.ViewID = fundHash(struct {
		Report domain.FundDailyReport
		Input  []canonicalWell
	}{r, canonical})
	return r, nil
}
func (s *DailyFlow) fundWell(ctx context.Context, date string, w domain.Well, snap FundDailySnapshot, baseProfile, retainedProfile domain.DailyFlowProfile, member domain.DailyFlowMember) (domain.DailyFlowProfile, string, []domain.DailyFlowSourceRow, error) {
	var p domain.DailyFlowProfile
	scenario := ""
	var rows []domain.DailyFlowSourceRow
	if s.mode == "stand_telemetry" {
		if w.ID < 1 || w.ID > 300 || snap.Last.AddDate(0, 0, -89).Before(snap.SeedStart) {
			return p, scenario, nil, dailyUnavailable()
		}
		rows = standTelemetryWithExpected(w.ID, snap.SeedStart, snap.Last, snap.Actuals[w.ID])
		p = domain.DailyFlowProfile{DatasetVersion: domain.StandTelemetryDatasetVersion, RecipeVersion: standTelemetryRecipe, StartDate: snap.Last.AddDate(0, 0, -89).Format(time.DateOnly), EndDate: snap.Last.Format(time.DateOnly), ManifestSHA256: domain.StandTelemetryManifestSHA256}
		p.DatasetSHA256 = fundHash(struct {
			WellID int64
			End    string
			Rows   []domain.DailyFlowSourceRow
		}{w.ID, p.EndDate, rows})
		scenario = "telemetry"
	} else {
		if s.provider == nil {
			return p, scenario, nil, dailyUnavailable()
		}
		p = baseProfile
		scenario = member.ScenarioCode
		if member.WellID != w.ID || !dailyBinding(w, member) {
			return p, scenario, nil, dailyUnavailable()
		}
		var e error
		if stand, ok := s.provider.(*StandDailyFlowProvider); ok {
			if !stand.owned[w.ID] {
				p = retainedProfile
			}
			if stand.owned[w.ID] {
				c, ok := snap.Captures[w.ID]
				if !ok || c.WellID != w.ID || c.TargetID != stand.target || c.RecipeSHA256 != stand.recipe {
					return p, scenario, nil, dailyUnavailable()
				}
				rows = c.Rows
			} else if date >= p.StartDate && date <= p.EndDate {
				rows, e = stand.retained.Read(ctx, w.ID, date, date)
			}
		} else if date >= p.StartDate && date <= p.EndDate {
			rows, e = s.provider.Read(ctx, w.ID, date, date)
		}
		if e != nil {
			return p, scenario, nil, dailyUnavailable()
		}
	}
	out := []domain.DailyFlowSourceRow{}
	for _, row := range rows {
		if row.Date == date {
			out = append(out, row)
		}
	}
	return p, scenario, out, nil
}
