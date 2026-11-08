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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

var capacityGitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
var capacitySHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

type capacityHandoff struct {
	Binding    domain.StandSeedBinding `json:"binding"`
	ReaderRole string                  `json:"reader_role"`
	WriterRole string                  `json:"writer_role"`
}
type capacityRelation struct {
	Heap      int64 `json:"heap_bytes"`
	Indexes   int64 `json:"all_indexes_bytes"`
	Toast     int64 `json:"toast_including_indexes_bytes"`
	Auxiliary int64 `json:"auxiliary_bytes"`
	Total     int64 `json:"total_bytes"`
}
type capacitySnapshot struct {
	At                    time.Time        `json:"at"`
	SourceProfile         int              `json:"source_profile_version"`
	SourceConfigSHA256    string           `json:"source_config_sha256"`
	Cursor                *time.Time       `json:"cursor"`
	UpstreamRows          int64            `json:"upstream_rows"`
	OperationalRows       int64            `json:"operational_rows"`
	AcknowledgedRows      int64            `json:"acknowledged_rows"`
	ProvenRows            int64            `json:"matching_owned_rows"`
	AcknowledgementSHA256 string           `json:"acknowledgement_snapshot_sha256"`
	Operational           capacityRelation `json:"operational"`
	Upstream              capacityRelation `json:"upstream_post_ack"`
	Holds                 capacityRelation `json:"input_holds"`
	IndexSizes            map[string]int64 `json:"index_sizes"`
	OtherTablesTotal      int64            `json:"all_other_app_ingress_tables_total_bytes"`
}
type capacityBaseline struct {
	BackendSHA    string           `json:"backend_sha"`
	BindingSHA256 string           `json:"binding_sha256"`
	TargetID      string           `json:"target_id"`
	Snapshot      capacitySnapshot `json:"snapshot"`
}

func capacitySnapshotRead(ctx context.Context, p *pgxpool.Pool, b domain.StandSeedBinding) (s capacitySnapshot, e error) {
	s.At = time.Now().UTC()
	var source domain.TelemetrySource
	var config []byte
	e = p.QueryRow(ctx, `SELECT config,last_measured FROM telemetry_source WHERE id=$1`, b.SourceID).Scan(&config, &s.Cursor)
	if e != nil {
		return s, e
	}
	if e = json.Unmarshal(config, &source); e != nil {
		return s, e
	}
	s.SourceProfile = source.ProfileVersion
	if s.SourceConfigSHA256, e = domain.StandSeedSourceConfigSHA256(source); e != nil {
		return s, e
	}
	e = p.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM stand_seed_ingress.live_measurement WHERE target_id=$1 AND recipe_hash=$2),
 (SELECT count(*) FROM telemetry_measurement WHERE stand_seed_target_id=$1 AND stand_seed_recipe_sha256=$2 AND source_id=$3),
 (SELECT count(*) FROM stand_seed_ingress.live_measurement WHERE target_id=$1 AND recipe_hash=$2 AND acknowledged_at IS NOT NULL),
 (SELECT count(*) FROM telemetry_measurement m JOIN stand_seed_ingress.live_measurement u ON m.well_id='pulse:'||u.well_id::text AND m.measured_at=u.measured_at WHERE m.stand_seed_target_id=$1 AND m.stand_seed_recipe_sha256=$2 AND m.source_id=$3 AND u.target_id=$1 AND u.recipe_hash=$2 AND m.stand_seed_content_sha256=u.content_sha256 AND u.acknowledged_content_sha256=u.content_sha256 AND u.acknowledged_at IS NOT NULL AND m.values=u.values AND m.quality='' AND u.quality='' AND m.collection_provenance IS NULL)`, b.TargetID, b.RecipeSHA256, b.SourceID).Scan(&s.UpstreamRows, &s.OperationalRows, &s.AcknowledgedRows, &s.ProvenRows)
	if e != nil {
		return s, e
	}
	ackRows, err := p.Query(ctx, `SELECT well_id,measured_at,acknowledged_at,content_sha256,acknowledged_content_sha256 FROM stand_seed_ingress.live_measurement WHERE target_id=$1 AND recipe_hash=$2 AND acknowledged_at IS NOT NULL ORDER BY measured_at,well_id`, b.TargetID, b.RecipeSHA256)
	if err != nil {
		return s, err
	}
	ackHash := sha256.New()
	_, _ = fmt.Fprint(ackHash, "stand-capacity-ack-snapshot-v1\n")
	for ackRows.Next() {
		var id int64
		var at, ack time.Time
		var content, ackContent string
		if err = ackRows.Scan(&id, &at, &ack, &content, &ackContent); err != nil {
			ackRows.Close()
			return s, err
		}
		_, _ = fmt.Fprintf(ackHash, "%d|%s|%s|%s|%s\n", id, at.UTC().Format(time.RFC3339Nano), ack.UTC().Format(time.RFC3339Nano), content, ackContent)
	}
	ackRows.Close()
	if err = ackRows.Err(); err != nil {
		return s, err
	}
	s.AcknowledgementSHA256 = hex.EncodeToString(ackHash.Sum(nil))
	for _, r := range []struct {
		name string
		out  *capacityRelation
	}{{"telemetry_measurement", &s.Operational}, {"stand_seed_ingress.live_measurement", &s.Upstream}, {"stand_seed_ingress.input_hold", &s.Holds}} {
		e = p.QueryRow(ctx, `SELECT pg_relation_size(c.oid),pg_indexes_size(c.oid),CASE WHEN c.reltoastrelid<>0 THEN pg_total_relation_size(c.reltoastrelid) ELSE 0 END,pg_total_relation_size(c.oid) FROM pg_class c WHERE c.oid=to_regclass($1)`, r.name).Scan(&r.out.Heap, &r.out.Indexes, &r.out.Toast, &r.out.Total)
		if e != nil {
			return s, e
		}
		r.out.Auxiliary = r.out.Total - r.out.Heap - r.out.Indexes - r.out.Toast
	}
	indexes, err := p.Query(ctx, `SELECT n.nspname||'.'||c.relname,pg_relation_size(c.oid) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE i.indrelid IN ('telemetry_measurement'::regclass,'stand_seed_ingress.live_measurement'::regclass,'stand_seed_ingress.input_hold'::regclass)`)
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
	e = p.QueryRow(ctx, `SELECT coalesce(sum(pg_total_relation_size(c.oid)),0)::bigint FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname IN ('dev_stand','stand_seed_ingress') AND c.relkind IN ('r','p','m') AND c.oid NOT IN ('telemetry_measurement'::regclass,'stand_seed_ingress.live_measurement'::regclass)`).Scan(&s.OtherTablesTotal)
	return s, e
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
	baseline := capacityBaseline{BackendSHA: os.Getenv("STAND_SEED_CAPACITY_BACKEND_SHA"), BindingSHA256: digest, TargetID: b.TargetID, Snapshot: snapshot}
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
