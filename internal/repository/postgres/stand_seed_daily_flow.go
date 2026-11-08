package postgres

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// CaptureStandSeedDailyFlow фиксирует exact bounded Data export в existing seed
// journal. Это seed-owned read source, не обход passport/work/operating services.
func (r *Repository) CaptureStandSeedDailyFlow(ctx context.Context, op domain.StandSeedOperation, c service.StandSeedDailyCapture) (domain.StandSeedReceipt, error) {
	var out domain.StandSeedReceipt
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "telemetry.read"); e != nil {
		return out, e
	}
	p, e := standSeedPlanTx(ctx, tx, op.TargetID)
	if e != nil {
		return out, e
	}
	if e = service.ValidateStandSeedDailyCapture(p, c); e != nil {
		return out, e
	}
	if c.TargetID != op.TargetID || op.Key != "daily-capture/"+c.Number {
		return out, standSeedConflict()
	}
	var requested service.StandSeedDailyCapture
	if e = json.Unmarshal(op.Request.Body, &requested); e != nil || !reflect.DeepEqual(requested, c) {
		return out, standSeedConflict()
	}
	w, e := standSeedObjectTx(ctx, tx, c.TargetID, "well", c.Number)
	if e != nil {
		return out, e
	}
	if w.ObjectID != c.WellID {
		return out, standSeedConflict()
	}
	saved, e := loadStandSeedOperationTx(ctx, tx, op.TargetID, op.Key)
	if e != nil {
		return out, e
	}
	if e = checkStandSeedOperation(saved, op); e != nil {
		return out, e
	}
	if saved.State == "completed" {
		return *saved.Receipt, tx.Commit(ctx)
	}
	raw, e := json.Marshal(c)
	if e != nil {
		return out, e
	}
	hash, e := standSeedHash(c)
	if e != nil {
		return out, e
	}
	out = domain.StandSeedReceipt{ReceiptID: op.Request.RequestID, Payload: raw, Objects: []domain.StandSeedObject{{Kind: "daily_flow", Key: c.Number, ObjectID: c.WellID, OriginalSHA256: hash, OriginalRevision: 1}}}
	if e = completeStandSeedOperationTx(ctx, tx, op, out); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// ReadStandSeedDailyFlow читает один immutable source snapshot. BIRO может
// вызвать ReadStandSeedDailyFlowTx в своём app REPEATABLE READ snapshot.
func (r *Repository) ReadStandSeedDailyFlow(ctx context.Context, target string, well int64, recipe string) (service.StandSeedDailyCapture, error) {
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return service.StandSeedDailyCapture{}, e
	}
	defer tx.Rollback(ctx)
	out, e := ReadStandSeedDailyFlowTx(ctx, tx, target, well, recipe)
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func ReadStandSeedDailyFlowTx(ctx context.Context, tx pgx.Tx, target string, well int64, recipe string) (service.StandSeedDailyCapture, error) {
	var out service.StandSeedDailyCapture
	var raw, planRaw []byte
	var sha, number string
	e := tx.QueryRow(ctx, `SELECT o.receipt->'payload',s.original_sha256,w.object_key,m.plan
 FROM stand_seed_object s
 JOIN stand_seed_operation o ON o.target_id=s.target_id AND o.operation_key=s.operation_key AND o.state='completed'
 JOIN stand_seed_object w ON w.target_id=s.target_id AND w.kind='well' AND w.object_key=s.object_key AND w.object_id=s.object_id
 JOIN stand_seed_manifest m ON m.target_id=s.target_id
 WHERE s.target_id=$1 AND s.kind='daily_flow' AND s.object_id=$2 AND o.operation_key='daily-capture/'||s.object_key`, target, well).Scan(&raw, &sha, &number, &planRaw)
	if e != nil {
		return out, e
	}
	if e = json.Unmarshal(raw, &out); e != nil {
		return out, e
	}
	var p domain.StandSeedPlan
	if e = json.Unmarshal(planRaw, &p); e != nil {
		return out, e
	}
	if out.TargetID != target || out.WellID != well || out.RecipeSHA256 != recipe || out.Number != number {
		return out, standSeedConflict()
	}
	hash, e := standSeedHash(out)
	if e != nil || hash != sha {
		return out, standSeedConflict()
	}
	if e = service.ValidateStandSeedDailyCapture(p, out); e != nil {
		return out, e
	}
	return out, nil
}

