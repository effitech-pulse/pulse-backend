package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// AnalyticsCatalog accepts a trusted installed schema and explicitly supported server profiles.
type AnalyticsCatalog struct {
	ArchiveManifest string
	SourceVersion   string
	Schema          *domain.TelemetrySchemaSnapshot
	ReadProfiles    []domain.AnalyticsReadProfile
	CohortProfile   bool
}

func AnalyticsDefaultLimits() domain.AnalyticsLimits {
	return domain.AnalyticsLimits{Boards: 100, Widgets: 20, Title: 120, Description: 1000, DefinitionBytes: 256 << 10, Columns: 20, Dimensions: 2, Metrics: 4, Predicates: 20, InValues: 100, Sorts: 3, CandidateRows: 100000, InputBytes: 16 << 20, ArchiveBytes: 8 << 20, OutputBytes: 2 << 20, PageDefault: 50, PageMax: 500, BoardPageDefault: 20, BoardPageMax: 100, LinePoints: 2000, Groups: 2000, Categories: 100, HistogramMin: 2, HistogramMax: 100, HistogramDefault: 20, QueryTimeout: 10 * time.Second, PGTimeout: 3 * time.Second, ArchiveTimeout: 8 * time.Second, LockTimeout: 500 * time.Millisecond, ActorConcurrency: 4, ProcessConcurrency: 8, RetryAfter: 1, PreviewDebounceMS: 400}
}
func analyticsField(id, label, typ string, nullable bool) domain.AnalyticsField {
	f := domain.AnalyticsField{ID: id, Label: label, Type: typ, Nullable: nullable, Role: "dimension", Sortable: true, Groupable: true, TimeSemantics: "current", AllowedAggregations: []string{"count", "count_distinct"}, FilterOps: []string{"eq", "in", "is_null", "is_not_null"}}
	switch typ {
	case "number", "integer":
		f.Role = "measure"
		f.Groupable = false
		f.AllowedAggregations = []string{"count", "min", "max", "avg"}
		f.FilterOps = append(f.FilterOps, "gt", "gte", "lt", "lte", "between")
	case "timestamp", "date":
		f.Role = "time"
		f.FilterOps = []string{"range", "is_null", "is_not_null"}
		f.Buckets = []string{"day", "week", "month"}
		if typ == "timestamp" {
			f.Buckets = append([]string{"hour"}, f.Buckets...)
		}
		f.TimeSemantics = "event"
	}
	if id == "well.number" {
		f.FilterOps = append(f.FilterOps, "prefix")
	}
	return f
}
func analyticsWellFields() []domain.AnalyticsField {
	return []domain.AnalyticsField{analyticsField("well.id", "ID скважины", "id", false), analyticsField("well.number", "Номер скважины", "string", true), analyticsField("well.ngdu_id", "ID НГДУ", "id", false), analyticsField("well.ngdu_name", "НГДУ", "string", false), analyticsField("well.department_id", "ID цеха", "id", false), analyticsField("well.department_name", "Цех", "string", false), analyticsField("well.active", "Активна", "boolean", false), analyticsField("well.archived", "В архиве", "boolean", false), analyticsField("well.responsible", "Ответственный", "string", true)}
}
func (a AnalyticsCatalog) Build(ctx context.Context, access domain.AnalyticsAccess) (domain.AnalyticsCatalog, error) {
	if err := ctx.Err(); err != nil {
		return domain.AnalyticsCatalog{}, err
	}
	c := domain.AnalyticsCatalog{Limits: AnalyticsDefaultLimits()}
	ds := []domain.AnalyticsDataset{{ID: "wells", Label: "Скважины", Grain: []string{"well.id"}}, {ID: "incidents", Label: "Зарегистрированные отказы", Grain: []string{"incident.id"}, MandatoryConstraints: domain.AnalyticsConstraints{MaxDays: 366, TimeField: "incident.failure_date"}}, {ID: "manual_checks", Label: "Сохранённые проверки периода", Grain: []string{"check.id"}, MandatoryConstraints: domain.AnalyticsConstraints{MaxDays: 366, TimeField: "check.created_at"}}, {ID: "cohort_outcomes", Label: "Сохранённый результат фонда", Grain: []string{"cohort.run_id", "well.id"}}, {ID: "telemetry", Label: "Телеметрия", Grain: []string{"well.id", "telemetry.timestamp"}, MandatoryConstraints: domain.AnalyticsConstraints{MaxDays: 31, SingleWell: true, MinChannels: 1, MaxChannels: 8, TimeField: "telemetry.timestamp"}}}
	for i := range ds {
		ds[i].Fields = analyticsWellFields()
		ds[i].Availability = "available"
		ds[i].ReadProfiles = []domain.AnalyticsReadProfile{}
		if !access.Enabled {
			ds[i].Availability = "unavailable"
			ds[i].Reason = "builder_disabled"
		}
	}
	add := func(i int, id, label, typ string, n bool) {
		ds[i].Fields = append(ds[i].Fields, analyticsField(id, label, typ, n))
	}
	add(1, "incident.id", "ID отказа", "id", false)
	add(1, "incident.failure_date", "Дата отказа", "date", false)
	add(1, "incident.failure_type", "Тип отказа", "string", false)
	add(1, "incident.days_before", "Дней до отказа", "integer", true)
	add(1, "incident.created_at", "Дата регистрации", "timestamp", false)
	for _, v := range []struct {
		id, label, typ string
		n              bool
	}{{"id", "ID проверки", "id", false}, {"start_at", "Начало периода", "timestamp", false}, {"end_at", "Конец периода", "timestamp", false}, {"created_at", "Дата проверки", "timestamp", false}, {"points_count", "Число отсчётов", "integer", false}, {"resolution", "Разрешение", "string", true}, {"verdict", "Вердикт", "string", true}, {"latest_risk", "Последний риск", "number", true}, {"peak_risk", "Максимальный риск", "number", true}, {"n_windows", "Число окон", "integer", true}, {"model_name", "Модель", "string", true}, {"model_version", "Версия модели", "string", true}} {
		add(2, "check."+v.id, v.label, v.typ, v.n)
	}
	for _, v := range []struct {
		id, label, typ string
		n              bool
	}{{"run_id", "ID прогона", "id", false}, {"as_of", "Дата результата", "timestamp", false}, {"status", "Статус", "enum", false}, {"reason_code", "Причина", "string", true}, {"latest_risk", "Последний риск", "number", true}, {"peak_risk", "Максимальный риск", "number", true}, {"verdict", "Вердикт", "string", true}, {"n_windows", "Число окон", "integer", true}, {"resolution", "Разрешение", "string", true}} {
		add(3, "cohort."+v.id, v.label, v.typ, v.n)
	}
	for i := range ds {
		for j := range ds[i].Fields {
			f := &ds[i].Fields[j]
			if f.ID == "check.points_count" || f.ID == "check.n_windows" || f.ID == "cohort.n_windows" {
				f.AllowedAggregations = append(f.AllowedAggregations, "sum")
			}
		}
	}
	if !a.CohortProfile {
		ds[3].Availability = "unavailable"
		ds[3].Reason = "cohort_profile_required"
	}
	add(4, "telemetry.timestamp", "Время отсчёта", "timestamp", false)
	add(4, "telemetry.quality", "Качество", "enum", true)
	valid := a.Schema != nil && analyticsSchemaDigestValid(a.Schema.SHA256) && len(a.Schema.Channels) > 0
	seen := map[string]bool{}
	if valid {
		for _, ch := range a.Schema.Channels {
			if ch.Canonical == "" || seen[ch.Canonical] || ch.Scale == 0 || math.IsNaN(ch.Scale) || math.IsInf(ch.Scale, 0) || math.IsNaN(ch.Offset) || math.IsInf(ch.Offset, 0) {
				valid = false
				break
			}
			seen[ch.Canonical] = true
		}
	}
	if valid {
		for _, ch := range a.Schema.Channels {
			if ch.IsSet || strings.HasPrefix(ch.Canonical, "set_") {
				continue
			}
			f := analyticsField("channel:"+ch.Canonical, ch.Canonical, "number", true)
			f.Unit = ch.Unit
			f.TimeSemantics = "sample"
			ds[4].Fields = append(ds[4].Fields, f)
		}
		for _, p := range a.ReadProfiles {
			if p.ID == "local_stored" && slices.Contains([]string{"sample", "second", "minute", "hour", "day", "week", "month"}, p.InputResolution) {
				ds[4].ReadProfiles = append(ds[4].ReadProfiles, domain.AnalyticsReadProfile{ID: p.ID, Label: "Накопленные измерения Pulse", InputResolution: p.InputResolution, AggregationBasis: "available_samples", Lineage: "unknown", Availability: "unknown"})
			}
			if p.ID == "archive_overlay" && p.InputResolution == "hour" && a.ArchiveManifest == domain.AnalyticsArchiveManifest {
				ds[4].ReadProfiles = append(ds[4].ReadProfiles, domain.AnalyticsReadProfile{ID: p.ID, Label: "Архивные часовые отсчёты", InputResolution: "hour", AggregationBasis: "mixed_samples", Lineage: "mixed_or_unknown", Availability: "unknown"})
			}
		}
	}
	if !valid || len(ds[4].Fields) == 11 || len(ds[4].ReadProfiles) == 0 {
		ds[4].Availability = "unavailable"
		ds[4].Reason = "telemetry_schema_or_profile_unavailable"
		ds[4].Fields = ds[4].Fields[:11]
		ds[4].ReadProfiles = []domain.AnalyticsReadProfile{}
	}
	c.Datasets = ds
	schema := ""
	if valid {
		schema = a.Schema.SHA256
	}
	raw, _ := json.Marshal(struct {
		Datasets []domain.AnalyticsDataset
		Limits   domain.AnalyticsLimits
		Schema   string
		Source   string
	}{ds, c.Limits, schema, a.SourceVersion})
	sum := sha256.Sum256(raw)
	c.Revision = hex.EncodeToString(sum[:])
	return c, nil
}

