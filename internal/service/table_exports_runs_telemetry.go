package service

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	exportschema "github.com/effitech-pulse/pulse-contracts/http/tableexports/v1"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type tableExportRunsStore interface {
	ExportCalculationRuns(context.Context, string, domain.TableQuery, int) (domain.TableRows[domain.MLRun], error)
}

func (s *TableExports) readRunsExport(ctx context.Context, in domain.TableExportSelection) (domain.ExportDocument, error) {
	if s.deps.ML == nil {
		return domain.ExportDocument{}, unavailableExport()
	}
	store, ok := s.deps.ML.catalog.(tableExportRunsStore)
	if !ok {
		return domain.ExportDocument{}, unavailableExport()
	}
	version := ""
	if s.deps.ML.IsCohort() {
		version = s.deps.ML.options.CohortVersion
	}
	source, e := store.ExportCalculationRuns(ctx, version, in.Query, in.Limit)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	if source.HasMore {
		return domain.ExportDocument{}, exportRowsLimit()
	}
	now := time.Now()
	rows := make([]exportQueryRow[domain.MLRun], 0, len(source.Items))
	for _, r := range source.Items {
		start := runExportStart(r)
		fields := map[string]exportQueryValue{"id": exportInteger(r.ID), "state": exportText(r.State), "started_at": {}, "duration": {}, "result": exportText(runExportSummary(r))}
		if start != nil {
			fields["started_at"] = exportTimeValue(*start)
		}
		if duration := runExportDuration(r, now); duration != nil {
			fields["duration"] = exportInteger(*duration)
		}
		rows = append(rows, exportQueryRow[domain.MLRun]{Value: r, ID: r.ID, Fields: fields})
	}
	selected, e := filterExportRows(rows, in.Query, []domain.TableSort{{Field: "started_at", Direction: "desc"}}, in.Limit)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	return projectExport(in, domain.TableRows[domain.MLRun]{Items: selected}, nil, map[string]func(domain.MLRun) domain.ExportCell{
		"id": func(r domain.MLRun) domain.ExportCell { return exportString(fmt.Sprintf("Расчёт %d", r.ID)) },
		"state": func(r domain.MLRun) domain.ExportCell {
			return exportString(map[string]string{"queued": "В очереди", "running": "Выполняется", "success": "Успешно", "failed": "Ошибка"}[r.State])
		},
		"started_at": func(r domain.MLRun) domain.ExportCell {
			start := runExportStart(r)
			if start == nil {
				return domain.ExportCell{}
			}
			return exportString(exportDateText(*start))
		},
		"duration": func(r domain.MLRun) domain.ExportCell {
			n := runExportDuration(r, now)
			if n == nil {
				return exportString("—")
			}
			seconds := *n
			hours := seconds / 3600
			prefix := ""
			if hours > 0 {
				prefix = fmt.Sprintf("%d:", hours)
			}
			return exportString(fmt.Sprintf("%s%02d:%02d", prefix, seconds/60%60, seconds%60))
		},
		"result": func(r domain.MLRun) domain.ExportCell {
			v := runExportSummary(r)
			if r.State == "queued" && r.EnqueuedAt != nil {
				v += "\nВ очереди с " + exportDateText(*r.EnqueuedAt)
			}
			return exportString(v)
		},
	})
}
func runExportStart(r domain.MLRun) *string {
	if r.State == "queued" {
		return nil
	}
	return r.ExecutionStartedAt
}
func runExportDuration(r domain.MLRun, now time.Time) *int64 {
	start := runExportStart(r)
	if start == nil || r.State == "unknown" {
		return nil
	}
	at, e := time.Parse(time.RFC3339Nano, *start)
	if e != nil {
		return nil
	}
	end := now
	if r.State != "running" {
		if r.FinishedAt == nil {
			return nil
		}
		end, e = time.Parse(time.RFC3339Nano, *r.FinishedAt)
		if e != nil {
			return nil
		}
	}
	if end.Before(at) {
		return nil
	}
	n := int64(end.Sub(at) / time.Second)
	return &n
}
func runExportSummary(r domain.MLRun) string {
	switch r.State {
	case "queued":
		return "Ожидает запуска"
	case "running":
		return "Обрабатываются данные"
	case "failed":
		return "Не удалось выполнить расчёт"
	case "success":
		return exportOptionalInt(r.WellsScored) + " скважин с оценкой · " + exportOptionalInt(r.AlertsCount) + " тревог"
	}
	return "Состояние недоступно"
}

type tableExportTelemetryStore interface {
	ExportTelemetry(context.Context, domain.Well, time.Time, time.Time, domain.TableQuery, []string, []domain.Measurement, int) (domain.TelemetryResult, error)
}

