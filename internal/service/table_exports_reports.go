package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	exportschema "github.com/effitech-pulse/pulse-contracts/http/tableexports/v1"
)

func (s *TableExports) guard(ctx context.Context, in domain.TableExportSelection) error {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || !p.Authenticated || p.Authorization == nil {
		return domain.NewError(domain.Unauthorized, "Войдите в систему")
	}
	keys := []domain.Permission{}
	switch in.ReportKey {
	case "people":
		if s.deps.Access == nil {
			return unavailableExport()
		}
		_, _, e := s.deps.Access.peopleStore(ctx)
		return e
	case "audit":
		return requireFullApplicationScope(ctx, "audit.read")
	case "ingestlogs":
		keys = []domain.Permission{"integrations.logs.read"}
	case "manualchecks":
		keys = []domain.Permission{"checks.read"}
	case "filejobs":
		if s.deps.FileJobs == nil {
			return unavailableExport()
		}
		checked, _, _, e := s.deps.FileJobs.checks.authorize(ctx, *in.Context.WellID, "filechecks.read")
		if e != nil {
			return e
		}
		store, ok := s.deps.FileJobs.store.(interface {
			ValidateFileJobExport(context.Context, int64) error
		})
		if !ok {
			return unavailableExport()
		}
		return store.ValidateFileJobExport(checked, *in.Context.WellID)
	case "wellhistory":
		keys = []domain.Permission{"wells.history.read"}
	case "events":
		if s.deps.Events == nil {
			return unavailableExport()
		}
		_, e := s.deps.Events.readScope(ctx)
		return e
	case "access-users":
		keys = []domain.Permission{"users.read"}
	case "access-roles":
		keys = []domain.Permission{"roles.read"}
	case "access-groups":
		keys = []domain.Permission{"groups.read"}
	case "equipmenthistory":
		if e := passportServiceAuthority(ctx, "equipment_passports.export"); e != nil {
			return e
		}
		if e := passportServiceAuthority(ctx, "equipment_passports.history.read"); e != nil {
			return e
		}
		if s.deps.EquipmentPassports == nil {
			return unavailableExport()
		}
		_, e := s.deps.EquipmentPassports.Read(ctx, domain.PassportID(*in.Context.WellID))
		return e
	case "workrecords":
		if e := passportServiceAuthority(ctx, "work_records.export"); e != nil {
			return e
		}
		if e := passportServiceAuthority(ctx, "work_records.read"); e != nil {
			return e
		}
		if s.deps.WorkRecords == nil {
			return unavailableExport()
		}
		_, e := s.deps.WorkRecords.store.WorkTable(ctx, s.deps.WorkRecords.policy(), domain.PassportID(*in.Context.WellID), domain.TableRequest{Query: domain.TableQuery{Version: 1}, PageSize: 1})
		return e
	case "workhistory":
		if e := passportServiceAuthority(ctx, "work_records.export"); e != nil {
			return e
		}
		if e := passportServiceAuthority(ctx, "work_records.history.read"); e != nil {
			return e
		}
		if s.deps.WorkRecords == nil {
			return unavailableExport()
		}
		record, e := s.deps.WorkRecords.Read(ctx, domain.PassportID(*in.Context.RecordID))
		if e != nil {
			return e
		}
		if int64(record.WellID) != *in.Context.WellID {
			return domain.NewError(domain.Missing, "Работа не найдена")
		}
		return nil
	case "connections", "wells":
		keys = []domain.Permission{"wells.read", "wells.export"}
		if in.View == "fund" {
			keys = append(keys, "risks.read")
		}
	case "alerts", "overview-attention":
		keys = []domain.Permission{"risks.read", "risks.export"}
	case "run-snapshot":
		keys = []domain.Permission{"risks.read", "runs.export", "cohort.runs.read"}
	case "calculation-runs":
		keys = []domain.Permission{"runs.export"}
		if s.deps.ML != nil && s.deps.ML.IsCohort() {
			keys = append(keys, "cohort.runs.read")
		} else {
			keys = append(keys, "runs.read")
			if e := requireFullApplicationScope(ctx, "runs.read"); e != nil {
				return e
			}
		}
	case "telemetry":
		keys = []domain.Permission{"telemetry.read"}
	default:
		return invalidExport()
	}
	if s.deps.Catalog != nil && s.deps.Catalog.scope != nil && (in.ReportKey == "wells" || in.ReportKey == "connections" || in.ReportKey == "alerts" || in.ReportKey == "overview-attention" || in.ReportKey == "run-snapshot" || in.ReportKey == "calculation-runs") {
		if _, _, e := s.deps.Catalog.scope.Members(ctx); e != nil {
			return e
		}
	}
	// Export grants are always enforced on the server, including compatibility sessions.
	if e := p.Authorization.Require(keys...); e != nil {
		return e
	}
	if s.deps.ML != nil && s.deps.ML.IsCohort() && (in.ReportKey == "alerts" || in.ReportKey == "overview-attention" || in.ReportKey == "run-snapshot" || in.ReportKey == "wells" && in.View == "fund") {
		if in.Context.RunID == nil {
			return invalidExport()
		}
		current, e := s.deps.ML.snapshots.CohortSnapshot(ctx, s.deps.ML.options.CohortVersion, nil)
		if e != nil {
			return e
		}
		if current.RunID == nil || *current.RunID != *in.Context.RunID {
			if e = p.Authorization.Require("cohort.runs.read"); e != nil {
				return e
			}
		}
	}

	if in.Context.WellID != nil {
		if s.deps.Catalog == nil {
			return unavailableExport()
		}
		_, e := s.deps.Catalog.RequireWell(ctx, keys[0], *in.Context.WellID)
		return e
	}
	return nil
}
func exportString(v string) domain.ExportCell    { return domain.ExportCell{Text: &v} }
func exportFloat(v float64) domain.ExportCell    { return domain.ExportCell{Number: &v} }
func exportInt(v int64) domain.ExportCell        { return exportString(strconv.FormatInt(v, 10)) }
func exportBool(v bool) domain.ExportCell        { return domain.ExportCell{Boolean: &v} }
func exportNullable(v *string) domain.ExportCell { return domain.ExportCell{Text: v} }
func exportFallback(v *string, fallback string) domain.ExportCell {
	if v == nil || *v == "" {
		return exportString(fallback)
	}
	return exportString(*v)
}

