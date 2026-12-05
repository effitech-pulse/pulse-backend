package integration

import (
	"encoding/json"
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