// StandSeedDailyFlowProfile captures aggregate binding and all source capsule
// identities in one read-only app snapshot; no Data HTTP is consulted here.
func (r *Repository) StandSeedDailyFlowProfile(ctx context.Context, target, recipe string, retained domain.DailyFlowProfile) (domain.DailyFlowProfile, error) {
	var profile domain.DailyFlowProfile
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return profile, e
	}
	defer tx.Rollback(ctx)
	var planRaw []byte
	var aggregate, source string
	e = tx.QueryRow(ctx, `SELECT m.plan,b.active_sha256,b.source_sha256 FROM stand_seed_manifest m JOIN stand_seed_source_binding b ON b.target_id=m.target_id WHERE m.target_id=$1 AND b.active_version='stand-fleet-v1' AND b.source_version='dev100-v1'`, target).Scan(&planRaw, &aggregate, &source)
	if e != nil {
		return profile, e
	}
	if retained.CohortVersion != "dev100-v1" || retained.CohortManifestSHA256 != source || len(retained.Members) != 100 || retained.ManifestSHA256 == "" || retained.DatasetSHA256 == "" {
		return profile, standSeedConflict()
	}
	var p domain.StandSeedPlan
	if e = json.Unmarshal(planRaw, &p); e != nil {
		return profile, e
	}
	canonical, e := service.PlanStandSeed(p.Config)
	if e != nil || !reflect.DeepEqual(canonical, p) {
		return profile, standSeedConflict()
	}
	var n int
	if e = tx.QueryRow(ctx, `SELECT expected_count FROM app_cohort WHERE version='stand-fleet-v1' AND manifest_sha256=$1`, aggregate).Scan(&n); e != nil || n != 1100 {
		return profile, standSeedConflict()
	}
	members, e := list[struct {
		WellID   int64 `json:"well_id"`
		UnitekID int64 `json:"unitek_id"`
		ArmitsID int64 `json:"armits_id"`
	}](ctx, tx, sqlBuilder.Select("m.well_id", "m.unitek_id", "m.armits_id").From("app_cohort_member m").Join("well w ON w.id=m.well_id AND w.unitek_id=m.unitek_id AND w.armits_id=m.armits_id").Where(sq.Eq{"m.version": "stand-fleet-v1"}).OrderBy("m.well_id"))
	if e != nil {
		return profile, e
	}
	if len(members) != 1100 {
		return profile, standSeedConflict()
	}
	old := map[int64]domain.DailyFlowMember{}
	for _, v := range retained.Members {
		old[v.WellID] = v
	}
	loc := time.FixedZone("Europe/Moscow", 3*3600)
	t := p.Config.T0.In(loc)
	end := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -1)
	profile = domain.DailyFlowProfile{DatasetVersion: "stand-seed-daily-v1", RecipeVersion: p.Config.PhysicalRecipe, Seed: strconv.FormatInt(p.Config.Seed, 10), Canonicalization: "daily-flow-canonical-v1", CohortVersion: "stand-fleet-v1", CohortManifestSHA256: aggregate, StartDate: end.AddDate(0, 0, -89).Format(time.DateOnly), EndDate: end.Format(time.DateOnly)}
	hashes := []string{target, p.Fingerprint, recipe, retained.ManifestSHA256, retained.DatasetSHA256}
	kept := 0
	for _, member := range members {
		if oldMember, ok := old[member.WellID]; ok {
			if oldMember.UnitekID != member.UnitekID || oldMember.ArmitsID != member.ArmitsID {
				return profile, standSeedConflict()
			}
			// Retained membership must belong to the captured old100 source, not just
			// appear in a caller supplied provider profile.
			var bound bool
			if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_cohort_member WHERE version='dev100-v1' AND well_id=$1 AND unitek_id=$2 AND armits_id=$3)`, member.WellID, member.UnitekID, member.ArmitsID).Scan(&bound); e != nil || !bound {
				return profile, standSeedConflict()
			}
			profile.Members = append(profile.Members, oldMember)
			kept++
			continue
		}
		capture, e := ReadStandSeedDailyFlowTx(ctx, tx, target, member.WellID, recipe)
		if e != nil {
			return profile, e
		}
		ordinal := int(-920000 - member.UnitekID)
		if ordinal < 0 || ordinal >= 1000 || member.ArmitsID != member.UnitekID || p.Members[ordinal].Number != capture.Number {
			return profile, standSeedConflict()
		}
		profile.Members = append(profile.Members, domain.DailyFlowMember{WellID: member.WellID, UnitekID: member.UnitekID, ArmitsID: member.ArmitsID, Ordinal: ordinal, ScenarioCode: "stand_synthetic"})
		hash, e := standSeedHash(capture)
		if e != nil {
			return profile, e
		}
		hashes = append(hashes, hash)
	}
	if kept != 100 || len(hashes) != 1005 {
		return profile, standSeedConflict()
	}
	profile.ManifestSHA256, e = standSeedHash(profile)
	if e != nil {
		return profile, e
	}
	profile.DatasetSHA256, e = standSeedHash(hashes)
	if e != nil {
		return profile, e
	}
	return profile, tx.Commit(ctx)
}