var exportLocation = func() *time.Location {
	loc, e := time.LoadLocation("Europe/Moscow")
	if e != nil {
		return time.FixedZone("Europe/Moscow", 3*3600)
	}
	return loc
}()

func exportDateTime(t time.Time) string { return t.In(exportLocation).Format("02.01.2006 15:04:05") }
func exportDateText(t string) string {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if v, e := time.Parse(layout, t); e == nil {
			if layout == time.RFC3339Nano {
				return exportDateTime(v)
			}
			return v.Format("02.01.2006 15:04:05")
		}
	}
	return t
}
func projectExport[T any](in domain.TableExportSelection, rows domain.TableRows[T], err error, extractors map[string]func(T) domain.ExportCell) (domain.ExportDocument, error) {
	out := domain.ExportDocument{Rows: make([]domain.ExportRow, 0, len(rows.Items)), Metadata: domain.ExportMetadata{Context: in.Context}}
	if err != nil {
		return out, err
	}
	if rows.HasMore || len(rows.Items) > in.Limit {
		return out, exportRowsLimit()
	}
	schema, ok := exportschema.Get(in.ReportKey, in.View, in.SchemaVersion)
	if !ok {
		return out, invalidExport()
	}
	for _, column := range schema.Columns {
		if in.ReportKey == "telemetry" && strings.HasPrefix(column.Key, "parameter:") {
			selected := false
			for _, channel := range in.Context.Channels {
				if column.Key == "parameter:"+channel {
					selected = true
					break
				}
			}
			if !selected {
				continue
			}
		}
		if extractors[column.Key] == nil {
			return out, invalidExport()
		}
	}
	for _, key := range in.ColumnKeys {
		if extractors[key] == nil {
			return out, invalidExport()
		}
	}
	for _, item := range rows.Items {
		row := make(domain.ExportRow, 0, len(in.ColumnKeys))
		for _, key := range in.ColumnKeys {
			row = append(row, extractors[key](item))
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}
func workplaceExport(w domain.Workplace) string {
	organization, division, department := w.Organization, w.Division, w.Department
	note := "Не связано со справочником"
	if w.Reference != nil {
		d := fmt.Sprintf("ID %d", w.Reference.NGDUID)
		if w.ReferenceNames != nil {
			d = w.ReferenceNames.NGDU
		}
		division = &d
		dep := "ЦДНГ не указан"
		if w.Reference.DepartmentID != nil {
			dep = fmt.Sprintf("ID %d", *w.Reference.DepartmentID)
			if w.ReferenceNames != nil && w.ReferenceNames.Department != nil {
				dep = *w.ReferenceNames.Department
			}
		}
		department = &dep
		note = "Текстовые сведения: " + joinExportText(" → ", "Не указано", w.Division, w.Department)
	}
	return joinExportText(" → ", "Не указано", organization, division, department) + "\n" + note
}
func joinExportText(separator, fallback string, values ...*string) string {
	items := []string{}
	for _, v := range values {
		if v != nil {
			items = append(items, *v)
		}
	}
	if len(items) == 0 {
		return fallback
	}
	return strings.Join(items, separator)
}
func (s *TableExports) readReport(ctx context.Context, in domain.TableExportSelection) (domain.ExportDocument, error) {
	req := domain.TableRequest{Query: in.Query, PageSize: in.Limit}
	actor := int64(0)
	if p, ok := domain.CurrentPrincipal(ctx); ok && p.AccountID != nil {
		actor = *p.AccountID
	}
	switch in.ReportKey {
	case "people":
		store, ok := s.deps.Access.store.(tablePeopleStore)
		if !ok {
			return domain.ExportDocument{}, unavailableExport()
		}
		rows, e := store.PeopleTable(ctx, actor, req)
		recordExportPeople(ctx, rows.Items)
		return projectExport(in, rows, e, map[string]func(domain.EmployeeProfile) domain.ExportCell{
			"name": func(r domain.EmployeeProfile) domain.ExportCell { return exportString(r.Name) }, "job_title": func(r domain.EmployeeProfile) domain.ExportCell {
				return exportFallback(r.JobTitle, "Не указана")
			}, "workplace": func(r domain.EmployeeProfile) domain.ExportCell { return exportString(workplaceExport(r.Workplace)) }, "manager": func(r domain.EmployeeProfile) domain.ExportCell {
				if r.Manager == nil {
					return exportString("Не указан")
				}
				name := r.Manager.Name
				if !r.Manager.Active {
					name += " · Учётная запись отключена"
				}
				return exportString(name)
			}, "active": func(r domain.EmployeeProfile) domain.ExportCell {
				if r.Active {
					return exportString("Активна")
				}
				return exportString("Отключена")
			},
		})
	case "audit":
		if s.deps.Catalog == nil {
			return domain.ExportDocument{}, unavailableExport()
		}
		if s.deps.Catalog.scope != nil {
			return domain.ExportDocument{}, nil
		}
		store, ok := s.deps.Catalog.store.(tableAuditStore)
		if !ok {
			return domain.ExportDocument{}, unavailableExport()
		}
		rows, e := store.AuditTable(ctx, req)
		return projectExport(in, rows, e, map[string]func(domain.AuditEntry) domain.ExportCell{"ts": func(r domain.AuditEntry) domain.ExportCell { return exportString(exportDateText(r.Ts)) }, "actor": func(r domain.AuditEntry) domain.ExportCell { return exportNullable(r.Actor) }, "method": func(r domain.AuditEntry) domain.ExportCell { return exportString(r.Method) }, "path": func(r domain.AuditEntry) domain.ExportCell { return exportString(r.Path) }, "status_code": func(r domain.AuditEntry) domain.ExportCell { return exportFloat(float64(r.StatusCode)) }})
	case "ingestlogs":
		if s.deps.Integrations == nil {
			return domain.ExportDocument{}, unavailableExport()
		}
		if s.deps.Integrations.scope != nil || domain.RBACEnforced(ctx) && requireFullApplicationScope(ctx, "integrations.logs.read") != nil {
			return domain.ExportDocument{}, nil
		}
		store, ok := s.deps.Integrations.store.(tableLogsStore)
		if !ok {
			return domain.ExportDocument{}, unavailableExport()
		}
		rows, e := store.CollectionLogsTable(ctx, req)
		return projectExport(in, rows, e, map[string]func(domain.TableCollectionLog) domain.ExportCell{"timestamp": func(r domain.TableCollectionLog) domain.ExportCell { return exportString(exportDateTime(r.Timestamp)) }, "source_id": func(r domain.TableCollectionLog) domain.ExportCell { return exportString(r.SourceID) }, "accepted": func(r domain.TableCollectionLog) domain.ExportCell { return exportFloat(float64(r.Accepted)) }, "duplicates": func(r domain.TableCollectionLog) domain.ExportCell { return exportFloat(float64(r.Duplicates)) }, "rejected": func(r domain.TableCollectionLog) domain.ExportCell { return exportFloat(float64(r.Rejected)) }, "message": func(r domain.TableCollectionLog) domain.ExportCell { return exportString(r.Message) }})
	case "manualchecks":
		if s.deps.Checks == nil {
			return domain.ExportDocument{}, unavailableExport()
		}
		store, ok := s.deps.Checks.store.(tableChecksStore)
		if !ok {
			return domain.ExportDocument{}, unavailableExport()
		}
		rows, e := store.ManualChecksTable(ctx, *in.Context.WellID, req)
		return projectExport(in, rows, e, map[string]func(domain.ManualCheck) domain.ExportCell{"created_at": func(r domain.ManualCheck) domain.ExportCell { return exportString(exportDateTime(r.CreatedAt)) }, "period": func(r domain.ManualCheck) domain.ExportCell {
			return exportString(exportDateTime(r.Start) + " — " + exportDateTime(r.End))
		}, "verdict": func(r domain.ManualCheck) domain.ExportCell {
			return exportString(checkVerdictExport(r.Result.Verdict))
		}, "model_name": func(r domain.ManualCheck) domain.ExportCell {
			return exportFallback(r.Result.ModelName, "Версия не передана")
		}})
	case "filejobs":
		return s.readFileJobsExport(ctx, in, req)
	case "wellhistory":
		store, ok := s.deps.Catalog.store.(tableHistoryStore)
		if !ok {
			return domain.ExportDocument{}, unavailableExport()
		}
		rows, e := store.WellHistoryTable(ctx, *in.Context.WellID, req)
		return projectExport(in, rows, e, map[string]func(domain.TableWellEvent) domain.ExportCell{"created_at": func(r domain.TableWellEvent) domain.ExportCell { return exportString(exportDateTime(r.CreatedAt)) }, "action": func(r domain.TableWellEvent) domain.ExportCell {
			return exportString(wellEventKindExport(r.Kind) + fmt.Sprintf("\nВерсия %d → %d", r.Before.Revision, r.Revision))
		}, "actor": func(r domain.TableWellEvent) domain.ExportCell {
			v := r.Actor.Name
			if !r.Actor.Authenticated {
				v += "\nОбщий доступ"
			}
			return exportString(v)
		}, "changes": func(r domain.TableWellEvent) domain.ExportCell { return exportString(r.Changes) }, "reason": func(r domain.TableWellEvent) domain.ExportCell {
			if r.Reason == "" {
				return exportString("—")
			}
			return exportString(r.Reason)
		}})
	case "events":
		return s.readEventsExport(ctx, in, req)
	case "access-users", "access-roles", "access-groups":
		return s.readAccessExport(ctx, in, req, actor)
	case "equipmenthistory", "workrecords", "workhistory":
		return s.readEquipmentWorkExport(ctx, in, req)
	case "connections", "wells", "alerts", "overview-attention", "run-snapshot", "calculation-runs":
		return s.readMLExport(ctx, in)
	case "telemetry":
		return s.readTelemetryExport(ctx, in)
	}
	return domain.ExportDocument{}, invalidExport()
}
func checkVerdictExport(v string) string {
	switch v {
	case "norm", "normal":
		return "Норма"
	case "watch":
		return "Наблюдение"
	case "alert", "high":
		return "Тревога"
	case "insufficient":
		return "Недостаточно данных"
	}
	return "Нет заключения"
}
func wellEventKindExport(v string) string {
	switch v {
	case "metadata":
		return "Изменение карточки"
	case "archive":
		return "В архив"
	case "restore":
		return "Восстановление"
	}
	return v
}
