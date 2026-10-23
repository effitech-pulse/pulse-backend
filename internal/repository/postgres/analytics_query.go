package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type AnalyticsQueryStore struct{ pool *pgxpool.Pool }

var _ service.AnalyticsQueryStore = (*AnalyticsQueryStore)(nil)

func NewAnalyticsQueryStore(pool *pgxpool.Pool) *AnalyticsQueryStore {
	return &AnalyticsQueryStore{pool: pool}
}
func analyticsQueryAllowed(a domain.AnalyticsAccess) error {
	if !a.Enabled || !a.CanRead || (!a.CanQuery && !a.CanPreview) {
		return domain.NewError(domain.Forbidden, "Аналитика недоступна")
	}
	return nil
}
func analyticsQueryInvalid(s string) error {
	return domain.NewError(domain.Invalid, "Некорректный запрос аналитики: "+s)
}
func analyticsReadTx(ctx context.Context, p *pgxpool.Pool) (pgx.Tx, error) {
	tx, e := p.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return nil, e
	}
	if _, e = tx.Exec(ctx, "SET LOCAL statement_timeout='3s'"); e != nil {
		_ = tx.Rollback(ctx)
		return nil, e
	}
	if _, e = tx.Exec(ctx, "SET LOCAL lock_timeout='500ms'"); e != nil {
		_ = tx.Rollback(ctx)
		return nil, e
	}
	return tx, nil
}
func analyticsSQL(q sq.SelectBuilder) (string, []any, error) {
	return q.PlaceholderFormat(sq.Dollar).ToSql()
}
func analyticsScalar(v any) domain.AnalyticsScalar { b, _ := json.Marshal(v); return b }

type analyticsOutput struct {
	expr  string
	field analyticsSQLField
	id    string
}
type analyticsOrder struct {
	expr  string
	field analyticsSQLField
	desc  bool
}

