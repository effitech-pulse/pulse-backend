package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// StandSeedDomainIntent содержит только публичные ключи immutable рецепта.
// Числовые ID, текущие revisions и секреты разрешаются adapter при выполнении.
type StandSeedDomainIntent struct {
	Kind          string `json:"kind"`
	Key           string `json:"key"`
	Ordinal       int    `json:"ordinal"`
	DepartmentKey string `json:"department_key,omitempty"`
	State         string `json:"state,omitempty"`
}
type StandSeedDomainClient interface {
	Execute(context.Context, domain.StandSeedOperation) (domain.StandSeedReceipt, error)
}

// StandSeedDomainOperations строит стабильные intentions без обращения к БД.
func StandSeedDomainOperations(p domain.StandSeedPlan) ([]domain.StandSeedOperation, error) {
	canonical, e := PlanStandSeed(p.Config)
	if e != nil {
		return nil, e
	}
	if !reflect.DeepEqual(canonical, p) {
		return nil, fmt.Errorf("noncanonical stand seed plan")
	}
	ops := make([]domain.StandSeedOperation, 0, 5000)
	add := func(kind, key string, i int, department, state string) {
		in := StandSeedDomainIntent{Kind: kind, Key: key, Ordinal: i, DepartmentKey: department, State: state}
		raw, _ := json.Marshal(in)
		k := kind + "/" + key
		// The UUID namespace includes the exact plan, but never any credential.
		dev := domain.DevSeedPlan{Fingerprint: p.Fingerprint}
		request := domain.StandSeedRequest{RequestID: DevOperationID(dev, k), Body: raw}
		hash, _ := domain.StandSeedRequestCommitment(request)
		ops = append(ops, domain.StandSeedOperation{Key: k, Request: request, Commitment: hash})
	}
	for i, v := range p.Organizations {
		add("ngdu", v.Key, i, "", "")
	}
	for i, v := range p.Departments {
		add("department", v.Key, i, "", "")
	}
	for i, v := range p.Members {
		add("well", v.Number, i, v.DepartmentKey, "")
	}
	for i, v := range p.Personas {
		add("account", v.Login, i, v.DepartmentKey, "")
	}
	for i, key := range []string{"admin", "ngdu_director", "chief_technologist", "department_head", "equipment_engineer", "technologist"} {
		add("role", key, i, "", "")
	}
	for i, v := range p.Personas {
		add("authority", v.Login, i, v.DepartmentKey, "")
	}
	for i, v := range p.Personas {
		add("profile", v.Login, i, v.DepartmentKey, "")
	}
	for i, v := range p.Personas {
		if v.ManagerLogin != "" {
			add("manager", v.Login, i, v.DepartmentKey, "")
		}
	}
	for i, v := range p.Personas {
		if v.ManagerLogin != "" {
			add("employee-grant", v.Login, i, v.DepartmentKey, "")
		}
	}
	for i, v := range p.Members {
		add("passports", v.Number, i, v.DepartmentKey, "")
	}
	for i := 0; i < 100; i++ {
		v := p.Members[i*10]
		add("replacement", v.Number, i*10, v.DepartmentKey, "")
	}
	for i := 0; i < 160; i++ {
		v := p.Members[i*6]
		add("work", fmt.Sprintf("%03d", i), i*6, v.DepartmentKey, "")
	}
	for i, v := range p.Members {
		add("operating", v.Number, i, v.DepartmentKey, "")
		add("daily", v.Number, i, v.DepartmentKey, "")
	}
	for d, v := range p.Departments {
		for n := 0; n < 10; n++ {
			state := "assigned"
			if n >= 2 {
				state = "in_progress"
			}
			if n >= 6 {
				state = "completed"
			}
			add("task", fmt.Sprintf("%s/%02d", v.Key, n), d*10+n, v.Key, state)
		}
	}
	add("verify", "current", 0, "", "")
	return ops, nil
}

// PopulateStandSeedDomain останавливается при неизвестном результате; повтор
// передаёт те же intentions adapter, который readback-ит штатный receipt.
func PopulateStandSeedDomain(ctx context.Context, p domain.StandSeedPlan, c StandSeedDomainClient) (domain.StandSeedReport, error) {
	return populateStandSeedDomain(ctx, p, c, "domain", nil)
}