// ValidateAnalyticsOptions validates descriptors only. T4 resolves values in one
// scoped batch and rechecks access after I/O; this helper never supplies labels.
func ValidateAnalyticsOptions(req domain.AnalyticsOptionRequest, catalog domain.AnalyticsCatalog) (domain.AnalyticsOptionRequest, error) {
	raw, err := json.Marshal(req)
	if err != nil || len(raw) > 16<<10 {
		return req, analyticsInvalid("options body limit")
	}
	if req.Limit == 0 {
		req.Limit = 20
	}
	if req.Limit < 1 || req.Limit > 100 {
		return req, analyticsInvalid("options limit")
	}
	if req.Search != nil && utf8.RuneCountInString(*req.Search) > 120 {
		return req, analyticsInvalid("options search limit")
	}
	dataset := "cohort_outcomes"
	switch req.Kind {
	case "field":
		if req.DatasetID == nil || req.FieldID == nil || !slices.Contains([]string{"well.id", "well.ngdu_id", "well.department_id"}, *req.FieldID) {
			return req, analyticsInvalid("options field")
		}
		dataset = *req.DatasetID
	case "cohort_run":
		if req.DatasetID != nil || req.FieldID != nil || req.Search != nil {
			return req, analyticsInvalid("options run shape")
		}
	default:
		return req, analyticsInvalid("options kind")
	}
	field := "cohort.run_id"
	if req.Kind == "field" {
		field = *req.FieldID
	}
	if req.Values != nil {
		if len(*req.Values) < 1 || len(*req.Values) > 100 || req.Search != nil || req.Cursor != "" {
			return req, analyticsInvalid("options batch")
		}
		seen := map[string]bool{}
		for _, id := range *req.Values {
			if !analyticsValidDecimalID(field, id) || seen[id] {
				return req, analyticsInvalid("options ID")
			}
			if _, e := strconv.ParseInt(id, 10, 64); e != nil {
				return req, analyticsInvalid("options ID")
			}
			seen[id] = true
		}
	}
	for _, ds := range catalog.Datasets {
		if ds.ID == dataset && ds.Availability == "available" {
			if req.Kind == "cohort_run" {
				return req, nil
			}
			for _, f := range ds.Fields {
				if f.ID == *req.FieldID {
					return req, nil
				}
			}
		}
	}
	return req, analyticsInvalid("options dataset unavailable")
}

// analyticsSchemaDigestValid принимает authoritative FileSHA256 и прежние
// trusted snapshots с bare hex, не предполагая формат по одной длине.
func analyticsSchemaDigestValid(value string) bool {
	value = strings.TrimPrefix(value, "sha256:")
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
