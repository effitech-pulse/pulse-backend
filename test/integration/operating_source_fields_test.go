package integration

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestOperatingSourceFieldSnapshotPermissionsAndHistory(t *testing.T) {
	repo, ctx, pool := operatingFixtureDB(t)
	if _, err := pool.Exec(ctx, `INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['telemetry.read','integrations.read'])k WHERE name='operating-test'`); err != nil {
		t.Fatal(err)
	}
	auth, err := repo.Authorization(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	principal, _ := domain.CurrentPrincipal(ctx)
	principal.Authorization = &auth
	ctx = domain.WithPrincipal(ctx, principal)
	source := domain.TelemetrySource{ID: "field-source", Name: "Модуль уставок", ProfileVersion: 1, WellIdentity: "pulse", WellField: "well", TimeField: "time", Mappings: []domain.Mapping{{Field: "load", Parameter: "Ped_load", Scale: 1, Unit: "%", ReportField: &domain.SourceFieldOptions{Name: "Нагрузка", Type: "number", Purpose: "measurement", ColumnEnabled: true, FilterEnabled: true, SortEnabled: true}}, {Field: "hidden", Parameter: "hidden", Scale: 1}}}
	raw, _ := json.Marshal(source)
	if _, err = pool.Exec(ctx, `INSERT INTO telemetry_source(id,config)VALUES('field-source',$1)`, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO telemetry_source_profile(source_id,version,config)VALUES('field-source',1,$1)`, raw); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err = pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)VALUES('pulse:1',$1,'{"Ped_load":0}','','field-source'),('pulse:2',$1,'{"Ped_load":30}','','field-source')`, at); err != nil {
		t.Fatal(err)
	}
	query := domain.OperatingQuery{Mode: "current", AsOf: &domain.OperatingTime{Time: at}, SourceFields: &domain.OperatingSourceQuery{Columns: []string{"field-source:Ped_load"}, Presence: []string{"field-source"}, Query: domain.TableQuery{Version: 1, Sort: []domain.TableSort{{Field: "field-source:Ped_load", Direction: "desc"}}}}}
	policy := domain.OperatingPolicy{AppScope: "research"}
	snapshot, err := repo.ReadOperatingSnapshot(ctx, policy, query)
	if err != nil {
		t.Fatal(err)
	}
	report, err := domain.CalculateOperatingReport(query, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 2 || report.Items[0].WellID != 2 || string(report.Items[1].SourceValues["field-source:Ped_load"].Value) != "0" || report.Totals.WellCount != 2 {
		t.Fatalf("report %+v", report)
	}
	catalog, err := repo.OperatingSourceCatalog(ctx, policy)
	if err != nil || len(catalog) != 1 || catalog[0].SourceName != source.Name {
		t.Fatalf("catalog=%+v err=%v", catalog, err)
	}
	query.SourceFields.Query.Filters = []domain.TableFilter{{Field: "field-source:Ped_load", Op: "gt", Values: []json.RawMessage{json.RawMessage(`0`)}}}
	snapshot, err = repo.ReadOperatingSnapshot(ctx, policy, query)
	if err != nil {
		t.Fatal(err)
	}
	report, err = domain.CalculateOperatingReport(query, snapshot)
	if err != nil || len(report.Items) != 1 || report.Items[0].WellID != 2 || report.Totals.WellCount != 1 {
		t.Fatalf("strict %+v %v", report, err)
	}
	// Metadata publication changes remain compatible with captured physical values.
	source.Mappings[0].ReportField.Name = "Новая подпись"
	source.ProfileVersion = 2
	raw, _ = json.Marshal(source)
	if _, err = pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='field-source'`, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.ReadOperatingSnapshot(ctx, policy, query); err != nil {
		t.Fatal(err)
	}
	// A legacy profile with different physical units must not be re-labelled.
	source.Mappings[0].Unit = "A"
	raw, _ = json.Marshal(source)
	if _, err = pool.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='field-source'`, raw); err != nil {
		t.Fatal(err)
	}
	query.SourceFields.Query.Filters = nil
	query.SourceFields.Query.Sort = nil
	query.SourceFields.Presence = nil
	snapshot, err = repo.ReadOperatingSnapshot(ctx, policy, query)
	if err != nil {
		t.Fatal(err)
	}
	report, err = domain.CalculateOperatingReport(query, snapshot)
	if err != nil || report.Items[0].SourceValues["field-source:Ped_load"].Reason != "mapping_history_changed" {
		t.Fatalf("history %+v %v", report, err)
	}
	if _, err = pool.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='telemetry.read'`); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.ReadOperatingSnapshot(ctx, policy, query); err == nil {
		t.Fatal("revoked source value permission accepted")
	}
}

func TestOperatingSourceTypedAttributesAndSetpointAsOf(t *testing.T) {
	repo, ctx, pool := operatingFixtureDB(t)
	if _, err := pool.Exec(ctx, `INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['telemetry.read','integrations.read'])k WHERE name='operating-test'`); err != nil {
		t.Fatal(err)
	}
	auth, err := repo.Authorization(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	principal, _ := domain.CurrentPrincipal(ctx)
	principal.Authorization = &auth
	ctx = domain.WithPrincipal(ctx, principal)
	source := domain.TelemetrySource{ID: "attributes", Name: "Режим и уставки", WellIdentity: "pulse", ProfileVersion: 1, WellField: "well", TimeField: "time"}
	for _, field := range []struct{ key, typ, purpose string }{{"enabled", "boolean", "attribute"}, {"name", "string", "attribute"}, {"sampled", "datetime", "attribute"}, {"limit", "number", "setpoint"}} {
		source.Mappings = append(source.Mappings, domain.Mapping{Field: field.key, Parameter: field.key, Scale: 1, IsSet: field.purpose == "setpoint", ReportField: &domain.SourceFieldOptions{Name: field.key, Type: field.typ, Purpose: field.purpose, ColumnEnabled: true, FilterEnabled: true, SortEnabled: true}})
	}
	raw, _ := json.Marshal(source)
	if _, err = pool.Exec(ctx, `INSERT INTO telemetry_source(id,config)VALUES('attributes',$1)`, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO telemetry_source_profile(source_id,version,config)VALUES('attributes',1,$1)`, raw); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	old := at.Add(-time.Hour)
	future := at.Add(time.Hour)
	if _, err = pool.Exec(ctx, `INSERT INTO source_attribute(source_id,profile_version,well_id,field_id,measured_at,value_type,value,quality)VALUES('attributes',1,1,'enabled',$1,'boolean','false',''),('attributes',1,2,'enabled',$1,'boolean','true',''),('attributes',1,1,'name',$1,'string','"=literal"',''),('attributes',1,1,'sampled',$1,'datetime','"2026-01-01T00:00:00Z"','')`, old); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO telemetry_setpoint(source_id,profile_version,well_id,field_id,valid_from,value,quality)VALUES('attributes',1,1,'limit',$1,0,''),('attributes',1,1,'limit',$2,100,'')`, old, future); err != nil {
		t.Fatal(err)
	}
	query := domain.OperatingQuery{Mode: "current", AsOf: &domain.OperatingTime{Time: at}, SourceFields: &domain.OperatingSourceQuery{Columns: []string{"attributes:enabled", "attributes:limit", "attributes:name", "attributes:sampled"}, Presence: []string{"attributes"}, Query: domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "attributes:enabled", Op: "in", Values: []json.RawMessage{json.RawMessage(`false`)}}}}}}
	snapshot, err := repo.ReadOperatingSnapshot(ctx, domain.OperatingPolicy{AppScope: "research"}, query)
	if err != nil {
		t.Fatal(err)
	}
	report, err := domain.CalculateOperatingReport(query, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Items) != 1 || report.Items[0].WellID != 1 {
		t.Fatalf("rows %+v", report.Items)
	}
	values := report.Items[0].SourceValues
	if string(values["attributes:enabled"].Value) != "false" || string(values["attributes:limit"].Value) != "0" || values["attributes:limit"].ValidTo == nil || !values["attributes:limit"].ValidTo.Equal(future) {
		t.Fatalf("values %+v", values)
	}
	if string(values["attributes:name"].Value) != `"=literal"` || string(values["attributes:sampled"].Value) != `"2026-01-01T00:00:00Z"` {
		t.Fatalf("typed values %+v", values)
	}
}
