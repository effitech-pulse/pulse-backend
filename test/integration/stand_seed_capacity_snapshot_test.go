package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

var capacityGitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
var capacitySHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

const capacityStorageLayout = "stand-storage-ack-v2"

type capacityHandoff struct {
	StorageLayout string                  `json:"storage_layout"`
	Binding       domain.StandSeedBinding `json:"binding"`
	ReaderRole    string                  `json:"reader_role"`
	WriterRole    string                  `json:"writer_role"`
}
type capacityRelation struct {
	Heap      int64 `json:"heap_bytes"`
	Indexes   int64 `json:"all_indexes_bytes"`
	Toast     int64 `json:"toast_including_indexes_bytes"`
	Auxiliary int64 `json:"auxiliary_bytes"`
	Total     int64 `json:"total_bytes"`
}
type capacityTableStats struct {
	Relation        string     `json:"relation"`
	Live            int64      `json:"live_estimate"`
	Dead            int64      `json:"dead_estimate"`
	Updates         int64      `json:"updates"`
	HOTUpdates      int64      `json:"hot_updates"`
	LastAutoAnalyze *time.Time `json:"last_autoanalyze"`
	LastAutoVacuum  *time.Time `json:"last_autovacuum"`
}
type capacitySnapshot struct {
	ProofMS               float64              `json:"snapshot_elapsed_ms"`
	TableStats            []capacityTableStats `json:"table_stats,omitempty"`
	SourceAvailable       bool                 `json:"source_available"`
	CountsAvailable       bool                 `json:"counts_available"`
	SizesAvailable        bool                 `json:"sizes_available"`
	Payload               capacityRelation     `json:"upstream_payload"`
	ACKLedger             capacityRelation     `json:"upstream_ack_ledger"`
	LedgerRows            int64                `json:"ack_ledger_rows"`
	At                    time.Time            `json:"at"`
	SourceProfile         int                  `json:"source_profile_version"`
	SourceConfigSHA256    string               `json:"source_config_sha256"`
	Cursor                *time.Time           `json:"cursor"`
	UpstreamRows          int64                `json:"upstream_rows"`
	OperationalRows       int64                `json:"operational_rows"`
	AcknowledgedRows      int64                `json:"acknowledged_rows"`
	ProvenRows            int64                `json:"matching_owned_rows"`
	AcknowledgementSHA256 string               `json:"acknowledgement_snapshot_sha256"`
	Operational           capacityRelation     `json:"operational"`
	Upstream              capacityRelation     `json:"upstream_post_ack"`
	Holds                 capacityRelation     `json:"input_holds"`
	IndexSizes            map[string]int64     `json:"index_sizes"`
	OtherTablesTotal      int64                `json:"all_other_app_ingress_tables_total_bytes"`
}
type capacityBaseline struct {
	StorageLayout string           `json:"storage_layout"`
	BackendSHA    string           `json:"backend_sha"`
	BindingSHA256 string           `json:"binding_sha256"`
	TargetID      string           `json:"target_id"`
	Snapshot      capacitySnapshot `json:"snapshot"`
}

// Materialized bounded ingress keys are the outer side even before statistics exist.
const capacityProofPageSQL = `WITH keys AS MATERIALIZED (
 SELECT u.well_id,u.measured_at,u.values,u.quality,u.content_sha256 FROM stand_seed_ingress.live_measurement u
 WHERE u.target_id=$1 AND u.recipe_hash=$2 AND (u.measured_at,u.well_id)>($4,$5)
 ORDER BY u.measured_at,u.well_id LIMIT 512)
 SELECT k.well_id,k.measured_at,k.content_sha256,a.acknowledged_at,encode(a.acknowledged_content_sha256,'hex'),
 coalesce(m.exact AND a.acknowledged_content_sha256=decode(k.content_sha256,'hex'),false)
 FROM keys k LEFT JOIN LATERAL (
 SELECT m.source_id=$3 AND m.stand_seed_target_id=$1 AND m.stand_seed_recipe_sha256=$2 AND m.stand_seed_content_sha256=k.content_sha256 AND m.values=k.values AND m.quality='' AND k.quality='' AND m.collection_provenance IS NULL AS exact
 FROM telemetry_measurement m WHERE m.well_id='pulse:'||k.well_id::text AND m.measured_at=k.measured_at OFFSET 0) m ON true
 LEFT JOIN LATERAL (SELECT a.acknowledged_at,a.acknowledged_content_sha256 FROM stand_seed_ingress.measurement_ack a
 WHERE a.target_id=$1 AND a.well_id=k.well_id AND a.measured_at=k.measured_at OFFSET 0) a ON true
 ORDER BY k.measured_at,k.well_id`

// Missing fields are unknown in a failed snapshot, rather than fictitious zero counts/sizes.
func (s capacitySnapshot) MarshalJSON() ([]byte, error) {
	type plain capacitySnapshot
	raw, err := json.Marshal(plain(s))
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if !s.CountsAvailable {
		for _, k := range []string{"upstream_rows", "operational_rows", "acknowledged_rows", "matching_owned_rows", "ack_ledger_rows", "acknowledgement_snapshot_sha256"} {
			delete(fields, k)
		}
	}
	if !s.SizesAvailable {
		for _, k := range []string{"upstream_payload", "upstream_ack_ledger", "operational", "upstream_post_ack", "input_holds", "index_sizes", "all_other_app_ingress_tables_total_bytes"} {
			delete(fields, k)
		}
	}
	return json.Marshal(fields)
}

