package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type tableExportSnapshotStore interface {
	ReadExportSnapshot(context.Context, string, *int64) (domain.TableExportSnapshot, error)
}
type exportMLRow struct {
	Well                       domain.Well
	Status, Reason, Tier       string
	Diagnostics                string
	Risk                       *float64
	DataOK                     *bool
	WindowEnd                  *string
	Findings                   []string
	WindowsFired, WindowsTotal *int64
	AlertStatus                *string
	AlertID                    *int64
}

func (s *TableExports) readMLExport(ctx context.Context, in domain.TableExportSelection) (domain.ExportDocument, error) {
	if s.deps.Catalog == nil {
		return domain.ExportDocument{}, unavailableExport()
	}
	if in.ReportKey == "calculation-runs" {
		return s.readRunsExport(ctx, in)
	}
	store, ok := s.deps.Catalog.store.(tableExportSnapshotStore)
	if !ok {
		return domain.ExportDocument{}, unavailableExport()
	}
	version := ""
	if s.deps.ML != nil && s.deps.ML.IsCohort() {
		version = s.deps.ML.options.CohortVersion
	}
	assessment := in.ReportKey != "connections" && (in.ReportKey != "wells" || in.View == "fund")
	if assessment && s.deps.ML == nil {
		return domain.ExportDocument{}, unavailableExport()
	}
	if assessment && version != "" && in.Context.RunID == nil {
		return domain.ExportDocument{}, invalidExport()
	}
	if version == "" && in.Context.RunID != nil {
		return domain.ExportDocument{}, unavailableExport()
	}
	run := in.Context.RunID
	if !assessment {
		run = nil
	}
	captured, e := store.ReadExportSnapshot(ctx, version, run)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	risks := map[int64]exportMLRow{}
	var mlCapturedAt *time.Time
	var sourceAsOf *time.Time
	if captured.Snapshot != nil {
		for _, o := range captured.Snapshot.Outcomes {
			r := exportMLRow{Diagnostics: domain.EquipmentDiagnosticsState(o.Result), Well: o.Metadata, Status: o.Status, Reason: o.ReasonCode, AlertID: o.AlertID, AlertStatus: o.AlertStatus}
			if o.Status == "scored" && o.Result != nil && o.Result.Verdict != "insufficient" {
				v := o.Result
				r.Risk = &v.LatestRisk
				r.Tier = v.Verdict
				r.DataOK = v.LastWindowDataOk
				if r.DataOK != nil {
					r.Findings = v.LastWindowRuleFindings
				}
				r.WindowsFired = &v.WindowsAboveWatch
				r.WindowsTotal = &v.NWindows
				if len(v.Timeline) > 0 {
					r.WindowEnd = &v.Timeline[len(v.Timeline)-1].WindowEnd
				}
			}
			risks[o.AppWellID] = r
		}
	} else if assessment {
		snapshot, e := s.deps.ML.client.Snapshot(ctx, nil)
		captureTime := time.Now()
		mlCapturedAt = &captureTime
		if e != nil {
			return domain.ExportDocument{}, e
		}
		if snapshot.Provenance != nil && snapshot.Provenance.AsOf != nil && *snapshot.Provenance.AsOf != "" {
			parsed, e := time.Parse(time.RFC3339Nano, *snapshot.Provenance.AsOf)
			if e != nil {
				return domain.ExportDocument{}, unavailableExport()
			}
			sourceAsOf = &parsed
		}
		byExternal := map[int64]domain.Well{}
		for _, w := range captured.Wells {
			if w.UnitekID != nil {
				byExternal[*w.UnitekID] = w
			}
		}
		statuses := map[int64]domain.Alert{}
		for _, a := range captured.Alerts {
			if a.UnitekID != nil {
				statuses[*a.UnitekID] = a
			}
		}
		for _, v := range snapshot.Wells {
			if v.UnitekID == nil {
				continue
			}
			w, ok := byExternal[*v.UnitekID]
			if !ok {
				continue
			}
			r := exportMLRow{Well: w, Status: "scored", Risk: &v.Risk, Tier: "norm", DataOK: &v.DataOk, WindowEnd: v.WindowEnd, Findings: v.RuleFindings, WindowsFired: &v.WindowsFired, WindowsTotal: &v.WindowsTotal, AlertID: v.AlertID, AlertStatus: v.AlertStatus}
			if v.Tier != nil {
				r.Tier = *v.Tier
			}
			if a, ok := statuses[*v.UnitekID]; ok {
				r.AlertID = &a.ID
				r.AlertStatus = &a.Status
			}
			risks[w.ID] = r
		}
	}
	ngdu, department := map[int64]string{}, map[int64]string{}
	for _, v := range captured.NGDUs {
		ngdu[v.ID] = v.Name
	}
	for _, v := range captured.Departments {
		department[v.ID] = v.Name
	}
	label := func(values map[int64]string, id int64) string {
		if v, ok := values[id]; ok {
			return v
		}
		return strconv.FormatInt(id, 10)
	}
	rows := []exportQueryRow[exportMLRow]{}
	for _, w := range captured.Wells {
		r, hasRisk := risks[w.ID]
		if !hasRisk {
			r = exportMLRow{Well: w}
		}
		if in.ReportKey == "wells" || in.ReportKey == "connections" {
			r.Well = w
			if in.Context.Archive == "current" && w.ArchivedAt != nil || in.Context.Archive == "archived" && w.ArchivedAt == nil {
				continue
			}
		}
		if in.ReportKey == "alerts" || in.ReportKey == "overview-attention" || in.ReportKey == "run-snapshot" {
			if !hasRisk {
				continue
			}
		}
		if r.Diagnostics == "" {
			r.Diagnostics = "unavailable"
		}
		fields := map[string]exportQueryValue{"diagnostics": exportText(r.Diagnostics), "id": exportInteger(w.ID), "app_well_id": exportInteger(w.ID), "well_number": exportOptionalText(w.WellNumber), "number": exportOptionalText(r.Well.WellNumber), "ngdu": exportInteger(r.Well.NGDU), "department": exportInteger(r.Well.Department), "archive": exportBoolean(w.ArchivedAt != nil), "active": exportBoolean(w.Active), "responsible": exportOptionalText(w.Responsible), "owner": exportOptionalText(exportNormalizedOwner(r.Well.Responsible)), "reason": exportText(strings.Join(r.Findings, " · ")), "status": exportText(r.Status), "reason_code": exportText(r.Reason), "processing": {}, "assessment": {}, "data_ok": {}, "window_end": {}, "well": exportText(optionalString(w.WellNumber) + " " + strconv.FormatInt(w.ID, 10))}
		fields["unitek_id"] = exportOptionalExternalID(w.UnitekID)
		fields["armits_id"] = exportOptionalExternalID(w.ArmitsID)
		if len(r.Findings) == 0 {
			fields["reason"] = exportText(r.Reason)
		}
		if in.ReportKey == "overview-attention" {
			fields["reason"] = exportText(exportOverviewReason(r))
			fields["status"] = exportText(exportOverviewStatus(r))
		}
		if r.Risk != nil {
			assessment := int64(0)
			if r.Tier == "alert" {
				assessment = 2
			} else if r.Tier == "watch" {
				assessment = 1
			}
			fields["assessment"] = exportInteger(assessment)
		}
		if r.DataOK != nil {
			fields["data_ok"] = exportBoolean(*r.DataOK)
		}
		if r.AlertID != nil {
			fields["processing"] = exportOptionalText(r.AlertStatus)
		}
		if r.WindowEnd != nil {
			fields["window_end"] = exportText(*r.WindowEnd)
			fields["window_end"] = exportTimeValue(*r.WindowEnd)
		}
		rows = append(rows, exportQueryRow[exportMLRow]{Value: r, ID: w.ID, Fields: fields})
	}
	defaults := []domain.TableSort{}
	if in.ReportKey == "alerts" {
		defaults = []domain.TableSort{{Field: "assessment", Direction: "desc"}, {Field: "window_end", Direction: "desc"}}
	} else if in.ReportKey == "overview-attention" {
		defaults = []domain.TableSort{{Field: "window_end", Direction: "desc"}}
	}
	selected, e := filterExportRows(rows, in.Query, defaults, in.Limit)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	for _, r := range selected {
		recordExportWells(ctx, r.Well.ID)
	}
	extractors := map[string]func(exportMLRow) domain.ExportCell{
		"well": func(r exportMLRow) domain.ExportCell {
			return exportString(fmt.Sprintf("№ %s\nID Pulse %d", fallbackText(r.Well.WellNumber, "—"), r.Well.ID))
		},
		"id": func(r exportMLRow) domain.ExportCell { return exportInt(r.Well.ID) }, "app_well_id": func(r exportMLRow) domain.ExportCell { return exportInt(r.Well.ID) },
		"well_number": func(r exportMLRow) domain.ExportCell { return exportFallback(r.Well.WellNumber, "—") },
		"unitek_id": func(r exportMLRow) domain.ExportCell {
			if r.Well.UnitekID == nil {
				return domain.ExportCell{}
			}
			return exportInt(*r.Well.UnitekID)
		}, "armits_id": func(r exportMLRow) domain.ExportCell {
			if r.Well.ArmitsID == nil {
				return domain.ExportCell{}
			}
			return exportInt(*r.Well.ArmitsID)
		},
		"responsible": func(r exportMLRow) domain.ExportCell { return exportFallback(r.Well.Responsible, "—") },
		"ngdu": func(r exportMLRow) domain.ExportCell {
			if in.ReportKey == "alerts" {
				return exportString(strconv.FormatInt(r.Well.NGDU, 10))
			}
			return exportString(label(ngdu, r.Well.NGDU))
		},
		"department": func(r exportMLRow) domain.ExportCell {
			if in.ReportKey == "alerts" {
				return exportString(strconv.FormatInt(r.Well.Department, 10))
			}
			return exportString(label(department, r.Well.Department))
		},
		"archive": func(r exportMLRow) domain.ExportCell {
			if r.Well.ArchivedAt != nil {
				return exportString("В архиве")
			}
			return exportString("В фонде")
		},
		"diagnostics": func(r exportMLRow) domain.ExportCell { return exportString(r.Diagnostics) },
		"assessment": func(r exportMLRow) domain.ExportCell {
			if r.Status == "" {
				return exportString("Без оценки")
			}
			return exportString(exportAssessment(r))
		},
		"active": func(r exportMLRow) domain.ExportCell {
			if in.View == "management" {
				if r.Well.Active {
					return exportString("Да")
				}
				return exportString("Нет")
			}
			if r.Well.Active {
				return exportString("Активна в реестре")
			}
			return exportString("Неактивна в реестре")
		},
		"data_ok": func(r exportMLRow) domain.ExportCell { return exportString(exportConnection(r.DataOK)) },
		"updated": func(r exportMLRow) domain.ExportCell { return exportString(exportWindowDate(r.WindowEnd)) }, "window_end": func(r exportMLRow) domain.ExportCell { return exportString(exportWindowDate(r.WindowEnd)) },
		"model": func(r exportMLRow) domain.ExportCell {
			v := exportAssessment(r)
			if r.Risk != nil {
				v += fmt.Sprintf("\nРиск %.1f%%", *r.Risk*100)
			}
			return exportString(v)
		},
		"processing": func(r exportMLRow) domain.ExportCell {
			if r.AlertID == nil || r.AlertStatus == nil {
				return exportString("Нет записи обработки")
			}
			label := map[string]string{"new": "Новая", "acknowledged": "В работе", "confirmed": "Подтверждена", "false_positive": "Ложная", "inconclusive": "Нужны данные"}[*r.AlertStatus]
			if label == "" {
				label = "Статус не передан"
			}
			return exportString(label)
		},
		"reason": func(r exportMLRow) domain.ExportCell {
			if in.ReportKey == "overview-attention" {
				parts := []string{}
				if len(r.Findings) > 0 {
					parts = append(parts, "Сработавшие правила")
				}
				parts = append(parts, exportOverviewReason(r))
				risk := "—"
				if r.Risk != nil {
					risk = fmt.Sprintf("%.1f", *r.Risk*100)
				}
				parts = append(parts, "Последний риск "+risk+"% · "+exportConnection(r.DataOK))
				return exportString(strings.Join(parts, "\n"))
			}
			return exportString(exportAlertReason(r))
		},
		"owner": func(r exportMLRow) domain.ExportCell {
			return exportFallback(exportNormalizedOwner(r.Well.Responsible), "Не назначен")
		},
		"status": func(r exportMLRow) domain.ExportCell {
			if in.ReportKey == "overview-attention" {
				return exportString(exportOverviewStatus(r))
			}
			return exportString(map[string]string{"scored": "Рассчитано", "insufficient": "Недостаточно данных", "error": "Ошибка обработки", "inactive": "Неактивна", "archived": "В архиве"}[r.Status])
		},
		"reason_code": func(r exportMLRow) domain.ExportCell { return exportString(r.Reason) },
	}
	out, e := projectExport(in, domain.TableRows[exportMLRow]{Items: selected}, nil, extractors)
	if captured.Snapshot != nil {
		out.Metadata.RunID = captured.Snapshot.RunID
		out.Metadata.AsOf = captured.Snapshot.AsOf
	} else {
		out.Metadata.AsOf = sourceAsOf
	}
	out.Metadata.PGCapturedAt = &captured.CapturedAt
	out.Metadata.MLCapturedAt = mlCapturedAt
	return out, e
}
func optionalString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
func fallbackText(v *string, fallback string) string {
	if v == nil {
		return fallback
	}
	return *v
}
func exportTimeValue(raw string) exportQueryValue {
	if v, e := time.Parse(time.RFC3339Nano, raw); e == nil {
		return exportQueryValue{value: v.UTC().Format(time.RFC3339Nano), kind: "time", valid: true}
	}
	return exportQueryValue{value: raw, kind: "time", valid: true}
}
func exportAssessment(r exportMLRow) string {
	switch {
	case r.Reason == "not_evaluated":
		return "Расчёт ещё не выполнялся"
	case r.Status == "archived":
		return "В архиве · без оценки"
	case r.Status == "inactive":
		return "Неактивна · без оценки"
	case r.Status == "error":
		reason := r.Reason
		if reason == "" {
			reason = "причина неизвестна"
		}
		return "Ошибка расчёта · " + reason
	case r.Status == "insufficient" || r.Risk == nil:
		return "Недостаточно данных · без оценки"
	case r.Tier == "alert":
		return "Тревога"
	case r.Tier == "watch":
		return "Наблюдение"
	}
	return "Норма"
}
func exportConnection(v *bool) string {
	if v == nil {
		return "Нет результата проверки связи"
	}
	if *v {
		return "Признаков потери связи не обнаружено"
	}
	return "Обнаружены признаки потери связи в окне"
}
func exportWindowDate(v *string) string {
	if v == nil {
		return "—"
	}
	if parsed, e := time.Parse(time.RFC3339Nano, *v); e == nil {
		return parsed.In(exportLocation).Format("02.01.2006")
	}
	if len(*v) >= 10 {
		parts := strings.Split((*v)[:10], "-")
		if len(parts) == 3 {
			return parts[2] + "." + parts[1] + "." + parts[0]
		}
	}
	return *v
}
func exportAlertReason(r exportMLRow) string {
	parts := []string{}
	if len(r.Findings) > 0 {
		parts = append(parts, "Сработавшие правила", strings.Join(r.Findings, " · "))
	} else if r.Risk == nil {
		reason := r.Reason
		if reason == "" {
			reason = "Нет оценки"
		}
		parts = append(parts, reason)
	} else {
		parts = append(parts, fmt.Sprintf("%s из %s окон сработало", exportOptionalInt(r.WindowsFired), exportOptionalInt(r.WindowsTotal)))
	}
	window := "Граница окна не передана"
	if r.WindowEnd != nil {
		window = "Конец окна: " + exportSnapshotTime(*r.WindowEnd)
	}
	parts = append(parts, window+" · "+exportConnection(r.DataOK))
	return strings.Join(parts, "\n")
}
func exportOptionalInt(v *int64) string {
	if v == nil {
		return "—"
	}
	return strconv.FormatInt(*v, 10)
}
func exportSnapshotTime(raw string) string {
	if v, e := time.Parse(time.RFC3339Nano, raw); e == nil {
		return v.In(exportLocation).Format("02.01.2006 15:04") + " МСК"
	}
	if v, e := time.Parse("2006-01-02T15:04:05", raw); e == nil {
		return v.Format("02.01.2006 15:04")
	}
	return raw
}
func exportOverviewStatus(r exportMLRow) string {
	switch r.Status {
	case "insufficient":
		return "Недостаточно данных"
	case "error":
		return "Ошибка обработки"
	case "archived":
		return "В архиве"
	case "inactive":
		return "Неактивна"
	}
	if r.Tier == "alert" {
		return "Тревога"
	}
	if r.Tier == "watch" {
		return "Наблюдение"
	}
	return "Рассчитано"
}
func exportOverviewReason(r exportMLRow) string {
	if len(r.Findings) > 0 {
		return strings.Join(r.Findings, " · ")
	}
	if r.Status == "insufficient" {
		return "Недостаточно данных для оценки"
	}
	if r.Status == "error" {
		return "Результат не сформирован"
	}
	if r.WindowsTotal != nil {
		return fmt.Sprintf("%s из %d окон выше порога", exportOptionalInt(r.WindowsFired), *r.WindowsTotal)
	}
	if r.Reason != "" {
		return r.Reason
	}
	return "Сохранённый результат"
}

func exportNormalizedOwner(v *string) *string {
	if v == nil {
		return nil
	}
	value := strings.TrimSpace(*v)
	if value == "" {
		return nil
	}
	return &value
}

func exportOptionalExternalID(v *int64) exportQueryValue {
	if v == nil {
		return exportQueryValue{}
	}
	return exportText(strconv.FormatInt(*v, 10))
}