// PopulateStandSeedDomainPhase partitions the same immutable schedule along
// existing CLI phases. Capture1000/1100 follows catalog; current FundScope
// services may then be constructed for domain/tasks. Completed means this phase.
func PopulateStandSeedDomainPhase(ctx context.Context, p domain.StandSeedPlan, c StandSeedDomainClient, phase string) (domain.StandSeedReport, error) {
	kinds := map[string]bool{}
	switch phase {
	case "catalog":
		for _, k := range []string{"ngdu", "department", "well"} {
			kinds[k] = true
		}
	case "people":
		for _, k := range []string{"account", "role", "authority", "profile", "manager", "employee-grant"} {
			kinds[k] = true
		}
	case "domain":
		for _, k := range []string{"passports", "replacement", "work", "operating", "daily"} {
			kinds[k] = true
		}
	case "tasks":
		kinds["task"] = true
		kinds["verify"] = true
	default:
		return domain.StandSeedReport{Fingerprint: p.Fingerprint, Phase: phase, Status: "pending"}, fmt.Errorf("unsupported domain seed phase")
	}
	return populateStandSeedDomain(ctx, p, c, phase, kinds)
}
func populateStandSeedDomain(ctx context.Context, p domain.StandSeedPlan, c StandSeedDomainClient, phase string, kinds map[string]bool) (domain.StandSeedReport, error) {
	out := domain.StandSeedReport{Fingerprint: p.Fingerprint, Mode: "apply", Phase: phase, Status: "pending"}
	if c == nil {
		return out, fmt.Errorf("stand domain client required")
	}
	ops, e := StandSeedDomainOperations(p)
	if e != nil {
		return out, e
	}
	for _, op := range ops {
		if e = ctx.Err(); e != nil {
			return out, e
		}
		if kinds != nil {
			var in StandSeedDomainIntent
			if e = json.Unmarshal(op.Request.Body, &in); e != nil {
				return out, e
			}
			if !kinds[in.Kind] {
				continue
			}
		}
		if _, e = c.Execute(ctx, op); e != nil {
			return out, fmt.Errorf("stand domain %s: %w", op.Key, e)
		}
	}
	out.Status = "completed"
	out.Completed = true
	return out, nil
}

// StandSeedDailyCapture — экспорт того же физического рецепта, не новая формула.
// InputSHA256 относится к exact bytes исходного bounded Data export.
type StandSeedDailyCapture struct {
	TargetID     string                      `json:"target_id"`
	PlanSHA256   string                      `json:"plan_sha256"`
	RecipeSHA256 string                      `json:"recipe_sha256"`
	InputSHA256  string                      `json:"input_sha256"`
	WellID       int64                       `json:"well_id"`
	Number       string                      `json:"number"`
	Rows         []domain.DailyFlowSourceRow `json:"rows"`
}

// ValidateStandSeedDailyCapture проверяет 90 закрытых московских дней; NULL и0
// остаются разными значениями, отсутствующие дни не дополняются генератором.
func ValidateStandSeedDailyCapture(p domain.StandSeedPlan, c StandSeedDailyCapture) error {
	if c.TargetID == "" || c.PlanSHA256 != p.Fingerprint || !standDomainHash(c.RecipeSHA256) || !standDomainHash(c.InputSHA256) || c.WellID <= 0 || len(c.Rows) != 90 {
		return fmt.Errorf("invalid stand daily capture identity")
	}
	found := false
	for _, m := range p.Members {
		if m.Number == c.Number {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("daily well outside stand")
	}
	loc := time.FixedZone("Europe/Moscow", 3*3600)
	t := p.Config.T0.In(loc)
	end := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -1)
	start := end.AddDate(0, 0, -89)
	for i, row := range c.Rows {
		if row.Date != start.AddDate(0, 0, i).Format(time.DateOnly) || row.RecordState != "present" && row.RecordState != "missing_day" {
			return fmt.Errorf("invalid stand daily day")
		}
		if row.RecordState == "missing_day" && (row.ActualHundredths != nil || row.ExpectedHundredths != nil) {
			return fmt.Errorf("missing day contains values")
		}
		for _, v := range []*int64{row.ActualHundredths, row.ExpectedHundredths} {
			if v != nil && (*v < 0 || *v > 30000) {
				return fmt.Errorf("invalid stand daily value")
			}
		}
	}
	return nil
}
func standDomainHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

type StandSeedDailyReader interface {
	ReadStandSeedDailyFlow(context.Context, string, int64, string) (StandSeedDailyCapture, error)
}

// StandDailyFlowProvider использует immutable seed capture для new1000 и
// исключительно прежний provider для retained100. Сам значений не вычисляет.
type StandDailyFlowProvider struct {
	profile        domain.DailyFlowProfile
	target, recipe string
	reader         StandSeedDailyReader
	retained       DailyFlowProvider
	owned          map[int64]bool
}

