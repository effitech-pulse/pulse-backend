package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// PlanStandSeed строит immutable рецепт до открытия любых внешних ресурсов.
func PlanStandSeed(c domain.StandSeedConfig) (domain.StandSeedPlan, error) {
	p := domain.StandSeedPlan{Config: c}
	if c.SchemaVersion != 1 || c.DatasetVersion != "stand-seed-v1" || c.Seed != 20261108 || c.PhysicalRecipe != "stand-physical-v1" || c.T0.IsZero() || c.T0.Second() != 0 || c.T0.Nanosecond() != 0 || c.T0.Format("Z07:00") != "Z" {
		return p, fmt.Errorf("invalid stand seed recipe: require v1 and explicit UTC minute")
	}
	for _, s := range []string{c.Endpoints.Backend, c.Endpoints.Data} {
		u, e := url.Parse(s)
		if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return p, fmt.Errorf("invalid public endpoint")
		}
	}
	l := c.Limits
	if (l.PageRows != 2000 && l.PageRows != 3000) || l.ResponseBytes <= 0 || l.ResponseBytes > 6<<20 || l.TransactionRows < 1 || l.TransactionRows > 1000 || l.MaxRows < 3576000 || l.MaxRows > 6000000 || l.MaxRelationBytes <= 0 || l.MaxRelationBytes > 6<<30 || l.MemoryBytes <= 0 || l.MemoryBytes > 256<<20 || l.MaxCycles < 1 || l.MaxCycles > 100 || l.DeadlineSeconds < 1 || l.DeadlineSeconds > 1800 {
		return p, fmt.Errorf("invalid stand seed resource limits")
	}
	p.Epoch = c.T0.AddDate(0, 0, -90)
	p.MaximumMeasurements = 3576000
	p.Counts = domain.StandSeedCounts{OwnedWells: 1000, Organizations: 4, Departments: 16, Accounts: 81, Channels: 19}
	counts := [4]int{3, 4, 4, 5}
	offsets := [4]int{0, 3, 7, 11}
	names := [4]string{"Альметьевское НГДУ", "Азнакаевское НГДУ", "Бавлинское НГДУ", "Лениногорское НГДУ"}
	for n := 0; n < 4; n++ {
		key := fmt.Sprintf("ngdu-%d", n+1)
		p.Organizations = append(p.Organizations, domain.StandSeedOrganization{Key: key, Name: names[n]})
		for d := 0; d < counts[n]; d++ {
			p.Departments = append(p.Departments, domain.StandSeedDepartment{Key: fmt.Sprintf("department-%d", offsets[n]+d+1), NGDUKey: key, Name: fmt.Sprintf("Цех добычи № %d", d+1)})
		}
	}
	for i := 0; i < 1000; i++ {
		n := i / 250
		d := offsets[n] + (i%250)*counts[n]/250 + 1
		p.Members = append(p.Members, domain.StandSeedMember{Ordinal: i, Number: fmt.Sprintf("SKW-%04d", i+1), UnitekID: int64(-920000 - i), ArmitsID: int64(-920000 - i), NGDUKey: fmt.Sprintf("ngdu-%d", n+1), DepartmentKey: fmt.Sprintf("department-%d", d)})
	}
	p.Personas = append(p.Personas, domain.StandSeedPersona{Login: "sokolov.av", Name: "Соколов Александр Викторович", Role: "admin", JobTitle: "Администратор системы"})
	first := [9]string{"Александр", "Михаил", "Дмитрий", "Сергей", "Андрей", "Алексей", "Иван", "Николай", "Владимир"}
	firstLatin := [9]string{"alexander", "mikhail", "dmitry", "sergey", "andrey", "alexey", "ivan", "nikolay", "vladimir"}
	last := [9]string{"Иванов", "Петров", "Смирнов", "Кузнецов", "Попов", "Васильев", "Павлов", "Семёнов", "Фёдоров"}
	lastLatin := [9]string{"ivanov", "petrov", "smirnov", "kuznetsov", "popov", "vasilyev", "pavlov", "semenov", "fedorov"}
	// Индекс персоны фиксирует имя/login; роль — внутренний ключ будущего RBAC adapter.
	persona := func(i int, role, title, ngdu, department, manager string) domain.StandSeedPersona {
		return domain.StandSeedPersona{
			Login: lastLatin[i%9] + "." + firstLatin[i/9], Name: last[i%9] + " " + first[i/9],
			Role: role, JobTitle: title, NGDUKey: ngdu, DepartmentKey: department, ManagerLogin: manager,
		}
	}
	directors := [4]string{}
	for n := 0; n < 4; n++ {
		ngdu := p.Organizations[n].Key
		director := persona(n*2, "ngdu_director", "Начальник НГДУ", ngdu, "", "")
		directors[n] = director.Login
		chief := persona(n*2+1, "chief_technologist", "Главный технолог НГДУ", ngdu, "", director.Login)
		p.Personas = append(p.Personas, director, chief)
	}
	index := 8
	for d, department := range p.Departments {
		director := ""
		for n, ngdu := range p.Organizations {
			if ngdu.Key == department.NGDUKey {
				director = directors[n]
				break
			}
		}
		head := persona(index, "department_head", "Начальник цеха", department.NGDUKey, department.Key, director)
		p.Personas = append(p.Personas, head)
		index++
		for position := 1; position < 3+d%4; position++ {
			role, title := "technologist", "Технолог цеха"
			if position == 1 {
				role, title = "equipment_engineer", "Инженер по оборудованию"
			}
			p.Personas = append(p.Personas, persona(index, role, title, department.NGDUKey, department.Key, head.Login))
			index++
		}
	}
	p.Channels = []string{"F_out", "Ia", "Ib", "Ic", "Ped_load", "CosF", "R_izol", "Motor_winding_temperature", "Pump_intake_pressure_kgs", "Annulus_pressure", "Vibration_X", "Vibration_Y", "Vibration_Z", "I_disbalance", "U_disbalance", "DHS_state", "Pump_discharge_pressure", "Pump_intake_temperature", "Pump_discharge_flow"}
	raw, err := json.Marshal(p)
	if err != nil {
		return p, fmt.Errorf("encode seed plan: %w", err)
	}
	sum := sha256.Sum256(raw)
	p.Fingerprint = hex.EncodeToString(sum[:])
	return p, nil
}