func capacitySnapshotRead(ctx context.Context, p *pgxpool.Pool, b domain.StandSeedBinding) (s capacitySnapshot, e error) {
	started := time.Now()
	defer func() { s.ProofMS = float64(time.Since(started)) / float64(time.Millisecond) }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := p.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return s, e
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	s.At = time.Now().UTC()
	var source domain.TelemetrySource
	var config []byte
	if e = tx.QueryRow(ctx, `SELECT config,last_measured FROM telemetry_source WHERE id=$1`, b.SourceID).Scan(&config, &s.Cursor); e != nil {
		return s, e
	}
	if e = json.Unmarshal(config, &source); e != nil {
		return s, e
	}
	s.SourceProfile = source.ProfileVersion
	if s.SourceConfigSHA256, e = domain.StandSeedSourceConfigSHA256(source); e != nil {
		return s, e
	}
	s.SourceAvailable = true
	ackHash := sha256.New()
	_, _ = fmt.Fprint(ackHash, "stand-capacity-ack-snapshot-v1\n")
	seekAt, seekWell := b.Epoch.Add(-time.Microsecond), int64(0)
	for {
		rows, err := tx.Query(ctx, capacityProofPageSQL, b.TargetID, b.RecipeSHA256, b.SourceID, seekAt, seekWell)
		if err != nil {
			return s, err
		}
		n := 0
		for rows.Next() {
			var id int64
			var at time.Time
			var content string
			var ack *time.Time
			var ackContent *string
			var exact bool
			if err = rows.Scan(&id, &at, &content, &ack, &ackContent, &exact); err != nil {
				rows.Close()
				return s, err
			}
			n++
			s.UpstreamRows++
			seekAt, seekWell = at, id
			if exact {
				s.ProvenRows++
			}
			if ack != nil && ackContent != nil {
				s.AcknowledgedRows++
				_, _ = fmt.Fprintf(ackHash, "%d|%s|%s|%s|%s\n", id, at.UTC().Format(time.RFC3339Nano), ack.UTC().Format(time.RFC3339Nano), content, *ackContent)
			}
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return s, err
		}
		if n < 512 {
			break
		}
	}
	if e = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM telemetry_measurement WHERE stand_seed_target_id=$1 AND stand_seed_recipe_sha256=$2 AND source_id=$3),(SELECT count(*) FROM stand_seed_ingress.measurement_ack WHERE target_id=$1)`, b.TargetID, b.RecipeSHA256, b.SourceID).Scan(&s.OperationalRows, &s.LedgerRows); e != nil {
		return s, e
	}
	s.AcknowledgementSHA256 = hex.EncodeToString(ackHash.Sum(nil))
	s.CountsAvailable = true
	for _, r := range []struct {
		name string
		out  *capacityRelation
	}{{"telemetry_measurement", &s.Operational}, {"stand_seed_ingress.live_measurement", &s.Payload}, {"stand_seed_ingress.measurement_ack", &s.ACKLedger}, {"stand_seed_ingress.input_hold", &s.Holds}} {
		e = tx.QueryRow(ctx, `SELECT pg_relation_size(c.oid),pg_indexes_size(c.oid),CASE WHEN c.reltoastrelid<>0 THEN pg_total_relation_size(c.reltoastrelid) ELSE 0 END,pg_total_relation_size(c.oid) FROM pg_class c WHERE c.oid=to_regclass($1)`, r.name).Scan(&r.out.Heap, &r.out.Indexes, &r.out.Toast, &r.out.Total)
		if e != nil {
			return s, e
		}
		r.out.Auxiliary = r.out.Total - r.out.Heap - r.out.Indexes - r.out.Toast
	}
	indexes, err := tx.Query(ctx, `SELECT n.nspname||'.'||c.relname,pg_relation_size(c.oid) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE i.indrelid IN ('telemetry_measurement'::regclass,'stand_seed_ingress.live_measurement'::regclass,'stand_seed_ingress.input_hold'::regclass,'stand_seed_ingress.measurement_ack'::regclass)`)
	if err != nil {
		return s, err
	}
	s.IndexSizes = map[string]int64{}
	for indexes.Next() {
		var name string
		var size int64
		if err = indexes.Scan(&name, &size); err != nil {
			indexes.Close()
			return s, err
		}
		s.IndexSizes[name] = size
	}
	indexes.Close()
	if err = indexes.Err(); err != nil {
		return s, err
	}
	e = tx.QueryRow(ctx, `SELECT coalesce(sum(pg_total_relation_size(c.oid)),0)::bigint FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname IN ('dev_stand','stand_seed_ingress') AND c.relkind IN ('r','p','m') AND c.oid NOT IN ('telemetry_measurement'::regclass,'stand_seed_ingress.live_measurement'::regclass,'stand_seed_ingress.measurement_ack'::regclass)`).Scan(&s.OtherTablesTotal)
	if e != nil {
		return s, e
	}
	s.Upstream = capacityRelation{Heap: s.Payload.Heap + s.ACKLedger.Heap, Indexes: s.Payload.Indexes + s.ACKLedger.Indexes, Toast: s.Payload.Toast + s.ACKLedger.Toast, Auxiliary: s.Payload.Auxiliary + s.ACKLedger.Auxiliary, Total: s.Payload.Total + s.ACKLedger.Total}
	stats, err := tx.Query(ctx, `SELECT schemaname||'.'||relname,n_live_tup,n_dead_tup,n_tup_upd,n_tup_hot_upd,last_autoanalyze,last_autovacuum FROM pg_stat_all_tables WHERE relid IN ('telemetry_measurement'::regclass,'stand_seed_ingress.live_measurement'::regclass,'stand_seed_ingress.measurement_ack'::regclass) ORDER BY schemaname,relname`)
	if err != nil {
		return s, err
	}
	for stats.Next() {
		var v capacityTableStats
		if err = stats.Scan(&v.Relation, &v.Live, &v.Dead, &v.Updates, &v.HOTUpdates, &v.LastAutoAnalyze, &v.LastAutoVacuum); err != nil {
			stats.Close()
			return s, err
		}
		s.TableStats = append(s.TableStats, v)
	}
	stats.Close()
	if err = stats.Err(); err != nil {
		return s, err
	}
	if e = tx.Commit(ctx); e != nil {
		return s, e
	}
	s.SizesAvailable = true
	return s, nil
}
func capacityWritePrivate(path string, value any) error {
	parent, e := os.Lstat(filepath.Dir(path))
	if e != nil || !parent.IsDir() || parent.Mode().Perm() != 0700 {
		return fmt.Errorf("private0700 output parent required")
	}
	raw, e := json.MarshalIndent(value, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return fmt.Errorf("new private output required")
	}
	_, e = f.Write(append(raw, '\n'))
	closeErr := f.Close()
	if e != nil {
		return e
	}
	return closeErr
}
func capacityReadPrivate(path string, out any) (string, error) {
	parent, parentErr := os.Lstat(filepath.Dir(path))
	if parentErr != nil || !parent.IsDir() || parent.Mode().Perm() != 0700 {
		return "", fmt.Errorf("private0700 evidence parent required")
	}
	i, e := os.Lstat(path)
	if e != nil || !i.Mode().IsRegular() || i.Mode().Perm() != 0600 {
		return "", fmt.Errorf("regular0600 private file required")
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		return "", e
	}
	if e = json.Unmarshal(raw, out); e != nil {
		return "", fmt.Errorf("invalid private JSON")
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}

// TestStandSeedNativeCapacityPrepare is an explicit, test-only fresh fixture exporter.
// It never drops schemas, replaces credentials or accesses the preserved Data fixture.
func TestStandSeedNativeCapacityPrepare(t *testing.T) {
	dir := os.Getenv("STAND_SEED_CAPACITY_HANDOFF_DIR")
	if dir == "" {
		t.Skip("explicit fresh capacity fixture export disabled")
	}
	if !capacityDSNAllowed(os.Getenv("TEST_DATABASE_URL")) || !capacityGitSHA.MatchString(os.Getenv("STAND_SEED_CAPACITY_BACKEND_SHA")) {
		t.Fatal("exact own capacity DB and fixed backend SHA required")
	}
	p, b := exportStandSeedHandoff(t, "STAND_SEED_CAPACITY_HANDOFF_DIR", "/pulse_standseed_capacity_test")
	var h capacityHandoff
	digest, e := capacityReadPrivate(filepath.Join(dir, "binding.json"), &h)
	if e != nil {
		t.Fatal(e)
	}
	snapshot, e := capacitySnapshotRead(legacyResearchFixtureContext(), p, b)
	if e != nil {
		t.Fatal("fresh capacity snapshot failed")
	}
	if snapshot.UpstreamRows != 0 || snapshot.OperationalRows != 0 || snapshot.AcknowledgedRows != 0 || snapshot.SourceProfile != b.SourceProfileVersion || snapshot.SourceConfigSHA256 != b.SourceConfigSHA256 || snapshot.Cursor == nil || !snapshot.Cursor.Equal(b.Epoch.Add(-time.Microsecond)) {
		t.Fatal("nonempty or drifted capacity baseline")
	}
	baseline := capacityBaseline{StorageLayout: capacityStorageLayout, BackendSHA: os.Getenv("STAND_SEED_CAPACITY_BACKEND_SHA"), BindingSHA256: digest, TargetID: b.TargetID, Snapshot: snapshot}
	if e = capacityWritePrivate(filepath.Join(dir, "baseline.json"), baseline); e != nil {
		t.Fatal(e)
	}
	var written capacityBaseline
	baselineDigest, e := capacityReadPrivate(filepath.Join(dir, "baseline.json"), &written)
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("capacity fixture ready binding_sha256=%s baseline_sha256=%s source_profile=%d", digest, baselineDigest, snapshot.SourceProfile)
}
