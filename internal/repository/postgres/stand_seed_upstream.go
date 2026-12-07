package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func validateStandBinding(b domain.StandSeedBinding) error {
	if !standSeedUUID(b.TargetID) || b.DatasetVersion != "stand-seed-v1" || b.OwnedCohortVersion != "stand-seed-v1" || b.ActiveCohortVersion != "stand-fleet-v1" || len(b.Members) != 1000 || b.SourceID == "" || b.SourceProfileVersion < 2 || b.SourcePreparation.PreviousProfileVersion < 1 || !b.Epoch.Equal(b.T0.Add(-90*24*time.Hour)) || b.T0.Nanosecond() != 0 || b.T0.Second() != 0 {
		return fmt.Errorf("exact stand binding required")
	}
	for _, h := range []string{b.RecipeSHA256, b.PlanSHA256, b.OwnedCohortSHA256, b.ActiveCohortSHA256, b.SourceConfigSHA256, b.SourcePreparation.PreviousConfigSHA256} {
		if !devRecipeHash.MatchString(h) {
			return fmt.Errorf("invalid stand binding digest")
		}
	}
	ids := map[int64]bool{}
	for i, m := range b.Members {
		if m.Ordinal != i || m.WellID < 1 || ids[m.WellID] || m.UnitekID != int64(-920000-i) || m.ArmitsID != m.UnitekID {
			return fmt.Errorf("exact ordinal membership required")
		}
		ids[m.WellID] = true
	}
	return nil
}