// StandSeedRuntimePort обязан читать свежие runtime identities, а не сохранённый lock.
type StandSeedRuntimePort interface {
	ObserveStandSeed(context.Context) (domain.StandSeedLock, error)
}

// StandSeedPhasePort реализуется отдельным bounded adapter; completion — только по receipt.
type StandSeedPhasePort interface {
	ExecuteStandSeedPhase(context.Context, string, string, domain.StandSeedPlan) (domain.StandSeedReport, error)
}
type StandSeed struct {
	runtime  StandSeedRuntimePort
	phases   StandSeedPhasePort
	expected *domain.StandSeedLock
}

func NewStandSeed(runtime StandSeedRuntimePort, phases StandSeedPhasePort) *StandSeed {
	return &StandSeed{runtime: runtime, phases: phases}
}

// WithLock возвращает отдельный runner, исключая неявный unchecked execution.
func (s *StandSeed) WithLock(lock domain.StandSeedLock) *StandSeed {
	return &StandSeed{runtime: s.runtime, phases: s.phases, expected: &lock}
}
func validateStandSeedLock(l domain.StandSeedLock) error {
	validUUID := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	if !validUUID.MatchString(l.TargetID) || l.TargetID == "00000000-0000-0000-0000-000000000000" || l.SchemaVersion != 1 || l.Schema != "dev_stand" || l.DatabaseIdentity == "" || strings.Contains(l.DatabaseIdentity, "://") || l.SchemaVersionDB < 29 {
		return fmt.Errorf("invalid stand seed lock identity")
	}
	digest := regexp.MustCompile(`^[a-f0-9]{64}$`)
	for _, h := range []string{l.RuntimeSHA256, l.SourceSHA256, l.ConfigSHA256, l.CapabilitiesSHA256, l.ModelSHA256, l.CohortSHA256, l.SourceProfilesSHA256} {
		if !digest.MatchString(h) {
			return fmt.Errorf("invalid stand seed lock digest")
		}
	}
	return nil
}
func (s *StandSeed) VerifyStandSeedLock(ctx context.Context, expected domain.StandSeedLock) (domain.StandSeedPreflight, error) {
	var p domain.StandSeedPreflight
	if err := ctx.Err(); err != nil {
		return p, err
	}
	if err := validateStandSeedLock(expected); err != nil {
		return p, err
	}
	if s.runtime == nil {
		return p, fmt.Errorf("fresh runtime evidence adapter unavailable")
	}
	actual, err := s.runtime.ObserveStandSeed(ctx)
	if err != nil {
		return p, fmt.Errorf("runtime evidence unavailable")
	}
	if actual != expected {
		return p, fmt.Errorf("stand seed lock mismatch; read-only diagnosis and a new approved lock required")
	}
	return domain.StandSeedPreflight{Lock: actual, Verified: true}, nil
}
func (s *StandSeed) RunStandSeed(ctx context.Context, mode, phase string, p domain.StandSeedPlan) (domain.StandSeedReport, error) {
	r := domain.StandSeedReport{Fingerprint: p.Fingerprint, Mode: mode, Phase: phase, Status: "blocked"}
	canonical, err := PlanStandSeed(p.Config)
	if err != nil {
		return r, err
	}
	a, _ := json.Marshal(p)
	b, _ := json.Marshal(canonical)
	if string(a) != string(b) {
		return r, fmt.Errorf("seed plan commitment mismatch")
	}
	switch mode {
	case "plan":
		r.Status = "planned"
		return r, nil
	case "preflight", "verify", "apply", "resume", "collect", "model", "retention":
	default:
		return r, fmt.Errorf("invalid stand seed mode")
	}
	if mode == "apply" || mode == "resume" {
		switch phase {
		case "catalog", "people", "upstream", "domain", "tasks", "model":
		default:
			return r, fmt.Errorf("invalid stand seed phase")
		}
	}
	if s.expected == nil {
		return r, fmt.Errorf("approved stand seed lock required")
	}
	configRaw, _ := json.Marshal(p.Config)
	hash := sha256.Sum256(configRaw)
	if s.expected.ConfigSHA256 != hex.EncodeToString(hash[:]) {
		return r, fmt.Errorf("stand seed config lock mismatch")
	}
	if _, err = s.VerifyStandSeedLock(ctx, *s.expected); err != nil {
		return r, err
	}
	if mode == "preflight" {
		r.Status = "verified"
		return r, nil
	}
	if s.phases == nil {
		return r, fmt.Errorf("stand seed phase adapter unavailable; no operation completed")
	}
	return s.phases.ExecuteStandSeedPhase(ctx, mode, phase, p)
}