// Execute applies the candidate/input preflight and the final query in one
// read-only snapshot and one 3s deadline. No result is returned on any cap/error.
func (s *AnalyticsQueryStore) Execute(ctx context.Context, a domain.AnalyticsAccess, p domain.AnalyticsPlan, pin domain.AnalyticsExecutionPin, page domain.AnalyticsQueryPage) (domain.AnalyticsQueryBatch, error) {
	fail := func(e error) (domain.AnalyticsQueryBatch, error) { return domain.AnalyticsQueryBatch{}, e }
	if e := analyticsQueryAllowed(a); e != nil {
		return fail(e)
	}
	if page.Size == 0 {
		page.Size = 50
	}
	if page.Size < 1 || page.Size > 500 {
		return fail(analyticsQueryInvalid("page"))
	}
	if pin.EvaluatedAt.IsZero() {
		return fail(analyticsQueryInvalid("execution time"))
	}
	if p.Kind == "line" {
		page.Size = 2000
	}
	if p.Kind == "category_bar" {
		page.Size = 100
	}
	if p.Timezone == "" {
		p.Timezone = "Europe/Moscow"
	}
	if _, e := time.LoadLocation(p.Timezone); e != nil {
		return fail(analyticsQueryInvalid("timezone"))
	}
	src, e := analyticsSource(p.Query.DatasetID, a, pin)
	if e != nil {
		return fail(e)
	}
	// Labels/units come from the same server descriptor used to validate the plan.
	catalog, e := (service.AnalyticsCatalog{CohortProfile: a.CohortVersion != ""}).Build(ctx, a)
	if e != nil {
		return fail(e)
	}
	for _, dataset := range catalog.Datasets {
		if dataset.ID == p.Query.DatasetID {
			for _, descriptor := range dataset.Fields {
				if field, ok := src.fields[descriptor.ID]; ok {
					field.label = descriptor.Label
					field.unit = descriptor.Unit
					src.fields[descriptor.ID] = field
				}
			}
		}
	}
	// Time bounds are mandatory preflight bounds; all value filters remain later.
	bounded := sq.Select("*").FromSelect(src.query, "source")
	primaryTime := map[string]string{"incidents": "incident.failure_date", "manual_checks": "check.created_at"}[p.Query.DatasetID]
	for _, f := range p.Query.Where {
		if f.Filter.Op == "range" && f.Target.ID == primaryTime {
			field, ok := src.fields[f.Target.ID]
			if !ok {
				return fail(analyticsQueryInvalid("time field"))
			}
			cond, e := analyticsPredicate(field.expr, field.typ, f.Filter, p.Timezone, pin.EvaluatedAt)
			if e != nil {
				return fail(e)
			}
			bounded = bounded.Where(cond)
		}
	}
	bounded = bounded.Limit(100001)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, e := analyticsReadTx(ctx, s.pool)
	if e != nil {
		return fail(e)
	}
	defer tx.Rollback(ctx)
	pre := sq.Select("count(*)", "COALESCE(sum(input_bytes),0)").FromSelect(bounded, "candidate")
	sql, args, e := analyticsSQL(pre)
	if e != nil {
		return fail(e)
	}
	var count, inputBytes int64
	if e = tx.QueryRow(ctx, sql, args...).Scan(&count, &inputBytes); e != nil {
		return fail(e)
	}
	if count > 100000 || inputBytes > 16<<20 {
		return fail(analyticsQueryInvalid("input_budget_exceeded"))
	}
	filtered := sq.Select("*").Column(sq.Expr("?::text AS analytics_timezone", p.Timezone)).FromSelect(bounded, "candidate")
	for _, f := range p.Query.Where {
		field, ok := src.fields[f.Target.ID]
		if !ok {
			return fail(analyticsQueryInvalid("field"))
		}
		cond, e := analyticsPredicate(field.expr, field.typ, f.Filter, p.Timezone, pin.EvaluatedAt)
		if e != nil {
			return fail(e)
		}
		filtered = filtered.Where(cond)
	}
	meta := domain.AnalyticsQueryMeta{GeneratedAt: pin.EvaluatedAt, DatasetID: p.Query.DatasetID, ScopeRevision: a.ScopeRevision, InputCount: count, Completeness: "complete", MetadataTemporalSemantics: "current", Warnings: []string{}, Channels: []domain.AnalyticsQualityCounts{}, CohortRunID: pin.CohortRunID, CohortAsOf: pin.CohortAsOf, SourceVersion: "relational:v1", AggregationBasis: "complete_rows", Lineage: "saved_relational"}
	if pin.DefinitionRevision != "" {
		meta.DefinitionRevision = &pin.DefinitionRevision
	}

	qualitySet := false
	for _, id := range analyticsFieldIDs(src.fields) {
		if !strings.HasSuffix(id, "risk") || !analyticsPlanUses(p, id) {
			continue
		}
		f := src.fields[id]
		quality := sq.Select("count(*)", "count("+f.expr+")", "count(*) FILTER(WHERE result_state='insufficient')", "count(*) FILTER(WHERE result_state='error')").FromSelect(filtered, "quality")
		sql, args, e = analyticsSQL(quality)
		if e != nil {
			return fail(e)
		}
		var total, valid, insufficient, failed int64
		if e = tx.QueryRow(ctx, sql, args...).Scan(&total, &valid, &insufficient, &failed); e != nil {
			return fail(e)
		}
		meta.Warnings = append(meta.Warnings, fmt.Sprintf("risk_quality:%s:valid=%d:null=%d", id, valid, total-valid))
		if qualitySet {
			continue
		}
		qualitySet = true
		meta.ValidCount = valid
		meta.NullCount = total - valid
		meta.Warnings = append(meta.Warnings, "quality_basis:"+id)
		if insufficient > 0 {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("insufficient_results:%d", insufficient))
		}
		if failed > 0 {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("error_results:%d", failed))
		}
		if total-valid-insufficient-failed > 0 {
			meta.Warnings = append(meta.Warnings, fmt.Sprintf("unavailable_results:%d", total-valid-insufficient-failed))
		}
	}
	if p.Query.Histogram != nil {
		return s.histogram(ctx, tx, filtered, src, p, meta)
	}
	outputs, orders, result, e := analyticsResultQuery(filtered, src, p)
	if e != nil {
		return fail(e)
	}
	if p.Query.Mode != "rows" {
		capRows := 2000
		if p.Kind == "bar" || p.Kind == "category_bar" {
			capRows = 100
		}
		sql, args, e = analyticsSQL(sq.Select("count(*)").FromSelect(result.Limit(uint64(capRows+1)), "groups"))
		if e != nil {
			return fail(e)
		}
		var groups int64
		if e = tx.QueryRow(ctx, sql, args...).Scan(&groups); e != nil {
			return fail(e)
		}
		if groups > int64(capRows) {
			return fail(analyticsQueryInvalid("result_budget_exceeded"))
		}
	}
	cols := make([]domain.AnalyticsResultColumn, len(outputs))
	wire := make([]string, len(outputs))
	for i, o := range outputs {
		cols[i] = analyticsColumn(o.id, o.field)
		wire[i] = analyticsWire(analyticsAlias(i), o.field)
	}
	keys := make([]string, len(orders))
	for i, o := range orders {
		keys[i] = analyticsWire(fmt.Sprintf("k%d", i), o.field)
	}
	outer := sq.Select("jsonb_build_array("+strings.Join(wire, ",")+")", "jsonb_build_array("+strings.Join(keys, ",")+")").FromSelect(result, "result")
	if page.After != nil {
		cond, e := analyticsAfter(orders, page.After)
		if e != nil {
			return fail(e)
		}
		outer = outer.Where(cond)
	}
	for i, o := range orders {
		direction := " ASC NULLS LAST"
		if o.desc {
			direction = " DESC NULLS LAST"
		}
		outer = outer.OrderBy(fmt.Sprintf("k%d", i) + direction)
	}
	outer = outer.Limit(uint64(page.Size + 1))
	sql, args, e = analyticsSQL(outer)
	if e != nil {
		return fail(e)
	}
	rows, e := tx.Query(ctx, sql, args...)
	if e != nil {
		return fail(e)
	}
	defer rows.Close()
	out := domain.AnalyticsQueryBatch{Columns: cols, Rows: [][]domain.AnalyticsScalar{}, Meta: meta}
	var last *domain.AnalyticsKeyset
	size := 0
	for rows.Next() {
		var raw, key []byte
		if e = rows.Scan(&raw, &key); e != nil {
			return fail(e)
		}
		size += len(raw) + len(key)
		if size > 2<<20 {
			return fail(analyticsQueryInvalid("output_budget_exceeded"))
		}
		if len(out.Rows) == page.Size {
			out.NextKey = last
			break
		}
		var r []domain.AnalyticsScalar
		if e = json.Unmarshal(raw, &r); e != nil {
			return fail(e)
		}
		out.Rows = append(out.Rows, r)
		last, e = analyticsDecodeKey(key, orders)
		if e != nil {
			return fail(e)
		}
	}
	if e = rows.Err(); e != nil {
		return fail(e)
	}
	rows.Close()
	if e = analyticsEncodeIntegers(&out); e != nil {
		return fail(e)
	}
	if raw, e := json.Marshal(out); e != nil {
		return fail(e)
	} else if len(raw) > (2<<20)-8192 {
		return fail(analyticsQueryInvalid("output_budget_exceeded"))
	}
	if e = tx.Commit(ctx); e != nil {
		return fail(e)
	}
	return out, nil
}
func analyticsColumn(id string, f analyticsSQLField) domain.AnalyticsResultColumn {
	role := "dimension"
	if f.typ == "number" || f.typ == "integer" {
		role = "measure"
	}
	if f.typ == "date" || f.typ == "timestamp" {
		role = "time"
	}
	encoding := "json_scalar"
	if f.typ == "id" && id != "check.id" {
		encoding = "decimal_string"
	}
	return domain.AnalyticsResultColumn{ID: id, Label: f.label, Type: f.typ, Nullable: f.nullable, Unit: f.unit, WireEncoding: encoding, SemanticRole: role}
}
func analyticsResultQuery(filtered sq.SelectBuilder, src analyticsSQLSource, p domain.AnalyticsPlan) ([]analyticsOutput, []analyticsOrder, sq.SelectBuilder, error) {
	q := sq.Select().FromSelect(filtered, "filtered")
	out := []analyticsOutput{}
	targets := map[string]analyticsOutput{}
	grain := []string{}
	add := func(id, expr string, f analyticsSQLField) {
		o := analyticsOutput{expr: expr, field: f, id: id}
		out = append(out, o)
		targets[id] = o
	}
	if p.Query.Mode == "rows" {
		for _, id := range p.Query.Columns {
			f, ok := src.fields[id]
			if !ok {
				return nil, nil, q, analyticsQueryInvalid("column")
			}
			add(id, f.expr, f)
		}
		grain = append(grain, p.Grain...)
	} else {
		for _, d := range p.Query.GroupBy {
			f, ok := src.fields[d.FieldID]
			if !ok {
				return nil, nil, q, analyticsQueryInvalid("dimension")
			}
			expr := f.expr
			if d.Bucket != "" {
				if f.typ != "date" && f.typ != "timestamp" {
					return nil, nil, q, analyticsQueryInvalid("bucket field")
				}
				if d.Bucket != "hour" && d.Bucket != "day" && d.Bucket != "week" && d.Bucket != "month" {
					return nil, nil, q, analyticsQueryInvalid("bucket")
				}
				zone := "analytics_timezone"
				if d.Bucket == "hour" {
					zone = "'UTC'"
				}
				if f.typ == "date" {
					expr = "date_trunc('" + d.Bucket + "'," + expr + "::timestamp)::date"
				} else {
					expr = "(date_trunc('" + d.Bucket + "'," + expr + " AT TIME ZONE " + zone + ") AT TIME ZONE " + zone + ")"
				}
			}
			add(d.FieldID, expr, f)
			q = q.GroupBy(expr)
			grain = append(grain, d.FieldID)
		}
		for _, m := range p.Query.Metrics {
			expr := "count(*)"
			f := analyticsSQLField{typ: "integer", label: m.ID}
			if m.Op != "count_rows" {
				v, ok := src.fields[m.FieldID]
				if !ok {
					return nil, nil, q, analyticsQueryInvalid("metric field")
				}
				switch m.Op {
				case "count":
					expr = "count(" + v.expr + ")"
				case "count_distinct":
					expr = "count(DISTINCT " + v.expr + ")"
				case "min", "max", "avg", "sum":
					expr = m.Op + "(" + v.expr + ")"
					f = v
					f.nullable = true
					if m.Op == "avg" {
						f.typ = "number"
					}
				default:
					return nil, nil, q, analyticsQueryInvalid("metric op")
				}
			}
			f.label = m.ID
			add(m.ID, expr, f)
		}
	}
	for _, h := range p.Query.Having {
		o, ok := targets[h.Target.ID]
		if !ok {
			return nil, nil, q, analyticsQueryInvalid("having")
		}
		cond, e := analyticsPredicate(o.expr, o.field.typ, h.Filter, p.Timezone, time.Time{})
		if e != nil {
			return nil, nil, q, e
		}
		q = q.Having(cond)
	}
	orders := []analyticsOrder{}
	seen := map[string]bool{}
	appendOrder := func(id string, desc bool) error {
		o, ok := targets[id]
		if !ok && p.Query.Mode == "rows" {
			f, found := src.fields[id]
			o = analyticsOutput{expr: f.expr, field: f}
			ok = found
		}
		if !ok {
			return analyticsQueryInvalid("sort")
		}
		if !seen[id] {
			orders = append(orders, analyticsOrder{expr: o.expr, field: o.field, desc: desc})
			seen[id] = true
		}
		return nil
	}
	for _, s := range p.Sorts {
		if s.Direction != "asc" && s.Direction != "desc" {
			return nil, nil, q, analyticsQueryInvalid("direction")
		}
		if e := appendOrder(s.Target.ID, s.Direction == "desc"); e != nil {
			return nil, nil, q, e
		}
	}
	for _, id := range grain {
		if e := appendOrder(id, false); e != nil {
			return nil, nil, q, e
		}
	}
	for i, o := range out {
		q = q.Column(o.expr + " AS " + analyticsAlias(i))
	}
	for i, o := range orders {
		q = q.Column(o.expr + fmt.Sprintf(" AS k%d", i))
	}
	return out, orders, q, nil
}
func analyticsPredicate(expr, typ string, f domain.AnalyticsFilter, zone string, at time.Time) (sq.Sqlizer, error) {
	vals := make([]any, 0, len(f.Values))
	for _, raw := range f.Values {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var v any
		if e := d.Decode(&v); e != nil {
			return nil, e
		}
		if n, ok := v.(json.Number); ok {
			v = n.String()
		}
		vals = append(vals, v)
	}
	switch f.Op {
	case "is_null":
		return sq.Eq{expr: nil}, nil
	case "is_not_null":
		return sq.NotEq{expr: nil}, nil
	case "eq":
		if len(vals) == 1 {
			return sq.Eq{expr: vals[0]}, nil
		}
	case "in":
		return sq.Eq{expr: vals}, nil
	case "gt", "gte", "lt", "lte":
		if len(vals) == 1 {
			ops := map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}
			return sq.Expr(expr+ops[f.Op]+"?", vals[0]), nil
		}
	case "between":
		if len(vals) == 2 {
			return sq.And{sq.Expr(expr+">=?", vals[0]), sq.Expr(expr+"<=?", vals[1])}, nil
		}
	case "prefix":
		if len(vals) == 1 {
			s, ok := vals[0].(string)
			if !ok {
				break
			}
			return sq.Expr("starts_with("+expr+",?)", s), nil
		}
	case "range":
		if f.Range != nil {
			from, to, e := service.ResolveAnalyticsRange(*f.Range, typ, zone, at)
			if e != nil {
				return nil, e
			}
			cast := "timestamptz"
			if typ == "date" {
				cast = "date"
			}
			return sq.And{sq.Expr(expr+">=?::"+cast, from), sq.Expr(expr+"<?::"+cast, to)}, nil
		}
	}
	return nil, analyticsQueryInvalid("predicate")
}
func analyticsDecodeKey(raw []byte, orders []analyticsOrder) (*domain.AnalyticsKeyset, error) {
	var vals []json.RawMessage
	if e := json.Unmarshal(raw, &vals); e != nil {
		return nil, e
	}
	out := &domain.AnalyticsKeyset{}
	for i, v := range vals {
		k := domain.AnalyticsKeyValue{Kind: orders[i].field.typ}
		if string(v) == "null" {
			k.Kind = "null"
		} else {
			switch k.Kind {
			case "id", "string", "enum", "date":
				if e := json.Unmarshal(v, &k.String); e != nil {
					return nil, e
				}
			case "timestamp":
				var str string
				_ = json.Unmarshal(v, &str)
				tm, e := time.Parse(time.RFC3339Nano, str)
				if e != nil {
					return nil, e
				}
				k.Time = tm
			case "boolean":
				if e := json.Unmarshal(v, &k.Boolean); e != nil {
					return nil, e
				}
			default:
				k.Number = json.Number(v)
			}
		}
		out.Values = append(out.Values, k)
	}
	return out, nil
}
func analyticsAfter(orders []analyticsOrder, key *domain.AnalyticsKeyset) (sq.Sqlizer, error) {
	if len(key.Values) != len(orders) {
		return nil, analyticsQueryInvalid("cursor tuple")
	}
	ors := sq.Or{}
	prefix := sq.And{}
	for i, o := range orders {
		k := key.Values[i]
		name := fmt.Sprintf("k%d", i)
		if k.Kind == "null" {
			prefix = append(prefix, sq.Eq{name: nil})
			continue
		}
		if k.Kind != o.field.typ {
			return nil, analyticsQueryInvalid("cursor type")
		}
		var v any
		switch k.Kind {
		case "id", "string", "enum", "date":
			v = k.String
		case "timestamp":
			v = k.Time
		case "boolean":
			v = k.Boolean
		case "integer", "number":
			v = k.Number.String()
		default:
			return nil, analyticsQueryInvalid("cursor type")
		}
		op := ">"
		if o.desc {
			op = "<"
		}
		branch := append(sq.And{}, prefix...)
		branch = append(branch, sq.Or{sq.Expr(name+op+"?", v), sq.Eq{name: nil}})
		ors = append(ors, branch)
		prefix = append(prefix, sq.Eq{name: v})
	}
	return ors, nil
}

