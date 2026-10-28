package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"time"

	exportschema "github.com/effitech-pulse/pulse-contracts/http/tableexports/v1"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type TableExportEncoder interface {
	EncodeTableExport(context.Context, domain.ExportDocument, domain.ExportFormat) (domain.TableExportFile, error)
}
type TableExportDependencies struct {
	Catalog            *Catalog
	Access             *Access
	ML                 *ML
	Integrations       *Integrations
	Checks             *Checks
	FileJobs           *FileJobs
	Events             *Events
	EquipmentPassports *EquipmentPassports
	WorkRecords        *WorkRecords
	Parameters         *Parameters
}
type tableExportProvider func(context.Context, domain.TableExportSelection) (domain.ExportDocument, error)
type exportAuthorityStore interface {
	Authorization(context.Context, int64) (domain.AuthorizationSnapshot, error)
}
type TableExports struct {
	deps      TableExportDependencies
	encoder   TableExportEncoder
	providers map[string]tableExportProvider
	authority exportAuthorityStore
}

func NewTableExports(deps TableExportDependencies, encoder TableExportEncoder) *TableExports {
	s := &TableExports{deps: deps, encoder: encoder, providers: map[string]tableExportProvider{}}
	if deps.Catalog != nil {
		s.authority, _ = deps.Catalog.store.(exportAuthorityStore)
	}
	for _, key := range []string{"people", "audit", "ingestlogs", "manualchecks", "filejobs", "wellhistory", "equipmenthistory", "workrecords", "workhistory", "events", "access-users", "access-roles", "access-groups", "wells", "alerts", "overview-attention", "run-snapshot", "calculation-runs", "telemetry", "connections"} {
		s.providers[key] = s.readReport
	}
	return s
}
func invalidExport() error { return domain.NewError(domain.Invalid, "invalid_table_export") }
func unavailableExport() error {
	return domain.NewError(domain.Unavailable, "table_export_unavailable")
}
func exportChanged() error   { return domain.NewError(domain.Duplicate, "table_export_source_changed") }
func exportRowsLimit() error { return &domain.ExportLimitError{Reason: "rows"} }
func (s *TableExports) currentAuthority(ctx context.Context) (domain.AuthorizationSnapshot, error) {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || !p.Authenticated || p.Authorization == nil {
		return domain.AuthorizationSnapshot{}, domain.NewError(domain.Unauthorized, "Войдите в систему")
	}
	if p.AccountID == nil {
		if p.CompatibilityAuthority() {
			return *p.Authorization, nil
		}
		return domain.AuthorizationSnapshot{}, domain.NewError(domain.Forbidden, "authorization required")
	}
	if s.authority == nil {
		return domain.AuthorizationSnapshot{}, unavailableExport()
	}
	var a domain.AuthorizationSnapshot
	var e error
	if token, ok := ctx.Value(tableExportSessionKey{}).(string); ok {
		if s.deps.Access == nil || token == "" {
			return a, domain.NewError(domain.Unauthorized, "Войдите в систему")
		}
		var view domain.AccountAccessView
		view, e = s.deps.Access.SessionView(ctx, token)
		a = view.Authorization
		if e == nil && a.AccountID != *p.AccountID {
			return a, domain.NewError(domain.Unauthorized, "Войдите в систему")
		}
	} else {
		a, e = s.authority.Authorization(ctx, *p.AccountID)
	}
	if e != nil {
		return a, e
	}
	if !a.Active || a.Epoch != p.Authorization.Epoch {
		return a, domain.NewError(domain.Unauthorized, "Полномочия изменены; войдите снова")
	}
	if a.GraphRevision != p.Authorization.GraphRevision {
		return a, exportChanged()
	}
	return a, nil
}
func exportDataset(report, view string) string {
	switch report {
	case "connections":
		return "connections"
	case "access-users":
		return "access_users"
	case "access-roles":
		return "access_roles"
	case "access-groups":
		return "access_groups"
	case "wells":
		if view == "fund" {
			return "fund"
		}
		return "wells"
	case "overview-attention", "run-snapshot":
		return "alerts"
	}
	return report
}
func (s *TableExports) Export(ctx context.Context, in domain.TableExportRequest) (file domain.TableExportFile, err error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	boundary := &exportBoundary{wells: map[int64]bool{}, people: map[int64]bool{}}
	ctx = context.WithValue(ctx, exportBoundaryKey{}, boundary)
	defer func() {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			file = domain.TableExportFile{}
			err = domain.NewError(domain.Kind("table_export_timeout"), "table_export_timeout")
		}
	}()
	schema, ok := exportschema.Get(in.ReportKey, in.View, in.SchemaVersion)
	reader, registered := s.providers[in.ReportKey]
	if !ok || !registered || in.Format != "csv" && in.Format != "xlsx" || len(in.Columns) == 0 || len(in.Columns) > 64 || s.encoder == nil {
		return file, invalidExport()
	}
	seen := map[string]bool{}
	columns := make([]domain.ExportColumn, 0, len(in.Columns))
	for _, key := range in.Columns {
		found := false
		for _, col := range schema.Columns {
			if col.Key == key {
				columns = append(columns, domain.ExportColumn{Key: key, Header: col.Header, Kind: domain.ExportKind(col.Kind)})
				found = true
				break
			}
		}
		if !found || seen[key] {
			return file, invalidExport()
		}
		seen[key] = true
	}
	if err = validateExportContext(schema.ContextKeys, in); err != nil {
		return file, err
	}
	raw, e := json.Marshal(in.Query)
	if e != nil {
		return file, tableInvalid()
	}
	query, e := NormalizeTableQuery(exportDataset(in.ReportKey, in.View), string(raw))
	if e != nil {
		return file, e
	}
	before, e := s.currentAuthority(ctx)
	if e != nil {
		return file, e
	}
	if in.Context.GraphRevision != nil && *in.Context.GraphRevision != before.GraphRevision {
		return file, exportChanged()
	}
	selection := domain.TableExportSelection{ReportKey: in.ReportKey, View: in.View, SchemaVersion: in.SchemaVersion, Query: query, ColumnKeys: slices.Clone(in.Columns), Context: in.Context, Limit: 50000}
	if e = s.guard(ctx, selection); e != nil {
		return file, e
	}
	document, e := reader(ctx, selection)
	if e != nil {
		return file, e
	}
	if len(document.Rows) > selection.Limit {
		return file, exportRowsLimit()
	}
	document.Columns = columns
	document.Metadata.ReportKey = in.ReportKey
	document.Metadata.View = in.View
	document.Metadata.SchemaVersion = in.SchemaVersion
	document.Metadata.GeneratedAt = time.Now()
	document.Metadata.Query = query
	document.Metadata.Context = in.Context
	document.Metadata.GraphRevision = &before.GraphRevision
	if len(document.Rows) == 0 {
		file.Empty = true
	} else {
		file, e = s.encoder.EncodeTableExport(ctx, document, in.Format)
		if e != nil {
			return domain.TableExportFile{}, e
		}
	}
	if !file.Empty {
		file.Filename = schema.Title + "_" + document.Metadata.GeneratedAt.Format("2006-01-02_15-04-05") + "." + string(in.Format)
	}
	if e = ctx.Err(); e != nil {
		return domain.TableExportFile{}, e
	}
	after, e := s.currentAuthority(ctx)
	if e != nil {
		return domain.TableExportFile{}, e
	}
	if !reflect.DeepEqual(before, after) {
		return domain.TableExportFile{}, exportChanged()
	}
	if e = s.guard(ctx, selection); e != nil {
		return domain.TableExportFile{}, e
	}
	if e = s.validateBoundary(ctx, boundary); e != nil {
		return domain.TableExportFile{}, e
	}
	return file, nil
}
func validateExportContext(allowed []string, in domain.TableExportRequest) error {
	c := in.Context
	for _, item := range []struct {
		key     string
		present bool
	}{{"well_id", c.WellID != nil}, {"record_id", c.RecordID != nil}, {"run_id", c.RunID != nil}, {"graph_revision", c.GraphRevision != nil}, {"archive", c.Archive != ""}, {"start", c.Start != nil}, {"end", c.End != nil}, {"channels", c.Channels != nil}} {
		if item.present && !slices.Contains(allowed, item.key) {
			return invalidExport()
		}
	}
	for _, id := range []*int64{c.WellID, c.RecordID, c.RunID, c.GraphRevision} {
		if id != nil && *id < 1 {
			return invalidExport()
		}
	}
	if slices.Contains(allowed, "well_id") && c.WellID == nil {
		return invalidExport()
	}
	if slices.Contains(allowed, "record_id") && c.RecordID == nil {
		return invalidExport()
	}
	if slices.Contains(allowed, "archive") && c.Archive != "current" && c.Archive != "archived" && c.Archive != "all" {
		return invalidExport()
	}
	if in.ReportKey == "telemetry" && (c.Start == nil || c.End == nil || !c.Start.Before(*c.End) || len(c.Channels) == 0 || len(c.Channels) > 64) {
		return invalidExport()
	}
	return nil
}

