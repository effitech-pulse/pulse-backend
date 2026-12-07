package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// PlanDevSeed фиксирует ограниченный синтетический рецепт до открытия БД.
func PlanDevSeed(o domain.DevSeedOptions) (domain.DevSeedPlan, error) {
	p := domain.DevSeedPlan{DatasetVersion: domain.DevDatasetVersion, RecipeVersion: domain.DevRecipeVersion, Options: o}
	asof, e := time.Parse(time.RFC3339, o.AsOf)
	if e != nil || o.Days != 90 || asof.Format(time.RFC3339) != "2026-10-26T00:00:00Z" {
		return p, fmt.Errorf("dev recipe requires 90 UTC days ending 2026-10-26")
	}
	p.AsOf = asof
	p.Start = asof.AddDate(0, 0, -o.Days)
	p.MaximumMeasurements = 100 * o.Days * 24
	p.Channels = []string{"F_out", "Ia", "Ib", "Ic", "Ped_load", "CosF", "R_izol", "Motor_winding_temperature", "Pump_intake_pressure_kgs", "Annulus_pressure", "Vibration_X", "Vibration_Y", "Vibration_Z"}
	for i := 0; i < 100; i++ {
		org := i / 50
		local := i % 50
		dept := local / 17
		if dept > 2 {
			dept = 2
		}
		p.Members = append(p.Members, domain.DevMember{WellID: int64(2001 + i), UnitekID: int64(-910000 - i), ArmitsID: int64(-910000 - i), NGDU: int64(9101 + org), Department: int64(9111 + org*10 + dept), Number: fmt.Sprintf("DEV-%03d", i+1), Ordinal: i})
	}
	p.Personas = []domain.DevPersona{
		{Login: "demo.admin", Role: "admin", Name: "Администратор Стенда"},
		{Login: "demo.leader.a", Role: "technologist", Name: "Алексей Руководитель", NGDU: 9101},
		{Login: "demo.tech.a1", Role: "technologist", Name: "Анна Технолог", Manager: "demo.leader.a", NGDU: 9101, Department: 9111},
		{Login: "demo.tech.a2", Role: "technologist", Name: "Борис Технолог", Manager: "demo.leader.a", NGDU: 9101, Department: 9112},
		{Login: "demo.tech.a3", Role: "technologist", Name: "Вера Технолог", Manager: "demo.leader.a", NGDU: 9101, Department: 9113},
		{Login: "demo.tech.a4", Role: "technologist", Name: "Глеб Технолог", Manager: "demo.leader.a", NGDU: 9101, Department: 9111},
		{Login: "demo.leader.b", Role: "technologist", Name: "Елена Руководитель", NGDU: 9102},
		{Login: "demo.tech.b1", Role: "technologist", Name: "Денис Технолог", Manager: "demo.leader.b", NGDU: 9102, Department: 9121},
		{Login: "demo.tech.b2", Role: "technologist", Name: "Ирина Технолог", Manager: "demo.leader.b", NGDU: 9102, Department: 9122},
		{Login: "demo.viewer.b1", Role: "viewer", Name: "Олег Наблюдатель", Manager: "demo.leader.b", NGDU: 9102, Department: 9123},
	}
	for i := range p.Personas {
		v := &p.Personas[i]
		v.Funds = []string{"operational", "presentation"}
		keys := append([]domain.Permission{}, domain.BuiltinAccessPermissions(v.Role)...)
		if v.Role != "viewer" {
			keys = append(keys, "analytics.read", "wells.read", "wells.update", "work_records.read", "work_records.update", "work_records.import", "work_records.export", "work_records.history.read", "equipment_passports.read", "equipment_passports.update", "equipment_passports.history.read", "equipment_passports.import", "equipment_passports.export")
		} else {
			keys = append(keys, "equipment_passports.read", "equipment_passports.history.read", "equipment_passports.export")
		}
		if strings.Contains(v.Login, "leader") {
			keys = append(keys, "users.read", "users.create", "users.update", "users.scope.assign", "users.roles.assign", "users.groups.assign", "roles.read", "groups.read")
		}
		slices.Sort(keys)
		v.Permissions = slices.Compact(keys)
	}

	// Cohort hash uses the existing immutable binding format, not mutable metadata.
	type binding struct {
		ID                 int64
		UnitekID, ArmitsID *int64
		Revision           int64
	}
	bs := make([]binding, 0, 100)
	for _, m := range p.Members {
		u, a := m.UnitekID, m.ArmitsID
		bs = append(bs, binding{m.WellID, &u, &a, 1})
	}
	raw, _ := json.Marshal(bs)
	sum := sha256.Sum256(raw)
	p.CohortHash = hex.EncodeToString(sum[:])
	raw, _ = json.Marshal(p)
	sum = sha256.Sum256(raw)
	p.Fingerprint = hex.EncodeToString(sum[:])
	return p, nil
}

