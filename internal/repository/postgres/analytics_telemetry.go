package postgres

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// AnalyticsArchiveReader не имеет методов collection/ML/fleet/stream.
type AnalyticsArchiveReader interface {
	Bounds(context.Context, string) (domain.TelemetryBounds, error)
	ReadComplete(context.Context, domain.AnalyticsArchiveInput) (domain.AnalyticsTelemetryInputSet, error)
}
type AnalyticsTelemetryReader struct {
	pool    *pgxpool.Pool
	archive AnalyticsArchiveReader
}

func NewAnalyticsTelemetryReader(pool *pgxpool.Pool, archive AnalyticsArchiveReader) *AnalyticsTelemetryReader {
	return &AnalyticsTelemetryReader{pool: pool, archive: archive}
}

var _ service.AnalyticsTelemetryReader = (*AnalyticsTelemetryReader)(nil)

type atWell struct {
	legacy *int64
	fields map[string]domain.AnalyticsScalar
	bytes  int64
}

func atScopedWell(ctx context.Context, tx pgx.Tx, a domain.AnalyticsAccess, id int64) (atWell, error) {
	metadataSQL := `json_build_object('well.id',w.id::text,'well.number',w.well_number,'well.ngdu_id',w.ngdu::text,'well.ngdu_name',COALESCE(n.name,''),'well.department_id',w.department::text,'well.department_name',COALESCE(d.name,''),'well.active',w.active,'well.archived',w.archived_at IS NOT NULL,'well.responsible',w.responsible)`
	q := analyticsScope(sq.Select("w.unitek_id", "octet_length(("+metadataSQL+")::text)", "CASE WHEN octet_length(("+metadataSQL+")::text)<=16777216 THEN "+metadataSQL+" END").From("well w").LeftJoin("ngdu n ON n.id=w.ngdu").LeftJoin("department d ON d.id=w.department"), a).Where(sq.Eq{"w.id": id})
	sql, args, e := analyticsSQL(q)
	if e != nil {
		return atWell{}, e
	}
	var out atWell
	var raw []byte
	e = tx.QueryRow(ctx, sql, args...).Scan(&out.legacy, &out.bytes, &raw)
	if e == pgx.ErrNoRows {
		return out, domain.NewError(domain.Forbidden, "scope_changed")
	}
	if e != nil {
		return out, e
	}
	if out.bytes > 16<<20 || len(raw) == 0 {
		return atWell{}, domain.NewError(domain.Invalid, "incomplete_source")
	}
	e = json.Unmarshal(raw, &out.fields)
	return out, e
}
func atLocalKeys(id int64, w atWell) []string {
	keys := []string{"pulse:" + strconv.FormatInt(id, 10)}
	if w.legacy != nil {
		keys = append(keys, strconv.FormatInt(*w.legacy, 10))
	}
	return keys
}
func atLocalBounds(ctx context.Context, tx pgx.Tx, keys []string) (domain.TelemetryBounds, error) {
	// Две индексные крайние строки, не полный unbounded scan истории.
	var b domain.TelemetryBounds
	for _, key := range keys {
		for _, desc := range []bool{false, true} {
			order := "measured_at ASC"
			if desc {
				order = "measured_at DESC"
			}
			sql, args, e := analyticsSQL(sq.Select("measured_at").From("telemetry_measurement").Where(sq.Eq{"well_id": key}).OrderBy(order).Limit(1))
			if e != nil {
				return b, e
			}
			var tm time.Time
			e = tx.QueryRow(ctx, sql, args...).Scan(&tm)
			if e == pgx.ErrNoRows {
				continue
			}
			if e != nil {
				return b, e
			}
			if b.Start == nil || tm.Before(*b.Start) {
				v := tm
				b.Start = &v
			}
			if b.End == nil || tm.After(*b.End) {
				v := tm
				b.End = &v
			}
		}
	}
	return b, nil
}
func atMergeBounds(a, b domain.TelemetryBounds) domain.TelemetryBounds {
	if b.Start != nil && (a.Start == nil || b.Start.Before(*a.Start)) {
		a.Start = b.Start
	}
	if b.End != nil && (a.End == nil || b.End.After(*a.End)) {
		a.End = b.End
	}
	return a
}
func atResolvedRange(in domain.AnalyticsTelemetryInput, b domain.TelemetryBounds) (time.Time, time.Time, error) {
	if in.Range.Kind == "latest_available_days" {
		if in.Range.Days < 1 || in.Range.Days > 31 {
			return time.Time{}, time.Time{}, analyticsQueryInvalid("telemetry_range")
		}
		if b.End == nil {
			return time.Time{}, time.Time{}, nil
		}
		// End последней метки включается через следующий quantum профиля.
		end := b.End.Add(time.Microsecond)
		if in.Profile == "archive_overlay" {
			end = b.End.UTC().Truncate(time.Hour).Add(time.Hour)
			if end.After(in.EvaluatedAt.UTC().Truncate(time.Hour)) {
				end = in.EvaluatedAt.UTC().Truncate(time.Hour)
			}
		}
		return end.Add(-time.Duration(in.Range.Days) * 24 * time.Hour), end, nil
	}
	from, to, e := service.ResolveAnalyticsRange(in.Range, "timestamp", in.Timezone, in.EvaluatedAt)
	if e != nil {
		return time.Time{}, time.Time{}, e
	}
	f, e := time.Parse(time.RFC3339Nano, from)
	if e != nil {
		return f, time.Time{}, e
	}
	t, e := time.Parse(time.RFC3339Nano, to)
	if e != nil || !f.Before(t) || t.Sub(f) > 31*24*time.Hour {
		return f, t, analyticsQueryInvalid("telemetry_range")
	}
	return f, t, nil
}

