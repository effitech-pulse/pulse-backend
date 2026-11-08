package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// The six-GiB limit covers the complete logical upstream copy, including its ACK ledger.
func standUpstreamBudgetFits(payload, ack, reserve int64) bool {
	const capBytes = int64(6 * (1 << 30))
	return payload >= 0 && ack >= 0 && reserve >= 0 && payload <= capBytes && ack <= capBytes-payload && reserve <= capBytes-payload-ack
}

type standTelemetryRow struct {
	WellID int64               `json:"well_id"`
	At     time.Time           `json:"measured_at"`
	Values map[string]*float64 `json:"values"`
	SHA256 string              `json:"sha256"`
	Pulse  string              `json:"-"`
}

func standUpstreamBindingTx(ctx context.Context, tx pgx.Tx, source string) (*domain.StandSeedBinding, error) {
	var raw []byte
	var exact bool
	e := tx.QueryRow(ctx, `SELECT u.binding,s.config=u.source_config AND s.archived_at IS NULL AND s.config->>'status'='running' FROM stand_seed_upstream_binding u JOIN telemetry_source s ON s.id=u.source_id WHERE u.source_id=$1`, source).Scan(&raw, &exact)
	if e == pgx.ErrNoRows {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if !exact {
		return nil, fmt.Errorf("stand source drift")
	}
	var b domain.StandSeedBinding
	if e = json.Unmarshal(raw, &b); e != nil {
		return nil, e
	}
	if e = validateStandBinding(b); e != nil {
		return nil, e
	}
	var cursorValid bool
	if e = tx.QueryRow(ctx, `WITH members AS MATERIALIZED(SELECT * FROM stand_seed_ingress.member WHERE target_id=$1 FOR SHARE) SELECT t.last_measured IS NOT NULL AND t.last_measured>=s.epoch-interval '1 microsecond' AND t.last_measured<=s.committed_until AND (SELECT count(*)=1000 AND bool_and(m.ordinal=(j.value->>'ordinal')::int AND m.unitek_id=(j.value->>'unitek_id')::bigint AND m.armits_id=(j.value->>'armits_id')::bigint) FROM members m JOIN jsonb_array_elements($4::jsonb->'members')j(value) ON m.well_id=(j.value->>'well_id')::bigint) FROM telemetry_source t JOIN stand_seed_ingress.live_state s ON s.target_id=$1 AND s.recipe_hash=$3 WHERE t.id=$2`, b.TargetID, b.SourceID, b.RecipeSHA256, raw).Scan(&cursorValid); e != nil {
		return nil, e
	}
	if !cursorValid {
		return nil, fmt.Errorf("stand source cursor or member drift")
	}
	for _, f := range []struct {
		version, hash string
		count         int
	}{{b.OwnedCohortVersion, b.OwnedCohortSHA256, 1000}, {b.ActiveCohortVersion, b.ActiveCohortSHA256, 1100}} {
		c, _, e := readFundTx(ctx, tx, f.version, true)
		if e != nil {
			return nil, e
		}
		if c.ManifestSHA256 != f.hash || c.ExpectedCount != f.count {
			return nil, fmt.Errorf("stand current fund drift")
		}
	}
	return &b, nil
}

// insertStandTelemetryRows derives attribution only from the persisted registered source.
// All equality checks, operational inserts and upstream acknowledgements share the commit tx.
func insertStandTelemetryRows(ctx context.Context, tx pgx.Tx, w domain.TelemetryWrite, b domain.StandSeedBinding) (int, int, error) {
	if len(w.Points) > 10000 {
		return 0, 0, fmt.Errorf("stand batch exceeds Connector limit")
	}
	if w.SourceID != b.SourceID || w.ProfileVersion != b.SourceProfileVersion || !w.Release || w.Lease == nil {
		return 0, 0, fmt.Errorf("registered stand source requires current collection lease")
	}
	var published, now time.Time
	if e := tx.QueryRow(ctx, `SELECT committed_until,clock_timestamp() FROM stand_seed_ingress.live_state WHERE target_id=$1 AND recipe_hash=$2 AND cohort_hash=$3 AND plan_hash=$4 AND epoch=$5 AND seed_cutoff=$6`, b.TargetID, b.RecipeSHA256, b.OwnedCohortSHA256, b.PlanSHA256, b.Epoch, b.T0).Scan(&published, &now); e != nil {
		return 0, 0, e
	}
	members := make(map[int64]bool, 1000)
	for _, m := range b.Members {
		members[m.WellID] = true
	}
	rows := make([]standTelemetryRow, 0, len(w.Points))
	seen := map[legacyTelemetryKey]string{}
	for _, p := range w.Points {
		id, e := strconv.ParseInt(strings.TrimPrefix(p.WellID, "pulse:"), 10, 64)
		if e != nil || p.WellID != "pulse:"+strconv.FormatInt(id, 10) || !members[id] || p.Timestamp.Before(b.Epoch) || p.Timestamp.After(published) || p.Timestamp.After(now) {
			return 0, 0, fmt.Errorf("stand point outside exact published membership")
		}
		clean, e := domain.CleanStandSeedValues(p.Values, p.Quality)
		if e != nil {
			return 0, 0, e
		}
		hash, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, id, p.Timestamp, clean, p.Quality)
		if e != nil {
			return 0, 0, e
		}
		key := legacyKey(p)
		if prior, ok := seen[key]; ok {
			if prior != hash {
				return 0, 0, standSeedConflict()
			}
			continue
		}
		seen[key] = hash
		rows = append(rows, standTelemetryRow{WellID: id, At: p.Timestamp, Values: clean, SHA256: hash, Pulse: p.WellID})
	}
	// A single cursor may advance only over every currently eligible published key.
	// This checks actual upstream rows, preserving communication gaps and inactive members.
	if len(rows) > 0 {
		latest := rows[0].At
		for _, p := range rows {
			if p.At.After(latest) {
				latest = p.At
			}
		}
		raw, e := json.Marshal(rows)
		if e != nil {
			return 0, 0, e
		}
		var missing bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stand_seed_ingress.live_measurement u JOIN well w ON w.id=u.well_id JOIN stand_seed_ingress.member m ON m.target_id=u.target_id AND m.well_id=u.well_id WHERE u.target_id=$1 AND u.recipe_hash=$2 AND u.measured_at>(SELECT last_measured FROM telemetry_source WHERE id=$3) AND u.measured_at<=$4 AND w.active AND w.archived_at IS NULL AND w.unitek_id=m.unitek_id AND w.armits_id=m.armits_id AND NOT EXISTS(SELECT 1 FROM jsonb_to_recordset($5::jsonb) p(well_id bigint,measured_at timestamptz) WHERE p.well_id=u.well_id AND p.measured_at=u.measured_at))`, b.TargetID, b.RecipeSHA256, w.SourceID, latest, raw).Scan(&missing); e != nil {
			return 0, 0, e
		}
		if missing {
			return 0, 0, fmt.Errorf("incomplete registered stand page")
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Pulse != rows[j].Pulse {
			return rows[i].Pulse < rows[j].Pulse
		}
		return rows[i].At.Before(rows[j].At)
	})
	var payloadBytes, ackBytes int64
	if e := tx.QueryRow(ctx, `SELECT pg_total_relation_size('stand_seed_ingress.live_measurement'::regclass),pg_total_relation_size('stand_seed_ingress.measurement_ack'::regclass)`).Scan(&payloadBytes, &ackBytes); e != nil {
		return 0, 0, e
	}
	// The no-stat prototype allocates under180B/ACK;512B/key plus4MiB is conservative.
	// Post-write actual allocation is checked again; rollback never counts as reclaimed space.
	if !standUpstreamBudgetFits(payloadBytes, ackBytes, int64(len(rows))*512+4*1024*1024) {
		return 0, 0, fmt.Errorf("stand upstream capacity exceeded")
	}

	inserted := 0
	for start := 0; start < len(rows); start += 512 {
		chunk := rows[start:min(start+512, len(rows))]
		raw, e := json.Marshal(chunk)
		if e != nil {
			return 0, 0, e
		}
		// Lock exact upstream keys before equality/ack; monotonic state needs no competing lock.
		upstream, e := tx.Query(ctx, `SELECT u.well_id,u.measured_at,u.values=p.values AND u.quality='' AND u.content_sha256=p.sha256 FROM stand_seed_ingress.live_measurement u JOIN jsonb_to_recordset($3::jsonb) p(well_id bigint,measured_at timestamptz,values jsonb,sha256 text) ON p.well_id=u.well_id AND p.measured_at=u.measured_at WHERE u.target_id=$1 AND u.recipe_hash=$2 ORDER BY u.well_id,u.measured_at FOR UPDATE OF u`, b.TargetID, b.RecipeSHA256, raw)
		if e != nil {
			return 0, 0, e
		}
		n := 0
		for upstream.Next() {
			var id int64
			var at time.Time
			var same bool
			if e = upstream.Scan(&id, &at, &same); e != nil {
				upstream.Close()
				return 0, 0, e
			}
			if !same {
				upstream.Close()
				return 0, 0, standSeedConflict()
			}
			n++
		}
		upstream.Close()
		if e = upstream.Err(); e != nil {
			return 0, 0, e
		}
		if n != len(chunk) {
			return 0, 0, fmt.Errorf("exact stand upstream row missing")
		}
		// The existing bounded 512-row INSERT discipline is preserved.
		q := sqlBuilder.Insert("telemetry_measurement").Columns("well_id", "measured_at", "values", "quality", "source_id", "stand_seed_target_id", "stand_seed_recipe_sha256", "stand_seed_content_sha256")
		for _, p := range chunk {
			values, e := json.Marshal(p.Values)
			if e != nil {
				return 0, 0, e
			}
			q = q.Values(p.Pulse, p.At, values, "", w.SourceID, b.TargetID, b.RecipeSHA256, p.SHA256)
		}
		tag, e := execute(ctx, tx, q.Suffix("ON CONFLICT (well_id,measured_at) DO NOTHING"))
		if e != nil {
			return 0, 0, e
		}
		inserted += int(tag.RowsAffected())
		var matches int
		if e = tx.QueryRow(ctx, `SELECT count(*) FROM telemetry_measurement m JOIN jsonb_to_recordset($4::jsonb) p(well_id bigint,measured_at timestamptz,values jsonb,sha256 text) ON m.well_id='pulse:'||p.well_id::text AND m.measured_at=p.measured_at WHERE m.source_id=$1 AND m.stand_seed_target_id=$2 AND m.stand_seed_recipe_sha256=$3 AND m.stand_seed_content_sha256=p.sha256 AND m.values=p.values AND m.quality='' AND m.collection_provenance IS NULL`, w.SourceID, b.TargetID, b.RecipeSHA256, raw).Scan(&matches); e != nil {
			return 0, 0, e
		}
		if matches != len(chunk) {
			return 0, 0, standSeedConflict()
		}
		// The narrow immutable ledger records first acceptance without rewriting payload.
		if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_ingress.measurement_ack(target_id,well_id,measured_at,acknowledged_content_sha256) SELECT $1,p.well_id,p.measured_at,decode(p.sha256,'hex') FROM jsonb_to_recordset($2::jsonb) p(well_id bigint,measured_at timestamptz,sha256 text) ON CONFLICT DO NOTHING`, b.TargetID, raw); e != nil {
			return 0, 0, e
		}
		// ON CONFLICT is not proof: every locked key must have its exact original ACK.
		if e = tx.QueryRow(ctx, `SELECT count(*) FROM stand_seed_ingress.measurement_ack a JOIN jsonb_to_recordset($2::jsonb) p(well_id bigint,measured_at timestamptz,sha256 text) ON a.well_id=p.well_id AND a.measured_at=p.measured_at WHERE a.target_id=$1 AND a.acknowledged_content_sha256=decode(p.sha256,'hex')`, b.TargetID, raw).Scan(&matches); e != nil {
			return 0, 0, e
		}
		if matches != len(chunk) {
			return 0, 0, standSeedConflict()
		}
	}
	var withinCap bool
	if e := tx.QueryRow(ctx, `SELECT (SELECT count(*)<=6000000 FROM telemetry_measurement WHERE stand_seed_target_id=$1) AND (SELECT count(*)<=6000000 FROM stand_seed_ingress.live_measurement WHERE target_id=$1) AND pg_total_relation_size('telemetry_measurement'::regclass)<=6442450944,pg_total_relation_size('stand_seed_ingress.live_measurement'::regclass),pg_total_relation_size('stand_seed_ingress.measurement_ack'::regclass)`, b.TargetID).Scan(&withinCap, &payloadBytes, &ackBytes); e != nil {
		return 0, 0, e
	}
	if !withinCap || !standUpstreamBudgetFits(payloadBytes, ackBytes, 0) {
		return 0, 0, fmt.Errorf("stand operational capacity exceeded")
	}
	return inserted, len(w.Points) - inserted, nil
}