// StreamDevTelemetry выдаёт ограниченный канонический поток.
func StreamDevTelemetry(ctx context.Context, p domain.DevSeedPlan, ordinal int, emit func(domain.DevMeasurement) error) error {
	return domain.StreamDevTelemetry(ctx, p, ordinal, emit)
}

type DevDomainClient interface {
	ExecuteDevOperation(context.Context, domain.DevSeedPlan, domain.DevSeedOperation) ([]byte, error)
}
type DevSeedJournal interface {
	BeginDevOperation(context.Context, string, domain.DevSeedOperation) (domain.DevSeedOperation, error)
	CompleteDevOperation(context.Context, string, domain.DevSeedOperation, []byte) error
	CompleteDevPhase(context.Context, string, string, bool) error
}

// DevOperationID сохраняет UUID даже после неизвестного результата commit.
func DevOperationID(p domain.DevSeedPlan, key string) string {
	sum := sha256.Sum256([]byte(p.Fingerprint + "|" + key))
	sum[6] = (sum[6] & 15) | 0x50
	sum[8] = (sum[8] & 63) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// PopulateDevDataset возобновляет только незавершённые операции через штатные receipts.
func PopulateDevDataset(ctx context.Context, p domain.DevSeedPlan, client DevDomainClient, store DevSeedJournal) (domain.DevSeedResult, error) {
	keys := []string{"activate", "roles", "accounts", "profiles", "managers", "enrollment", "work-active", "equipment", "archive-works", "work-replacements", "passport-replacements", "corrections", "lifecycle", "notifications", "failed-collections", "verify"}
	for _, key := range keys {
		if e := ctx.Err(); e != nil {
			return domain.DevSeedResult{}, e
		}
		op, e := store.BeginDevOperation(ctx, p.DatasetVersion, domain.DevSeedOperation{Key: key, Kind: key, RequestID: DevOperationID(p, key)})
		if e != nil {
			return domain.DevSeedResult{}, e
		}
		// Последняя verify проверяет текущий доступ и данные: старый receipt её не заменяет.
		if op.State != "completed" || key == "verify" {
			receipt, e := client.ExecuteDevOperation(ctx, p, op)
			if e != nil {
				return domain.DevSeedResult{State: "pending", Phase: key}, fmt.Errorf("dev phase %s: %w", key, e)
			}
			if e = store.CompleteDevOperation(ctx, p.DatasetVersion, op, receipt); e != nil {
				return domain.DevSeedResult{}, e
			}
		}
		if e = store.CompleteDevPhase(ctx, p.DatasetVersion, key, false); e != nil {
			return domain.DevSeedResult{}, e
		}
	}
	if e := store.CompleteDevPhase(ctx, p.DatasetVersion, "verified", true); e != nil {
		return domain.DevSeedResult{State: "pending", Phase: "verify"}, fmt.Errorf("dev phase verify: %w", e)
	}
	return domain.DevSeedResult{State: "ready", Phase: "verified"}, nil
}
