package postgres

import (
	"fmt"
	"slices"
	"strings"

	sq "github.com/Masterminds/squirrel"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type analyticsSQLField struct {
	expr     string
	typ      string
	nullable bool
	label    string
	unit     string
}
type analyticsSQLSource struct {
	query  sq.SelectBuilder
	fields map[string]analyticsSQLField
}

// Result fields are projected individually from the immutable UploadResult wire
// schema. Missing/incompatible/insufficient values stay NULL, never Go zeroes.
func analyticsResultField(result, key, typ string, scored string) string {
	path := result + "->>'" + key + "'"
	valid := result + "->>'verdict' IN ('norm','watch','alert') AND " + result + "->>'n_windows' ~ '^[1-9][0-9]*$'"
	if scored != "" {
		valid = "(" + scored + ") AND (" + valid + ")"
	}
	if typ == "number" || typ == "integer" {
		guard := "jsonb_typeof(" + result + "->'" + key + "')='number'"
		if typ == "number" {
			guard += " AND (" + path + ")::numeric BETWEEN 0 AND 1"
		}
		if typ == "integer" {
			guard += " AND " + path + " ~ '^[0-9]{1,15}$'"
		}
		return "CASE WHEN " + valid + " AND jsonb_typeof(" + result + "->'" + key + "')='number' THEN CASE WHEN " + guard + " THEN (" + path + ")::numeric END END"
	}
	return "CASE WHEN " + valid + " AND jsonb_typeof(" + result + "->'" + key + "')='string' THEN " + path + " END"
}
func analyticsSource(dataset string, a domain.AnalyticsAccess, pin domain.AnalyticsExecutionPin) (analyticsSQLSource, error) {
	f := map[string]analyticsSQLField{}
	add := func(id, expr, typ string, n bool) {
		f[id] = analyticsSQLField{expr: expr, typ: typ, nullable: n, label: id}
	}
	add("well.id", "w.id", "id", false)
	add("well.number", "w.well_number", "string", true)
	add("well.ngdu_id", "w.ngdu", "id", false)
	add("well.ngdu_name", "COALESCE(n.name,'')", "string", false)
	add("well.department_id", "w.department", "id", false)
	add("well.department_name", "COALESCE(d.name,'')", "string", false)
	add("well.active", "w.active", "boolean", false)
	add("well.archived", "(w.archived_at IS NOT NULL)", "boolean", false)
	add("well.responsible", "w.responsible", "string", true)
	q := sq.Select().From("well w").LeftJoin("ngdu n ON n.id=w.ngdu").LeftJoin("department d ON d.id=w.department")

	switch dataset {
	case "wells":
	case "incidents":
		q = q.Join("incident i ON i.well_id=w.id")
		add("incident.id", "i.id", "id", false)
		add("incident.failure_date", "i.failure_date", "date", false)
		add("incident.failure_type", "i.failure_type", "string", false)
		add("incident.days_before", "i.days_before", "integer", true)
		add("incident.created_at", "(i.created_at AT TIME ZONE 'UTC')", "timestamp", false)
	case "manual_checks":
		q = q.Join("manual_check c ON c.well_id=w.id")
		q = q.Column("CASE WHEN c.result->>'verdict'='insufficient' THEN 'insufficient' WHEN c.result->>'verdict' IN ('norm','watch','alert') THEN 'scored' ELSE 'incompatible' END AS result_state")
		add("check.id", "c.id", "id", false)
		for _, k := range []string{"start_at", "end_at", "created_at"} {
			add("check."+k, "c."+k, "timestamp", false)
		}
		add("check.points_count", "c.points_count", "integer", false)
		add("check.resolution", "c.resolution", "string", true)
		for _, k := range []string{"latest_risk", "peak_risk", "n_windows", "verdict", "model_name", "model_version"} {
			typ := "string"
			if strings.HasSuffix(k, "risk") {
				typ = "number"
			}
			if k == "n_windows" {
				typ = "integer"
			}
			add("check."+k, analyticsResultField("c.result", k, typ, ""), typ, true)
		}
		// Preserve the diagnostic verdict even when risk is unavailable.
		add("check.verdict", "CASE WHEN jsonb_typeof(c.result->'verdict')='string' THEN c.result->>'verdict' END", "string", true)
	case "cohort_outcomes":
		if a.CohortVersion == "" {
			return analyticsSQLSource{}, domain.NewError(domain.Missing, "Сохранённый расчёт недоступен")
		}
		runID := "0"
		if pin.CohortRunID != nil {
			runID = *pin.CohortRunID
		} else {
			q = q.Where("false")
		}
		q = q.JoinClause("JOIN ml_run_snapshot s ON true").JoinClause("JOIN LATERAL jsonb_array_elements(s.snapshot->'outcomes') o(value) ON o.value->>'app_well_id'=w.id::text").Where(sq.Eq{"s.run_id": runID, "s.cohort_version": a.CohortVersion, "s.format_version": 1})
		if pin.CohortAsOf != nil {
			q = q.Where(sq.Eq{"s.as_of": *pin.CohortAsOf})
		}
		q = q.Column("COALESCE(o.value->>'status','incompatible') AS result_state")
		add("cohort.run_id", "s.run_id", "id", false)
		add("cohort.as_of", "s.as_of", "timestamp", false)
		add("cohort.status", "o.value->>'status'", "enum", false)
		add("cohort.reason_code", "o.value->>'reason_code'", "string", true)
		add("cohort.resolution", "o.value->>'resolution'", "string", true)
		for _, k := range []string{"latest_risk", "peak_risk", "n_windows", "verdict"} {
			typ := "string"
			if strings.HasSuffix(k, "risk") {
				typ = "number"
			}
			if k == "n_windows" {
				typ = "integer"
			}
			add("cohort."+k, analyticsResultField("(o.value->'result')", k, typ, "o.value->>'status'='scored'"), typ, true)
		}

	default:
		return analyticsSQLSource{}, domain.NewError(domain.Invalid, "Неизвестный relational dataset")
	}
	q = analyticsScope(q, a)

	// Assign server aliases in deterministic order; identifiers never come from clients.
	normalized := []string{}
	for _, id := range analyticsFieldIDs(f) {
		v := f[id]
		normalized = append(normalized, analyticsWire(v.expr, v))
		q = q.Column(v.expr + " AS " + analyticsFieldAlias(id))
		v.expr = analyticsFieldAlias(id)
		f[id] = v
	}
	q = q.Column("octet_length(jsonb_build_array(" + strings.Join(normalized, ",") + ")::text)::bigint AS input_bytes")
	return analyticsSQLSource{query: q, fields: f}, nil
}
func analyticsFieldIDs(f map[string]analyticsSQLField) []string {
	ids := make([]string, 0, len(f))
	for k := range f {
		ids = append(ids, k)
	}
	slices.Sort(ids)
	return ids
}
func analyticsFieldAlias(id string) string { return "f_" + strings.ReplaceAll(id, ".", "_") }
func analyticsScope(q sq.SelectBuilder, a domain.AnalyticsAccess) sq.SelectBuilder {
	if a.WellIDs != nil {
		q = q.Where(sq.Eq{"w.id": a.WellIDs})
	}
	if a.Principal.Role != "admin" {
		q = q.Where(sq.Eq{"w.fund_type": a.Scope.Funds})
		if a.Scope.NGDUs != nil {
			q = q.Where(sq.Eq{"w.ngdu": *a.Scope.NGDUs})
		}
		if a.Scope.Departments != nil {
			q = q.Where(sq.Eq{"w.department": *a.Scope.Departments})
		}
	}
	return q
}
func analyticsWire(expr string, f analyticsSQLField) string {
	switch f.typ {
	case "id":
		return "(" + expr + ")::text"
	case "date":
		return "to_char(" + expr + ",'YYYY-MM-DD')"
	case "timestamp":
		return "to_char((" + expr + ") AT TIME ZONE 'UTC','YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
	default:
		return expr
	}
}
func analyticsAlias(i int) string { return fmt.Sprintf("v%d", i) }