// ReadComplete не использует старый Telemetry с cap10k. Все PG preflight/read
// выполняются в одном snapshot и общем3s context; Archive имеет отдельный8s
// budget внутри query10s и не удерживает открытую PG transaction.
func (r *AnalyticsTelemetryReader) ReadComplete(ctx context.Context, a domain.AnalyticsAccess, in domain.AnalyticsTelemetryInput) (domain.AnalyticsTelemetryInputSet, error) {
	empty := domain.AnalyticsTelemetryInputSet{}
	if e := analyticsQueryAllowed(a); e != nil {
		return empty, e
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if in.Profile != "local_stored" && in.Profile != "archive_overlay" {
		return empty, analyticsQueryInvalid("telemetry_profile_unavailable")
	}
	archiveCtx, archiveCancel := context.WithTimeout(ctx, 8*time.Second)
	defer archiveCancel()
	pgBudget := 3 * time.Second
	var externalBounds domain.TelemetryBounds
	var externalID string
	if in.Profile == "archive_overlay" {
		if r.archive == nil {
			return empty, domain.NewError(domain.Unavailable, "archive_profile_unverified")
		}
		// Mapping для внешнего I/O получает собственную короткую scoped transaction.
		mappingStarted := time.Now()
		mappingCtx, done := context.WithTimeout(ctx, pgBudget)
		tx, e := analyticsReadTx(mappingCtx, r.pool)
		if e != nil {
			done()
			return empty, e
		}
		w, e := atScopedWell(mappingCtx, tx, a, in.WellID)
		_ = tx.Rollback(mappingCtx)
		done()
		pgBudget -= time.Since(mappingStarted)
		if e != nil {
			return empty, e
		}
		if w.legacy == nil {
			return empty, domain.NewError(domain.Unavailable, "archive_mapping_unavailable")
		}
		externalID = strconv.FormatInt(*w.legacy, 10)
		if in.Range.Kind == "latest_available_days" {
			var e error
			externalBounds, e = r.archive.Bounds(archiveCtx, externalID)
			if deadlineErr := archiveCtx.Err(); deadlineErr != nil {
				return empty, deadlineErr
			}
			if e != nil {
				return empty, e
			}
		}
	}
	out, e := r.local(ctx, a, in, externalBounds, externalID, pgBudget)
	if e != nil {
		return empty, e
	}
	if in.Profile == "archive_overlay" && !out.From.IsZero() {
		archive, e := r.archive.ReadComplete(archiveCtx, domain.AnalyticsArchiveInput{WellID: externalID, From: out.From, To: out.To})
		if deadlineErr := archiveCtx.Err(); deadlineErr != nil {
			return empty, deadlineErr
		}
		if e != nil {
			return empty, e
		}
		if !archive.Complete {
			return empty, domain.NewError(domain.Invalid, "incomplete_source")
		}
		out.CandidateCount += archive.CandidateCount
		out.InputBytes += archive.InputBytes
		out.ArchiveBytes = archive.ArchiveBytes
		out.Points = append(archive.Points, out.Points...)
		out.SourceVersion += ";" + archive.SourceVersion
	}
	if out.CandidateCount > 100000 || out.InputBytes > 16<<20 || out.ArchiveBytes > 8<<20 {
		return empty, domain.NewError(domain.Invalid, "incomplete_source")
	}
	if e = ctx.Err(); e != nil {
		return empty, e
	}
	return out, nil
}
func (r *AnalyticsTelemetryReader) local(ctx context.Context, a domain.AnalyticsAccess, in domain.AnalyticsTelemetryInput, archiveBounds domain.TelemetryBounds, externalID string, pgBudget time.Duration) (domain.AnalyticsTelemetryInputSet, error) {
	empty := domain.AnalyticsTelemetryInputSet{}
	ctx, cancel := context.WithTimeout(ctx, pgBudget)
	defer cancel()
	tx, e := analyticsReadTx(ctx, r.pool)
	if e != nil {
		return empty, e
	}
	defer tx.Rollback(ctx)
	w, e := atScopedWell(ctx, tx, a, in.WellID)
	if e != nil {
		return empty, e
	}
	if externalID != "" && (w.legacy == nil || strconv.FormatInt(*w.legacy, 10) != externalID) {
		return empty, domain.NewError(domain.Forbidden, "scope_changed")
	}
	keys := atLocalKeys(in.WellID, w)
	bounds := domain.TelemetryBounds{}
	if in.Range.Kind == "latest_available_days" {
		bounds, e = atLocalBounds(ctx, tx, keys)
		if e != nil {
			return empty, e
		}
		bounds = atMergeBounds(bounds, archiveBounds)
	}
	from, to, e := atResolvedRange(in, bounds)
	if e != nil {
		return empty, e
	}
	out := domain.AnalyticsTelemetryInputSet{Complete: true, From: from, To: to, WellFields: w.fields, InputBytes: w.bytes, Points: []domain.AnalyticsTelemetryPoint{}, SourceVersion: "local_stored:v1"}
	if from.IsZero() {
		return out, tx.Commit(ctx)
	}
	if in.Profile == "archive_overlay" && (!from.Equal(from.Truncate(time.Hour)) || !to.Equal(to.Truncate(time.Hour)) || to.After(in.EvaluatedAt)) {
		return empty, analyticsQueryInvalid("archive_hourly_range_required")
	}
	base := sq.Select().From("telemetry_measurement").Where(sq.Eq{"well_id": keys}).Where(sq.GtOrEq{"measured_at": from}).Where(sq.Lt{"measured_at": to})
	// Cap+1 предшествует value filters и dedup. Размер всего values/quality,
	// включая скрытые каналы, проверяется до передачи больших JSON в Go.
	bounded := base.Columns("octet_length(values::text)+octet_length(quality)+octet_length(well_id)+80 AS bytes").Limit(100001)
	sql, args, e := analyticsSQL(sq.Select("count(*)", "COALESCE(sum(bytes),0)").FromSelect(bounded, "candidates"))
	if e != nil {
		return empty, e
	}
	var pointBytes int64
	e = tx.QueryRow(ctx, sql, args...).Scan(&out.CandidateCount, &pointBytes)
	out.InputBytes += pointBytes
	if e != nil {
		return empty, e
	}
	if out.CandidateCount > 100000 || out.InputBytes > 16<<20 {
		return empty, domain.NewError(domain.Invalid, "incomplete_source")
	}
	sql, args, e = analyticsSQL(base.Columns("well_id", "measured_at", "values", "quality").OrderBy("measured_at", "well_id").Limit(100001))
	if e != nil {
		return empty, e
	}
	rows, e := tx.Query(ctx, sql, args...)
	if e != nil {
		return empty, e
	}
	defer rows.Close()
	actualBytes := w.bytes
	for rows.Next() {
		var point domain.Measurement
		var raw []byte
		if e = rows.Scan(&point.WellID, &point.Timestamp, &raw, &point.Quality); e != nil {
			return empty, e
		}
		actualBytes += int64(len(raw) + len(point.WellID) + len(point.Quality) + 80)
		if actualBytes > 16<<20 {
			return empty, domain.NewError(domain.Invalid, "incomplete_source")
		}
		if e = json.Unmarshal(raw, &point.Values); e != nil || point.Values == nil {
			return empty, domain.NewError(domain.Invalid, "telemetry_units_unavailable")
		}
		source := "legacy"
		if point.WellID == keys[0] {
			source = "pulse"
		}
		out.Points = append(out.Points, domain.AnalyticsTelemetryPoint{Measurement: point, Source: source, Units: "engineering"})
	}
	if e = rows.Err(); e != nil {
		return empty, e
	}
	if e = tx.Commit(ctx); e != nil {
		return empty, e
	}
	return out, nil
}