// PublishStandSeedUpstream performs preparation, binding and receipt atomically.
// The caller must already have verified the new scheduler capability/runtime lock.
func (r *Repository) PublishStandSeedUpstream(ctx context.Context, target, reader, writer string, b domain.StandSeedBinding) error {
	if target != b.TargetID || reader != "" && reader == writer {
		return fmt.Errorf("dedicated stand target/roles required")
	}
	if e := validateStandBinding(b); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = publishStandSeedUpstreamTx(ctx, tx, target, reader, writer, b); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func publishStandSeedUpstreamTx(ctx context.Context, tx pgx.Tx, target, reader, writer string, b domain.StandSeedBinding) error {
	var e error
	var schema string
	if e = tx.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); e != nil || schema != "dev_stand" {
		return fmt.Errorf("stand publisher requires dev_stand")
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('stand-seed:'||$1::text,0))`, target); e != nil {
		return e
	}
	var valid bool
	if e = tx.QueryRow(ctx, `SELECT fingerprint=$2 AND (plan->'config'->>'t0')::timestamptz=$3 AND (SELECT count(*)=1 FROM stand_seed_manifest) FROM stand_seed_manifest WHERE target_id=$1 FOR SHARE`, target, b.PlanSHA256, b.T0).Scan(&valid); e != nil || !valid {
		return fmt.Errorf("immutable stand plan mismatch")
	}
	owned, wells, e := readFundTx(ctx, tx, b.OwnedCohortVersion, true)
	if e != nil {
		return e
	}
	active, all, e := readFundTx(ctx, tx, b.ActiveCohortVersion, true)
	if e != nil {
		return e
	}
	if owned.ExpectedCount != 1000 || active.ExpectedCount != 1100 || owned.ManifestSHA256 != b.OwnedCohortSHA256 || active.ManifestSHA256 != b.ActiveCohortSHA256 {
		return fmt.Errorf("stand captured fund mismatch")
	}
	actual := map[int64]domain.Well{}
	aggregate := map[int64]bool{}
	for _, w := range wells {
		actual[w.ID] = w
	}
	for _, w := range all {
		aggregate[w.ID] = true
	}
	for _, m := range b.Members {
		w, ok := actual[m.WellID]
		if !ok || !aggregate[m.WellID] || w.UnitekID == nil || w.ArmitsID == nil || *w.UnitekID != m.UnitekID || *w.ArmitsID != m.ArmitsID {
			return fmt.Errorf("stand current membership mismatch")
		}
	}
	if e = tx.QueryRow(ctx, `SELECT count(*)=1000 FROM stand_seed_object o JOIN stand_seed_operation p USING(target_id,operation_key) WHERE o.target_id=$1 AND o.kind='well' AND p.state='completed' AND o.object_id=ANY($2::bigint[])`, target, standMemberIDs(b.Members)).Scan(&valid); e != nil || !valid {
		return fmt.Errorf("stand journal catalog ownership required")
	}
	raw, e := json.Marshal(b)
	if e != nil {
		return e
	}
	var oldRaw []byte
	e = tx.QueryRow(ctx, `SELECT binding FROM stand_seed_upstream_binding WHERE target_id=$1 FOR UPDATE`, target).Scan(&oldRaw)
	replay := e == nil
	if e != nil && e != pgx.ErrNoRows {
		return e
	}
	if replay {
		var prior domain.StandSeedBinding
		if json.Unmarshal(oldRaw, &prior) != nil || !reflect.DeepEqual(prior, b) {
			return standSeedConflict()
		}
	}
	var config []byte
	var measured, received *time.Time
	var busy, archived bool
	var diagnostic string
	if e = tx.QueryRow(ctx, `SELECT config,last_measured,last_received,lease_until>=clock_timestamp() OR EXISTS(SELECT 1 FROM collection_job_source_hold WHERE source_id=telemetry_source.id),archived_at IS NOT NULL,error FROM telemetry_source WHERE id=$1 FOR UPDATE`, b.SourceID).Scan(&config, &measured, &received, &busy, &archived, &diagnostic); e != nil {
		return e
	}
	var source domain.TelemetrySource
	if e = json.Unmarshal(config, &source); e != nil {
		return e
	}
	if e = domain.ValidateStandSeedSource(source); e != nil {
		return e
	}
	hash, e := domain.StandSeedSourceConfigSHA256(source)
	if e != nil {
		return e
	}
	if archived || diagnostic != "" || source.ID != b.SourceID {
		return fmt.Errorf("stand source drift")
	}
	request := domain.StandSeedRequest{RequestID: uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("stand-upstream:"), raw...)).String(), ExpectedRevision: int64(b.SourcePreparation.PreviousProfileVersion), Body: raw}
	commitment, e := domain.StandSeedRequestCommitment(request)
	if e != nil {
		return e
	}
	operation := domain.StandSeedOperation{TargetID: target, Key: "upstream:stand-seed-v1", Request: request, Commitment: commitment}
	receipt := domain.StandSeedReceipt{ReceiptID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("stand-upstream-receipt:"+commitment)).String(), Payload: raw}
	receiptRaw, e := json.Marshal(receipt)
	if e != nil {
		return e
	}
	if replay {
		if e = tx.QueryRow(ctx, `SELECT (SELECT count(*)=1 AND bool_and(recipe_hash=$2 AND cohort_hash=$3 AND plan_hash=$4 AND epoch=$5 AND seed_cutoff=$6 AND committed_until>=$5::timestamptz-interval '1 microsecond') FROM stand_seed_ingress.live_state WHERE target_id=$1) AND (SELECT count(*)=1000 AND bool_and(m.ordinal=(j.value->>'ordinal')::int AND m.unitek_id=(j.value->>'unitek_id')::bigint AND m.armits_id=(j.value->>'armits_id')::bigint) FROM stand_seed_ingress.member m JOIN jsonb_array_elements($7::jsonb->'members') j(value) ON m.well_id=(j.value->>'well_id')::bigint WHERE m.target_id=$1)`, target, b.RecipeSHA256, b.OwnedCohortSHA256, b.PlanSHA256, b.Epoch, b.T0, raw).Scan(&valid); e != nil || !valid {
			return fmt.Errorf("published stand ingress drift")
		}
		if source.Status != "running" || source.ProfileVersion != b.SourceProfileVersion || hash != b.SourceConfigSHA256 || measured == nil || measured.Before(b.Epoch.Add(-time.Microsecond)) {
			return fmt.Errorf("prepared stand source drift")
		}
		var same bool
		if e = tx.QueryRow(ctx, `SELECT source_config=$2::jsonb AND publication_receipt=$3::jsonb FROM stand_seed_upstream_binding WHERE target_id=$1`, target, config, receiptRaw).Scan(&same); e != nil || !same {
			return standSeedConflict()
		}
		if e = completeStandSeedOperationTx(ctx, tx, operation, receipt); e != nil {
			return e
		}
	} else {
		if busy || measured != nil || received != nil || source.Status != "paused" || source.ProfileVersion != b.SourcePreparation.PreviousProfileVersion || hash != b.SourcePreparation.PreviousConfigSHA256 {
			return fmt.Errorf("paused idle exact previous source required")
		}
		if e = tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM telemetry_measurement WHERE source_id=$1) AND NOT EXISTS(SELECT 1 FROM telemetry_collection_log WHERE source_id=$1 AND accepted>0) AND NOT EXISTS(SELECT 1 FROM stand_seed_upstream_binding)`, b.SourceID).Scan(&valid); e != nil || !valid {
			return fmt.Errorf("empty exclusive stand source required")
		}
		preview, e := domain.PreviewStandSeedSource(source)
		if e != nil {
			return e
		}
		if preview.After.ProfileVersion != b.SourceProfileVersion || preview.ConfigSHA256 != b.SourceConfigSHA256 {
			return fmt.Errorf("post preparation tuple mismatch")
		}
		config, e = json.Marshal(preview.After)
		if e != nil {
			return e
		}
		// Same profile-history/generation invalidation as ordinary source mutation, within this tx.
		if _, e = tx.Exec(ctx, `UPDATE telemetry_source SET config=$2,error='',last_measured=$3,next_poll=clock_timestamp(),writer_generation=writer_generation+1,writer_token_sha256=NULL,writer_profile_version=NULL,writer_execution_actor=NULL,writer_authorization=NULL,lease_until='-infinity' WHERE id=$1`, b.SourceID, config, b.Epoch.Add(-time.Microsecond)); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, `INSERT INTO telemetry_source_profile(source_id,version,config)VALUES($1,$2,$3)`, b.SourceID, b.SourceProfileVersion, config); e != nil {
			return e
		}
		requestRaw, _ := json.Marshal(request)
		if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_operation(target_id,operation_key,request_id,commitment,request)VALUES($1,$2,$3,$4,$5)`, target, operation.Key, request.RequestID, commitment, requestRaw); e != nil {
			return e
		}
		if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_upstream_binding(target_id,source_id,binding,source_config,publication_receipt)VALUES($1,$2,$3,$4,$5)`, target, b.SourceID, raw, config, receiptRaw); e != nil {
			return e
		}
		for _, m := range b.Members {
			if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_ingress.member(target_id,ordinal,well_id,unitek_id,armits_id)VALUES($1,$2,$3,$4,$5)`, target, m.Ordinal, m.WellID, m.UnitekID, m.ArmitsID); e != nil {
				return e
			}
		}
		if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_ingress.live_state(target_id,recipe_hash,cohort_hash,plan_hash,epoch,seed_cutoff,committed_until)VALUES($1,$2,$3,$4,$5,$6,$5::timestamptz-interval '1 microsecond')`, target, b.RecipeSHA256, b.OwnedCohortSHA256, b.PlanSHA256, b.Epoch, b.T0); e != nil {
			return e
		}
		if e = completeStandSeedOperationTx(ctx, tx, operation, receipt); e != nil {
			return e
		}
	}
	if e = publishStandViewsTx(ctx, tx, b, reader, writer); e != nil {
		return e
	}
	// Dev revokes PUBLIC CONNECT. The validated dedicated roles need an explicit
	// grant on this actual database, including exact original-receipt replay.
	var database string
	if e = tx.QueryRow(ctx, `SELECT current_database()`).Scan(&database); e != nil {
		return e
	}
	for _, role := range []string{reader, writer} {
		if role == "" {
			continue
		}
		if _, e = tx.Exec(ctx, `GRANT CONNECT ON DATABASE `+pgx.Identifier{database}.Sanitize()+` TO `+pgx.Identifier{role}.Sanitize()); e != nil {
			return e
		}
	}
	return nil
}
func standMemberIDs(m []domain.StandSeedUpstreamMember) []int64 {
	ids := make([]int64, len(m))
	for i, v := range m {
		ids[i] = v.WellID
	}
	return ids
}