func (s *AnalyticsQueryStore) histogram(ctx context.Context, tx pgx.Tx, filtered sq.SelectBuilder, src analyticsSQLSource, p domain.AnalyticsPlan, meta domain.AnalyticsQueryMeta) (domain.AnalyticsQueryBatch, error) {
	fail := func(e error) (domain.AnalyticsQueryBatch, error) { return domain.AnalyticsQueryBatch{}, e }
	f, ok := src.fields[p.Query.Histogram.FieldID]
	if !ok || (f.typ != "number" && f.typ != "integer") {
		return fail(analyticsQueryInvalid("histogram field"))
	}
	sql, args, e := analyticsSQL(sq.Select(f.expr+"::double precision").FromSelect(filtered, "filtered"))
	if e != nil {
		return fail(e)
	}
	rows, e := tx.Query(ctx, sql, args...)
	if e != nil {
		return fail(e)
	}
	meta.NullCount = 0
	values := []float64{}
	for rows.Next() {
		var v *float64
		if e = rows.Scan(&v); e != nil {
			rows.Close()
			return fail(e)
		}
		if v == nil {
			meta.NullCount++
		} else {
			values = append(values, *v)
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return fail(e)
	}
	meta.ValidCount = int64(len(values))
	binsCount := p.Query.Histogram.BinCount
	if binsCount == 0 {
		binsCount = 20
	}
	bins, e := service.BuildHistogram(values, binsCount)
	if e != nil {
		return fail(e)
	}
	out := domain.AnalyticsQueryBatch{Rows: [][]domain.AnalyticsScalar{}, Meta: meta, Columns: []domain.AnalyticsResultColumn{{ID: "lower", Type: "number", WireEncoding: "json_scalar"}, {ID: "upper", Type: "number", WireEncoding: "json_scalar"}, {ID: "count", Type: "integer", WireEncoding: "json_scalar"}, {ID: "degenerate", Type: "boolean", WireEncoding: "json_scalar"}}}
	// Histogram is a bounded complete chart, not a page of source samples.
	for _, b := range bins {
		out.Rows = append(out.Rows, []domain.AnalyticsScalar{analyticsScalar(b.Lower), analyticsScalar(b.Upper), analyticsScalar(b.Count), analyticsScalar(b.Degenerate)})
	}
	if e = tx.Commit(ctx); e != nil {
		return fail(e)
	}
	return out, nil
}

func (s *AnalyticsQueryStore) ResolveExecution(ctx context.Context, a domain.AnalyticsAccess, ref domain.AnalyticsRunRef, revision string) (domain.AnalyticsExecutionPin, error) {
	out := domain.AnalyticsExecutionPin{EvaluatedAt: time.Now().UTC(), DefinitionRevision: revision}
	if e := analyticsQueryAllowed(a); e != nil {
		return out, e
	}
	if a.CohortVersion == "" {
		return out, nil
	}
	if ref.Kind != "latest" && ref.Kind != "selected" {
		return out, analyticsQueryInvalid("run reference")
	}
	q := analyticsVisibleRuns(a).OrderBy("s.run_id DESC").Limit(1)
	if ref.Kind == "selected" {
		id, e := strconv.ParseInt(ref.RunID, 10, 64)
		if e != nil || id <= 0 || strconv.FormatInt(id, 10) != ref.RunID {
			return out, analyticsQueryInvalid("run ID")
		}
		q = q.Where(sq.Eq{"s.run_id": id})
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	sql, args, e := analyticsSQL(q)
	if e != nil {
		return out, e
	}
	var id int64
	var at time.Time
	tx, e := analyticsReadTx(ctx, s.pool)
	if e != nil {
		return domain.AnalyticsExecutionPin{}, e
	}
	defer tx.Rollback(ctx)
	e = tx.QueryRow(ctx, sql, args...).Scan(&id, &at)
	if errors.Is(e, pgx.ErrNoRows) {
		if ref.Kind == "latest" {
			return out, nil
		}
		return domain.AnalyticsExecutionPin{}, domain.NewError(domain.Missing, "Сохранённый расчёт недоступен")
	}
	if e != nil {
		return domain.AnalyticsExecutionPin{}, e
	}
	str := strconv.FormatInt(id, 10)
	out.CohortRunID = &str
	out.CohortAsOf = &at
	if e = tx.Commit(ctx); e != nil {
		return domain.AnalyticsExecutionPin{}, e
	}
	return out, nil
}
func analyticsVisibleRuns(a domain.AnalyticsAccess) sq.SelectBuilder {
	visible := analyticsScope(sq.Select("1").From("well w"), a).Where("o.value->>'app_well_id'=w.id::text")
	exists := sq.Select("1").From("jsonb_array_elements(s.snapshot->'outcomes') o(value)").Where(sq.Expr("EXISTS (?)", visible))
	return sq.Select("s.run_id", "s.as_of").From("ml_run_snapshot s").Join("ml_run r ON r.id=s.run_id").Where(sq.Eq{"s.cohort_version": a.CohortVersion, "s.format_version": 1, "r.profile": "cohort"}).Where(sq.Expr("EXISTS (?)", exists))
}
func (s *AnalyticsQueryStore) Options(ctx context.Context, a domain.AnalyticsAccess, q domain.AnalyticsOptionsQuery, page domain.AnalyticsOptionsPage) (domain.AnalyticsOptionsBatch, error) {
	fail := func(e error) (domain.AnalyticsOptionsBatch, error) { return domain.AnalyticsOptionsBatch{}, e }
	if !a.Enabled || !a.CanRead || (!a.CanCreate && !a.CanEdit) {
		return fail(domain.NewError(domain.Forbidden, "Селекторы недоступны"))
	}
	if page.Limit == 0 {
		page.Limit = 20
	}
	if page.Limit < 1 || page.Limit > 100 {
		return fail(analyticsQueryInvalid("options page"))
	}
	query := sq.Select()
	desc := false
	switch q.Kind {
	case "cohort_run":
		if a.CohortVersion == "" {
			return fail(analyticsQueryInvalid("cohort profile"))
		}
		query = analyticsVisibleRuns(a)
		desc = true
	case "field":
		switch q.DatasetID {
		case "wells", "incidents", "manual_checks", "telemetry":
		case "cohort_outcomes":
			if a.CohortVersion == "" {
				return fail(analyticsQueryInvalid("cohort profile"))
			}
		default:
			return fail(analyticsQueryInvalid("options dataset"))
		}
		expr, label := "", ""
		switch q.FieldID {
		case "well.id":
			expr = "w.id"
			label = "COALESCE(NULLIF(w.well_number,'' ) || ' · ', '') || w.id::text"
		case "well.ngdu_id":
			expr = "w.ngdu"
			label = "COALESCE(n.name,w.ngdu::text)"
		case "well.department_id":
			expr = "w.department"
			label = "COALESCE(d.name,w.department::text)"
		default:
			return fail(analyticsQueryInvalid("options field"))
		}
		base := analyticsScope(sq.Select(expr+" AS id", label+" AS label").Distinct().From("well w").LeftJoin("ngdu n ON n.id=w.ngdu").LeftJoin("department d ON d.id=w.department"), a)
		query = sq.Select("id", "label").FromSelect(base, "options")
		if q.Search != "" {
			query = query.Where(sq.Expr("strpos(lower(label),lower(?))>0", q.Search))
		}
	default:
		return fail(analyticsQueryInvalid("options kind"))
	}
	idcol := "id"
	if desc {
		idcol = "s.run_id"
	}
	if q.Values != nil {
		if len(q.Values) < 1 || len(q.Values) > 100 {
			return fail(analyticsQueryInvalid("options values"))
		}
		query = query.Where(sq.Eq{idcol: q.Values})
	} else if page.After != nil {
		op := ">"
		if desc {
			op = "<"
		}
		query = query.Where(sq.Expr(idcol+op+"?", page.After.ID))
	}
	order := " ASC"
	if desc {
		order = " DESC"
	}
	query = query.OrderBy(idcol + order)
	if q.Values == nil {
		query = query.Limit(uint64(page.Limit + 1))
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, e := analyticsReadTx(ctx, s.pool)
	if e != nil {
		return fail(e)
	}
	defer tx.Rollback(ctx)
	sql, args, e := analyticsSQL(query)
	if e != nil {
		return fail(e)
	}
	rows, e := tx.Query(ctx, sql, args...)
	if e != nil {
		return fail(e)
	}
	out := domain.AnalyticsOptionsBatch{Items: []domain.AnalyticsOption{}}
	for rows.Next() {
		var id int64
		var item domain.AnalyticsOption
		if desc {
			var at time.Time
			e = rows.Scan(&id, &at)
			item.AsOf = &at
			item.Label = fmt.Sprintf("Расчёт %d · %s", id, at.UTC().Format(time.RFC3339))
		} else {
			e = rows.Scan(&id, &item.Label)
		}
		if e != nil {
			rows.Close()
			return fail(e)
		}
		item.Value = strconv.FormatInt(id, 10)
		out.Items = append(out.Items, item)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return fail(e)
	}
	if q.Values != nil {
		if len(out.Items) != len(q.Values) {
			return fail(domain.NewError(domain.Missing, "Значение недоступно"))
		}
	} else if len(out.Items) > page.Limit {
		out.Items = out.Items[:page.Limit]
		out.NextKey = &domain.AnalyticsOptionsKey{ID: out.Items[len(out.Items)-1].Value}
	}
	if e = tx.Commit(ctx); e != nil {
		return fail(e)
	}
	return out, nil
}

func analyticsPlanUses(p domain.AnalyticsPlan, id string) bool {
	for _, c := range p.Query.Columns {
		if c == id {
			return true
		}
	}
	for _, m := range p.Query.Metrics {
		if m.FieldID == id {
			return true
		}
	}
	return p.Query.Histogram != nil && p.Query.Histogram.FieldID == id
}

// A column has one declared encoding. Promote all its non-null cells together
// if any integer is outside JavaScript's exact integer range.
func analyticsEncodeIntegers(batch *domain.AnalyticsQueryBatch) error {
	safe := big.NewInt(9007199254740991)
	for i := range batch.Columns {
		if batch.Columns[i].Type != "integer" {
			continue
		}
		promote := false
		for _, row := range batch.Rows {
			if string(row[i]) == "null" {
				continue
			}
			n, ok := new(big.Int).SetString(string(row[i]), 10)
			if !ok {
				return analyticsQueryInvalid("integer result")
			}
			if n.Abs(n).Cmp(safe) > 0 {
				promote = true
			}
		}
		if promote {
			batch.Columns[i].WireEncoding = "decimal_string"
			for _, row := range batch.Rows {
				if string(row[i]) != "null" {
					row[i] = analyticsScalar(string(row[i]))
				}
			}
		}
	}
	return nil
}