type tableExportSessionKey struct{}

// WithTableExportSession сохраняет credential только в request context для финальной проверки сеанса.
func WithTableExportSession(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, tableExportSessionKey{}, token)
}

type exportBoundary struct{ wells, people map[int64]bool }
type exportBoundaryKey struct{}

func recordExportWells(ctx context.Context, ids ...int64) {
	if b, ok := ctx.Value(exportBoundaryKey{}).(*exportBoundary); ok {
		for _, id := range ids {
			b.wells[id] = true
		}
	}
}
func recordExportPeople(ctx context.Context, rows []domain.EmployeeProfile) {
	if b, ok := ctx.Value(exportBoundaryKey{}).(*exportBoundary); ok {
		for _, row := range rows {
			b.people[row.ID] = true
			if row.Manager != nil {
				b.people[row.Manager.ID] = true
			}
		}
	}
}
func (s *TableExports) validateBoundary(ctx context.Context, b *exportBoundary) error {
	wells, people := make([]int64, 0, len(b.wells)), make([]int64, 0, len(b.people))
	for id := range b.wells {
		wells = append(wells, id)
	}
	for id := range b.people {
		people = append(people, id)
	}
	if len(wells) > 0 {
		store, ok := s.deps.Catalog.store.(interface {
			ValidateExportWells(context.Context, []int64, string) error
		})
		if !ok {
			return unavailableExport()
		}
		version := ""
		if s.deps.ML != nil && s.deps.ML.IsCohort() {
			version = s.deps.ML.options.CohortVersion
		}
		if e := store.ValidateExportWells(ctx, wells, version); e != nil {
			return e
		}
	}
	if len(people) > 0 {
		store, ok := s.deps.Access.store.(interface {
			ValidateExportPeople(context.Context, int64, []int64) error
		})
		if !ok {
			return unavailableExport()
		}
		p, _ := domain.CurrentPrincipal(ctx)
		if p.AccountID == nil {
			return invalidExport()
		}
		if e := store.ValidateExportPeople(ctx, *p.AccountID, people); e != nil {
			return e
		}
	}
	return nil
}