func (s *TableExports) readTelemetryExport(ctx context.Context, in domain.TableExportSelection) (domain.ExportDocument, error) {
	if s.deps.Integrations == nil || s.deps.Catalog == nil {
		return domain.ExportDocument{}, unavailableExport()
	}
	well, e := s.deps.Catalog.RequireWell(ctx, "telemetry.read", *in.Context.WellID)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	if in.Context.End.Sub(*in.Context.Start) > 366*24*time.Hour {
		return domain.ExportDocument{}, invalidExport()
	}
	schema, ok := exportschema.Get("telemetry", "default", 1)
	if !ok {
		return domain.ExportDocument{}, invalidExport()
	}
	allowed := map[string]bool{}
	for _, c := range schema.Columns {
		if strings.HasPrefix(c.Key, "parameter:") {
			allowed[strings.TrimPrefix(c.Key, "parameter:")] = true
		}
	}
	if s.deps.FileJobs != nil {
		for _, c := range s.deps.FileJobs.checks.schema.Channels {
			if c.IsSet {
				delete(allowed, c.Canonical)
			}
		}
	}
	selected := map[string]bool{}
	for _, key := range in.Context.Channels {
		if !allowed[key] || selected[key] {
			return domain.ExportDocument{}, invalidExport()
		}
		selected[key] = true
	}
	for _, key := range in.ColumnKeys {
		if strings.HasPrefix(key, "parameter:") && !selected[strings.TrimPrefix(key, "parameter:")] {
			return domain.ExportDocument{}, invalidExport()
		}
	}
	for _, f := range in.Query.Filters {
		if f.Field != "timestamp" && f.Field != "quality" && !selected[f.Field] {
			return domain.ExportDocument{}, tableInvalid()
		}
	}
	for _, v := range in.Query.Sort {
		if v.Field != "timestamp" && v.Field != "quality" && !selected[v.Field] {
			return domain.ExportDocument{}, tableInvalid()
		}
	}
	store, ok := s.deps.Integrations.store.(tableExportTelemetryStore)
	if !ok {
		return domain.ExportDocument{}, unavailableExport()
	}
	remoteByTime := map[int64]domain.Measurement{}
	if s.deps.Integrations.archive != nil && well.UnitekID != nil {
		remote, e := s.deps.Integrations.archive.Read(ctx, strconv.FormatInt(*well.UnitekID, 10), *in.Context.Start, *in.Context.End)
		if e != nil {
			return domain.ExportDocument{}, e
		}
		if remote.Truncated {
			return domain.ExportDocument{}, exportRowsLimit()
		}
		for _, v := range remote.Points {
			remoteByTime[v.Timestamp.UnixNano()] = v
		}
	}
	remotePoints := make([]domain.Measurement, 0, len(remoteByTime))
	for _, v := range remoteByTime {
		remotePoints = append(remotePoints, v)
	}
	source, e := store.ExportTelemetry(ctx, well, *in.Context.Start, *in.Context.End, in.Query, in.Context.Channels, remotePoints, in.Limit)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	if source.Truncated {
		return domain.ExportDocument{}, exportRowsLimit()
	}
	byTime := map[int64]domain.Measurement{}
	for _, v := range source.Points {
		byTime[v.Timestamp.UnixNano()] = v
	}
	points := make([]domain.Measurement, 0, len(byTime))
	for _, v := range byTime {
		points = append(points, v)
	}
	sort.Slice(points, func(i, j int) bool { return points[i].Timestamp.Before(points[j].Timestamp) })
	rows := []exportQueryRow[domain.Measurement]{}
	for i, v := range points {
		if e = ctx.Err(); e != nil {
			return domain.ExportDocument{}, e
		}
		quality := v.Quality
		if quality == "" {
			quality = "unknown"
		}
		fields := map[string]exportQueryValue{"timestamp": exportTimeValue(v.Timestamp.Format(time.RFC3339Nano))}
		for key := range selected {
			n := v.Values[key]
			if n != nil && (key == "R_izol" && *n == 9999 || strings.HasPrefix(key, "energy_Input_energy_reactive_total_") && (*n == 9999 || *n == 999.9)) {
				n = nil
				v.Values[key] = nil
			}
			if n == nil {
				quality = "missing"
				fields[key] = exportQueryValue{}
			} else {
				fields[key] = exportNumber(*n)
			}
		}
		fields["quality"] = exportText(quality)
		rows = append(rows, exportQueryRow[domain.Measurement]{Value: v, ID: int64(i), Fields: fields})
	}
	matching, e := filterExportRows(rows, in.Query, []domain.TableSort{{Field: "timestamp", Direction: "asc"}}, in.Limit)
	if e != nil {
		return domain.ExportDocument{}, e
	}
	extractors := map[string]func(domain.Measurement) domain.ExportCell{"timestamp": func(v domain.Measurement) domain.ExportCell { return exportString(exportDateTime(v.Timestamp)) }, "quality": func(v domain.Measurement) domain.ExportCell {
		for key := range selected {
			if v.Values[key] == nil {
				return exportString("Пропуски")
			}
		}
		if v.Quality == "" {
			return exportString("Качество не передано")
		}
		return exportString(v.Quality)
	}}
	for key := range selected {
		channel := key
		extractors["parameter:"+key] = func(v domain.Measurement) domain.ExportCell { return domain.ExportCell{Number: v.Values[channel]} }
	}
	return projectExport(in, domain.TableRows[domain.Measurement]{Items: matching}, nil, extractors)
}
