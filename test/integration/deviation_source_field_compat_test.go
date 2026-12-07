package integration

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func TestDeviationHistorySurvivesReportFieldPublication(t *testing.T) {
	pool, _, ctx, _, well, basis, _ := deviationFixture(t)
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT config FROM telemetry_source WHERE id='obs'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO telemetry_source_profile(source_id,version,config)VALUES('obs',1,$1)`, raw); err != nil {
		t.Fatal(err)
	}
	var source domain.TelemetrySource
	if err := json.Unmarshal(raw, &source); err != nil {
		t.Fatal(err)
	}
	source.ProfileVersion = 2
	source.Mappings[0].ReportField = &domain.SourceFieldOptions{Name: "Нагрузка в отчёте", Type: "number", Purpose: "measurement", ColumnEnabled: true, FilterEnabled: true, SortEnabled: true}
	raw, _ = json.Marshal(source)
	if _, err := pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
		t.Fatal(err)
	}
	repo := postgres.New(pool)
	report, err := repo.ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, basis.Query, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
	if err != nil || len(report.Items) != 1 || report.Items[0].Status != "deviation" {
		t.Fatalf("publication hid existing deviation: %+v %v", report, err)
	}
	// The same metadata-only exemption must never ignore a physical conversion.
	source.Mappings[0].Scale = 2
	raw, _ = json.Marshal(source)
	if _, err := pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
		t.Fatal(err)
	}
	query := basis.Query
	query.View = "all"
	report, err = repo.ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, query, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
	if err != nil || len(report.Items) != 1 || report.Items[0].Reason != "incompatible_mapping_history" || report.Items[0].Context != nil {
		t.Fatalf("physical mapping accepted: %+v %v", report, err)
	}
}

func TestDeviationPairRequiresNumericRoles(t *testing.T) {
	pool, _, ctx, actor, _, _, _ := deviationFixture(t)
	if _, err := pool.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,'integrations.update' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING;`, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, actor); err != nil {
		t.Fatal(err)
	}
	repo := postgres.New(pool)
	auth, err := repo.Authorization(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	principal, _ := domain.CurrentPrincipal(ctx)
	principal.Authorization = &auth
	ctx = domain.WithPrincipal(ctx, principal)
	var source domain.TelemetrySource
	var pair domain.DeviationPair
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT config FROM telemetry_source WHERE id='obs'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &source); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT config FROM deviation_pair WHERE pair_id='load'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &pair); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		index         int
		kind, purpose string
		invalid       bool
	}{
		{"legacy defaults", 0, "", "", false},
		{"measurement", 0, "number", "measurement", false},
		{"numeric fact attribute", 0, "number", "attribute", true},
		{"text fact attribute", 0, "string", "attribute", true},
		{"numeric running attribute", 2, "number", "attribute", true},
		{"text running attribute", 2, "string", "attribute", true},
		{"numeric setting attribute", 1, "number", "attribute", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := source
			current.Mappings = append([]domain.Mapping(nil), source.Mappings...)
			if tc.kind != "" {
				current.Mappings[tc.index].ReportField = &domain.SourceFieldOptions{Type: tc.kind, Purpose: tc.purpose}
			}
			raw, _ := json.Marshal(current)
			if _, err := pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
				t.Fatal(err)
			}
			_, err := repo.SaveDeviationPair(ctx, pair)
			if !tc.invalid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var inputErr *domain.Error
			if !errors.As(err, &inputErr) || inputErr.Kind != domain.Invalid {
				t.Fatalf("want input error, got %v", err)
			}
		})
	}
	// Physical units have to match for a newly saved configuration. Legacy reads
	// still return their established unavailable reason instead of a new API error.
	for _, tc := range []struct {
		name, factUnit, settingUnit string
		relative, invalid           bool
	}{
		{"matching percent", "%", "%", true, false},
		{"Celsius absolute", "°C", "°C", false, false},
		{"Celsius relative", "°C", "°C", true, true},
		{"incompatible units", "°C", "°F", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := source
			current.Mappings = append([]domain.Mapping(nil), source.Mappings...)
			current.Mappings[0].Unit, current.Mappings[1].Unit = tc.factUnit, tc.settingUnit
			raw, _ := json.Marshal(current)
			if _, err := pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
				t.Fatal(err)
			}
			candidate := pair
			candidate.Unit, candidate.SetpointUnit, candidate.RelativeAllowed = tc.factUnit, tc.settingUnit, tc.relative
			_, err := repo.SaveDeviationPair(ctx, candidate)
			if !tc.invalid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var inputErr *domain.Error
			if !errors.As(err, &inputErr) || inputErr.Kind != domain.Invalid {
				t.Fatalf("want input error, got %v", err)
			}
		})
	}

}