func NewStandDailyFlowProvider(profile domain.DailyFlowProfile, target, recipe string, reader StandSeedDailyReader, retained DailyFlowProvider) (*StandDailyFlowProvider, error) {
	raw, e := json.Marshal(profile)
	if e != nil {
		return nil, e
	}
	sum := sha256.Sum256(raw)
	if profile.ManifestSHA256 != hex.EncodeToString(sum[:]) || !standDomainHash(profile.DatasetSHA256) {
		return nil, fmt.Errorf("daily profile source hash mismatch")
	}
	if profile.DatasetVersion != "stand-seed-daily-v1" || profile.RecipeVersion != "stand-physical-v1" || profile.Seed != "20261108" || profile.Canonicalization != "daily-flow-canonical-v1" || !standDomainHash(profile.CohortManifestSHA256) || profile.CohortVersion != "stand-fleet-v1" || len(profile.Members) != 1100 || profile.CohortManifestSHA256 == "" || profile.ManifestSHA256 == "" || target == "" || !standDomainHash(recipe) || reader == nil || retained == nil {
		return nil, fmt.Errorf("explicit bound stand daily providers required")
	}

	start, se := time.Parse(time.DateOnly, profile.StartDate)
	end, ee := time.Parse(time.DateOnly, profile.EndDate)
	if se != nil || ee != nil || end.Sub(start) != 89*24*time.Hour {
		return nil, fmt.Errorf("exact90day stand daily profile required")
	}
	old := map[int64]domain.DailyFlowMember{}
	for _, m := range retained.Profile().Members {
		old[m.WellID] = m
	}
	if len(old) != 100 {
		return nil, fmt.Errorf("exact retained100 provider required")
	}
	seen := map[int64]bool{}
	owned := map[int64]bool{}
	ordinals := map[int]bool{}
	kept := 0
	for _, m := range profile.Members {
		if m.WellID <= 0 || seen[m.WellID] {
			return nil, fmt.Errorf("duplicate daily member")
		}
		seen[m.WellID] = true
		if o, ok := old[m.WellID]; ok {
			if m.UnitekID != o.UnitekID || m.ArmitsID != o.ArmitsID {
				return nil, fmt.Errorf("retained daily binding changed")
			}
			kept++
			continue
		}
		if m.Ordinal < 0 || m.Ordinal >= 1000 || ordinals[m.Ordinal] || m.UnitekID != int64(-920000-m.Ordinal) || m.ArmitsID != m.UnitekID {
			return nil, fmt.Errorf("invalid stand daily binding")
		}
		ordinals[m.Ordinal] = true
		owned[m.WellID] = true
	}
	if kept != 100 || len(owned) != 1000 {
		return nil, fmt.Errorf("stand daily composition mismatch")
	}
	// Own the caller's member slice; Profile also returns a copy.
	profile.Members = append([]domain.DailyFlowMember(nil), profile.Members...)
	return &StandDailyFlowProvider{profile: profile, target: target, recipe: recipe, reader: reader, retained: retained, owned: owned}, nil
}
func (p *StandDailyFlowProvider) Profile() domain.DailyFlowProfile {
	v := p.profile
	v.Members = append([]domain.DailyFlowMember(nil), v.Members...)
	return v
}
func (p *StandDailyFlowProvider) Read(ctx context.Context, well int64, start, end string) ([]domain.DailyFlowSourceRow, error) {
	bound := false
	for _, m := range p.profile.Members {
		if m.WellID == well {
			bound = true
			break
		}
	}
	if !bound {
		return nil, domain.NewError(domain.Unavailable, "daily_flow_unavailable")
	}
	selected := p.profile
	if !p.owned[well] {
		selected = p.retained.Profile()
	}
	from, e := time.Parse(time.DateOnly, start)
	if e != nil {
		return nil, domain.NewError(domain.Invalid, "invalid_daily_range")
	}
	to, e := time.Parse(time.DateOnly, end)
	if e != nil || to.Before(from) || to.Sub(from) > 89*24*time.Hour || start < selected.StartDate || end > selected.EndDate {
		return nil, domain.NewError(domain.Invalid, "invalid_daily_range")
	}
	if !p.owned[well] {
		return p.retained.Read(ctx, well, start, end)
	}
	capture, e := p.reader.ReadStandSeedDailyFlow(ctx, p.target, well, p.recipe)
	if e != nil {
		return nil, e
	}
	if capture.WellID != well || capture.TargetID != p.target || capture.RecipeSHA256 != p.recipe {
		return nil, domain.NewError(domain.Unavailable, "daily_flow_unavailable")
	}
	out := []domain.DailyFlowSourceRow{}
	for _, row := range capture.Rows {
		if row.Date >= start && row.Date <= end {
			copyRow := row
			if row.ActualHundredths != nil {
				v := *row.ActualHundredths
				copyRow.ActualHundredths = &v
			}
			if row.ExpectedHundredths != nil {
				v := *row.ExpectedHundredths
				copyRow.ExpectedHundredths = &v
			}
			out = append(out, copyRow)
		}
	}
	return out, nil
}

// PresentationProfile keeps the retained source's original dates/definition.
// The caller must validate the aggregate Profile binding before selecting it.
func (s *StandDailyFlowProvider) PresentationProfile(id int64) (domain.DailyFlowProfile, error) {
	for _, member := range s.profile.Members {
		if member.WellID == id {
			if s.owned[id] {
				return s.Profile(), nil
			}
			return s.retained.Profile(), nil
		}
	}
	return domain.DailyFlowProfile{}, fmt.Errorf("well outside captured stand daily membership")
}
