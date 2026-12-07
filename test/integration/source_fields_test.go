package integration

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func sourceFieldsFixture(t *testing.T) (*pgxpool.Pool, *postgres.Repository, *service.Integrations, context.Context, int64) {
	t.Helper()
	p := testDB(t)
	r := postgres.New(p)
	actor := rbacReadUser(t, p, "source-fields-admin", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read", "telemetry.read", "telemetry.import", "integrations.read", "integrations.create", "integrations.update", "integrations.status", "integrations.ingest")
	if _, e := p.Exec(context.Background(), `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1;`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(context.Background(), `INSERT INTO well(ngdu,department)VALUES(0,0),(0,0)`); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(context.Background(), actor)
	if e != nil {
		t.Fatal(e)
	}
	ctx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &actor, Authorization: &a, Authenticated: true, Mechanism: "session"}), domain.RBACEnforce)
	return p, r, service.NewIntegrations(r, nil, nil), ctx, actor
}
func fieldsUpdate(c domain.SourceFieldCatalog) domain.SourceFieldsUpdate {
	out := domain.SourceFieldsUpdate{ExpectedRevision: c.Revision}
	for _, f := range c.Fields {
		out.Fields = append(out.Fields, domain.SourceFieldEdit{Key: f.Key, SourceFieldOptions: domain.SourceFieldOptions{Name: f.Name, Type: f.Type, Purpose: f.Purpose, ColumnEnabled: f.ColumnEnabled, FilterEnabled: f.FilterEnabled, SortEnabled: f.SortEnabled}})
	}
	return out
}
func TestSourceFieldsFlagsTypedHistoryAndLegacyEdit(t *testing.T) {
	p, r, s, ctx, _ := sourceFieldsFixture(t)
	source, e := s.Save(ctx, "", domain.SourceInput{TelemetrySource: domain.TelemetrySource{Name: "Источник", Kind: "json_push", WellIdentity: "pulse", WellField: "w", TimeField: "t", IntervalSeconds: 5, Mappings: []domain.Mapping{{Field: "n", Parameter: "load", Unit: "%", Scale: 1}, {Field: "s", Parameter: "limit", IsSet: true, Unit: "%", Scale: 1}, {Field: "flag", Parameter: "flag", Scale: 1, ReportField: &domain.SourceFieldOptions{Name: "Флаг", Type: "boolean", Purpose: "attribute"}}, {Field: "label", Parameter: "label", Scale: 1, ReportField: &domain.SourceFieldOptions{Name: "Метка", Type: "string", Purpose: "attribute"}}, {Field: "date", Parameter: "date", Scale: 1, ReportField: &domain.SourceFieldOptions{Name: "Дата", Type: "datetime", Purpose: "attribute"}}}}})
	if e != nil {
		t.Fatal(e)
	}
	source, e = s.Status(ctx, source.ID, "running")
	if e != nil {
		t.Fatal(e)
	}
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	rows := []map[string]any{{"w": "1", "t": at, "n": 0., "s": 40., "flag": false, "label": "Норма", "date": "2025-01-01T00:00:00Z"}, {"w": "2", "t": at, "n": 50., "s": 65.}}
	out, e := s.Ingest(ctx, source.ID, rows)
	if e != nil || out.Accepted != 2 {
		t.Fatal(out, e)
	}
	attrAt := at.Add(time.Minute)
	out, e = s.Ingest(ctx, source.ID, []map[string]any{{"w": "1", "t": attrAt, "flag": false}})
	if e != nil || out.Accepted != 1 {
		t.Fatal("attribute-only dropped", out, e)
	}
	var count int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM telemetry_measurement WHERE source_id=$1`, source.ID).Scan(&count); e != nil || count != 2 {
		t.Fatal("attributes leaked empty/nonnumeric points into telemetry", count, e)
	}
	var value string
	if e = p.QueryRow(ctx, `SELECT value::text FROM source_attribute WHERE source_id=$1 AND field_id='flag' AND measured_at=$2`, source.ID, attrAt).Scan(&value); e != nil || value != "false" {
		t.Fatal(value, e)
	}
	catalog, e := s.Fields(ctx, source.ID)
	if e != nil {
		t.Fatal(e)
	}
	edit := fieldsUpdate(catalog)
	edit.Fields[0].FilterEnabled = true
	edit.Fields[0].SortEnabled = true
	updated, e := s.SaveFields(ctx, source.ID, edit)
	if e != nil || updated.Fields[0].ColumnEnabled || !updated.Fields[0].FilterEnabled || !updated.Fields[0].SortEnabled || updated.Revision != catalog.Revision+1 {
		t.Fatal(updated, e)
	}
	if _, e = s.SaveFields(ctx, source.ID, edit); e == nil {
		t.Fatal("stale revision accepted")
	}
	stored, e := r.Source(ctx, source.ID)
	if e != nil || stored.Status != "running" {
		t.Fatal("metadata changed running status", stored, e)
	}
	out, e = s.Ingest(ctx, source.ID, rows)
	if e != nil || out.Duplicates != 2 {
		t.Fatal("metadata-only new profile rejected identical old history", out, e)
	}
	// A legacy editor has no report_field property. Its full save cannot reset it.
	for i := range stored.Mappings {
		stored.Mappings[i].ReportField = nil
	}
	stored.Name = "Переименованный источник"
	saved, e := s.Save(ctx, source.ID, domain.SourceInput{TelemetrySource: stored})
	if e != nil {
		t.Fatal(e)
	}
	catalog, e = s.Fields(ctx, source.ID)
	if e != nil || !catalog.Fields[0].FilterEnabled || catalog.Fields[2].Type != "boolean" || catalog.Fields[2].Purpose != "attribute" || catalog.Fields[1].Purpose != "setpoint" {
		t.Fatal("legacy save erased dictionary", catalog, e)
	}
	// Disabling publication cannot unlock previously published history.
	disabled := fieldsUpdate(catalog)
	disabled.Fields[0].FilterEnabled = false
	disabled.Fields[0].SortEnabled = false
	catalog, e = s.SaveFields(ctx, source.ID, disabled)
	if e != nil {
		t.Fatal(e)
	}
	saved, e = r.Source(ctx, source.ID)
	if e != nil {
		t.Fatal(e)
	}
	saved.Mappings[0].Unit = "A"
	if _, e = s.Save(ctx, source.ID, domain.SourceInput{TelemetrySource: saved}); e == nil {
		t.Fatal("captured unit reinterpreted")
	}
	edit = fieldsUpdate(catalog)
	edit.Fields[0].Purpose = "attribute"
	if _, e = s.SaveFields(ctx, source.ID, edit); e == nil {
		t.Fatal("captured role reinterpreted")
	}
	// Explicit null is a history record, absence creates no record.
	if _, e = s.Status(ctx, source.ID, "running"); e != nil {
		t.Fatal(e)
	}
	nullAt := attrAt.Add(time.Minute)
	if _, e = s.Ingest(ctx, source.ID, []map[string]any{{"w": "1", "t": nullAt, "flag": nil}, {"w": "1", "t": nullAt.Add(time.Minute), "label": "Другая"}}); e != nil {
		t.Fatal(e)
	}
	if e = p.QueryRow(ctx, `SELECT count(*)FROM source_attribute WHERE source_id=$1 AND field_id='flag' AND measured_at>=$2`, source.ID, nullAt).Scan(&count); e != nil || count != 1 {
		t.Fatal("absent field became null history", count, e)
	}
}
func TestSourceFieldsDictionaryCurrentAuthority(t *testing.T) {
	p, _, s, ctx, actor := sourceFieldsFixture(t)
	source, e := s.Save(ctx, "", domain.SourceInput{TelemetrySource: domain.TelemetrySource{Name: "Источник", Kind: "json_push", WellField: "w", TimeField: "t", IntervalSeconds: 5, Mappings: []domain.Mapping{{Field: "n", Parameter: "n", Scale: 1}}}})
	if e != nil {
		t.Fatal(e)
	}
	catalog, e := s.Fields(ctx, source.ID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1)AND permission_key='integrations.read'`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Fields(ctx, source.ID); e == nil {
		t.Fatal("revoked read returned dictionary")
	}
	if _, e = s.SaveFields(ctx, source.ID, fieldsUpdate(catalog)); e == nil {
		t.Fatal("revoked prerequisite allowed dictionary update")
	}
}