func TestDeviationCatalogSkipsIncompatibleLegacyPair(t *testing.T) {
	pool, _, ctx, _, well, basis, _ := deviationFixture(t)
	repo := postgres.New(pool)
	var source domain.TelemetrySource
	var pair domain.DeviationPair
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT config FROM telemetry_source WHERE id='obs'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &source); err != nil {
		t.Fatal(err)
	}
	source.Mappings = append(source.Mappings, domain.Mapping{Parameter: "asset_rating", Unit: "%", ReportField: &domain.SourceFieldOptions{Type: "number", Purpose: "attribute"}})
	raw, _ = json.Marshal(source)
	if _, err := pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT config FROM deviation_pair WHERE pair_id='load'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &pair); err != nil {
		t.Fatal(err)
	}
	pair.PairID, pair.MeasurementChannel, pair.MeasurementFieldID = "old-attribute", "asset_rating", "obs:asset_rating"
	raw, _ = json.Marshal(pair)
	if _, err := pool.Exec(ctx, `INSERT INTO deviation_pair(pair_id,source_id,config)VALUES('old-attribute','obs',$1)`, raw); err != nil {
		t.Fatal(err)
	}
	catalog, err := repo.DeviationCatalog(ctx, domain.OperatingPolicy{AppScope: "research"})
	if err != nil || len(catalog) != 1 || catalog[0].PairID != "load" {
		t.Fatalf("legacy pair blocked valid catalog: %+v %v", catalog, err)
	}
	q := basis.Query
	q.PairID = "old-attribute"
	_, err = repo.ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, q, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
	var configErr *domain.PassportError
	if !errors.As(err, &configErr) || configErr.Code != "invalid_pair_configuration" {
		t.Fatalf("legacy attribute pair read allowed: %v", err)
	}
	// Mismatched units in historical configuration retain row-level unavailability.
	pair.PairID, pair.MeasurementChannel, pair.MeasurementFieldID = "load", "Ped_load", "obs:Ped_load"
	pair.SetpointUnit = "Hz"
	source.Mappings[1].Unit = "Hz"
	raw, _ = json.Marshal(source)
	if _, err = pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(pair)
	if _, err = pool.Exec(ctx, `UPDATE deviation_pair SET config=$1 WHERE pair_id='load'`, raw); err != nil {
		t.Fatal(err)
	}
	q.PairID, q.View = "load", "all"
	report, err := repo.ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, q, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
	if err != nil || len(report.Items) != 1 || report.Items[0].Reason != "incompatible_units" {
		t.Fatalf("legacy unit semantics changed: %+v %v", report, err)
	}
	// An old Celsius capability flag cannot enable a new relative report.
	pair.Unit, pair.SetpointUnit, pair.RelativeAllowed = "°C", "°C", true
	source.Mappings[0].Unit, source.Mappings[1].Unit = "°C", "°C"
	raw, _ = json.Marshal(source)
	if _, err = pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(pair)
	if _, err = pool.Exec(ctx, `UPDATE deviation_pair SET config=$1 WHERE pair_id='load'`, raw); err != nil {
		t.Fatal(err)
	}
	catalog, err = repo.DeviationCatalog(ctx, domain.OperatingPolicy{AppScope: "research"})
	if err != nil || len(catalog) != 1 || catalog[0].RelativeAllowed {
		t.Fatalf("legacy Celsius relative exposed: %+v %v", catalog, err)
	}
	q.Mode = "percent"
	_, err = repo.ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, q, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
	var inputErr *domain.Error
	if !errors.As(err, &inputErr) || inputErr.Kind != domain.Invalid {
		t.Fatalf("legacy Celsius relative query allowed: %v", err)
	}

}