func TestUnpublishedLegacyMappingRemainsEditable(t *testing.T) {
	p, _, s, ctx, _ := sourceFieldsFixture(t)
	source, e := s.Save(ctx, "", domain.SourceInput{TelemetrySource: domain.TelemetrySource{Name: "Legacy", Kind: "json_push", WellIdentity: "pulse", WellField: "w", TimeField: "t", IntervalSeconds: 5, Mappings: []domain.Mapping{{Field: "n", Parameter: "n", Scale: 1, Unit: "%"}}}})
	if e != nil {
		t.Fatal(e)
	}
	source, e = s.Status(ctx, source.ID, "running")
	if e != nil {
		t.Fatal(e)
	}
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	if _, e = s.Ingest(ctx, source.ID, []map[string]any{{"w": "1", "t": at, "n": 5.}}); e != nil {
		t.Fatal(e)
	}
	source.Mappings[0].Scale = 2
	saved, e := s.Save(ctx, source.ID, domain.SourceInput{TelemetrySource: source})
	if e != nil {
		t.Fatal("unpublished legacy mapping gained a new edit restriction", e)
	}
	if saved.Mappings[0].Scale != 2 || saved.Mappings[0].ReportField != nil {
		t.Fatal(saved)
	}
	var value float64
	if e = p.QueryRow(ctx, `SELECT (values->>'n')::float8 FROM telemetry_measurement WHERE source_id=$1 AND measured_at=$2`, source.ID, at).Scan(&value); e != nil || value != 5 {
		t.Fatal("legacy history rewritten", value, e)
	}
}
