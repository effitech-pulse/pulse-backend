package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// StandSeedCredential содержит только новый credential; вызывающий не выводит его в журнал.
type StandSeedCredential struct {
	Role     string
	Password string
}

func standUpstreamOperatorTx(ctx context.Context, tx pgx.Tx) error {
	if !domain.RBACEnforced(ctx) || domain.ExecutionActor(ctx) != domain.ExecutionAccount {
		return domain.NewError(domain.Forbidden, "personal_stand_operator_required")
	}
	kind, saved, e := beginExecutionTx(ctx, tx, "integrations.update", domain.ExecutionSystemCollect)
	if e != nil {
		return e
	}
	a, e := executionAuthorityTx(ctx, tx, kind, saved, "integrations.update", domain.ExecutionSystemCollect)
	if e != nil {
		return e
	}
	if !a.FullApplicationScope() {
		return domain.NewError(domain.Forbidden, "full_application_scope_required")
	}
	for _, permission := range domain.PermissionCatalog() {
		if e = a.Require(permission.Key); e != nil {
			return e
		}
	}
	digest := domain.CurrentUASessionDigest(ctx)
	if !standLowerHex(digest, 64) {
		return domain.NewError(domain.Unauthorized, "personal_stand_session_required")
	}
	var savedDigest string
	e = tx.QueryRow(ctx, `SELECT token_hash FROM auth_session WHERE token_hash=$1 AND user_id=$2 AND authz_epoch=$3 AND expires_at>clock_timestamp() FOR SHARE`, digest, a.AccountID, a.Epoch).Scan(&savedDigest)
	if e == pgx.ErrNoRows {
		return domain.NewError(domain.Unauthorized, "personal_stand_session_required")
	}
	return e
}

// PrepareStandSeedUpstream получает identity из current captured funds и completed catalog journal.
// Новый source проходит обычный MutateSource; persisted preparation делает retry отличимым от чужого source.
// Caller выполняет этот bounded adapter только под свежим runtime lock/operator maintenance gate.
func (r *Repository) PrepareStandSeedUpstream(ctx context.Context, target string, plan domain.StandSeedPlan, recipe string) (domain.StandSeedBinding, error) {
	var b domain.StandSeedBinding
	canonical, e := service.PlanStandSeed(plan.Config)
	if e != nil || !reflect.DeepEqual(canonical, plan) || !standSeedUUID(target) || !devRecipeHash.MatchString(recipe) {
		return b, fmt.Errorf("exact stand plan/target/recipe required")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return b, e
	}
	defer tx.Rollback(ctx)
	if e = standUpstreamOperatorTx(ctx, tx); e != nil {
		return b, e
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('stand-seed:'||$1::text,0))`, target); e != nil {
		return b, e
	}
	var exact bool
	if e = tx.QueryRow(ctx, `SELECT current_schema()='dev_stand' AND fingerprint=$2 AND plan=$3::jsonb FROM stand_seed_manifest WHERE target_id=$1 FOR SHARE`, target, plan.Fingerprint, mustStandJSON(plan)).Scan(&exact); e != nil || !exact {
		return b, fmt.Errorf("registered exact stand plan required")
	}
	var published []byte
	e = tx.QueryRow(ctx, `SELECT binding FROM stand_seed_upstream_binding WHERE target_id=$1`, target).Scan(&published)
	if e == nil {
		if e = json.Unmarshal(published, &b); e != nil {
			return b, e
		}
		if b.PlanSHA256 != plan.Fingerprint || b.RecipeSHA256 != recipe {
			return b, standSeedConflict()
		}
		current, err := standUpstreamBindingTx(ctx, tx, b.SourceID)
		if err != nil {
			return b, err
		}
		if current == nil || !reflect.DeepEqual(*current, b) {
			return b, standSeedConflict()
		}
		return b, tx.Commit(ctx)
	}
	if e != pgx.ErrNoRows {
		return b, e
	}
	newFund, wells, e := readFundTx(ctx, tx, "stand-seed-v1", true)
	if e != nil {
		return b, e
	}
	fleet, all, e := readFundTx(ctx, tx, "stand-fleet-v1", true)
	if e != nil {
		return b, e
	}
	if newFund.ExpectedCount != 1000 || fleet.ExpectedCount != 1100 || len(all) != 1100 {
		return b, fmt.Errorf("current1000/1100funds required")
	}
	journal := map[string]int64{}
	rows, e := tx.Query(ctx, `SELECT o.object_key,o.object_id FROM stand_seed_object o JOIN stand_seed_operation p USING(target_id,operation_key) WHERE o.target_id=$1 AND o.kind='well' AND p.state='completed' ORDER BY o.object_key FOR SHARE OF o,p`, target)
	if e != nil {
		return b, e
	}
	for rows.Next() {
		var key string
		var id int64
		if e = rows.Scan(&key, &id); e != nil {
			rows.Close()
			return b, e
		}
		journal[key] = id
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return b, e
	}
	members, e := standUpstreamMembers(plan, wells, all, journal)
	if e != nil {
		return b, e
	}
	b = domain.StandSeedBinding{TargetID: target, DatasetVersion: plan.Config.DatasetVersion, OwnedCohortVersion: newFund.Version, OwnedCohortSHA256: newFund.ManifestSHA256, ActiveCohortVersion: fleet.Version, ActiveCohortSHA256: fleet.ManifestSHA256, RecipeSHA256: recipe, PlanSHA256: plan.Fingerprint, Epoch: plan.Epoch, T0: plan.Config.T0, Members: members}
	// Reuse the canonical immutable Task5 capture; duplicate manifest aliases are forbidden.
	if e = tx.Commit(ctx); e != nil {
		return b, e
	}
	desired := domain.TelemetrySource{ID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("stand-upstream-source:"+target+":"+plan.Fingerprint)).String(), Name: "Синтетический stand-seed-v1", Status: "draft", ProfileVersion: 1, Kind: "json_pull", Endpoint: "http://stand-data:8092/v1/stream", IntervalSeconds: 60, WellIdentity: "unitek", RecordsPath: "points", WellField: "well_id", TimeField: "timestamp", Mappings: domain.StandSeedMappings()}
	source, e := r.prepareStandUpstreamSource(ctx, target, plan.Fingerprint, desired)
	if e != nil {
		return b, e
	}
	preview, e := domain.PreviewStandSeedSource(source)
	if e != nil {
		return b, e
	}
	b.SourceID = source.ID
	b.SourcePreparation = preview.Preparation
	b.SourceConfigSHA256 = preview.ConfigSHA256
	b.SourceProfileVersion = preview.After.ProfileVersion
	return b, validateStandBinding(b)
}

func mustStandJSON(v any) []byte { raw, _ := json.Marshal(v); return raw }

func standUpstreamMembers(plan domain.StandSeedPlan, wells, all []domain.Well, journal map[string]int64) ([]domain.StandSeedUpstreamMember, error) {
	if len(plan.Members) != 1000 || len(wells) != 1000 || len(all) != 1100 || len(journal) != 1000 {
		return nil, fmt.Errorf("exact owned journal and1000/1100members required")
	}
	byID := map[int64]domain.Well{}
	aggregate := map[int64]bool{}
	for _, w := range wells {
		if w.ID < 1 || byID[w.ID].ID != 0 {
			return nil, standSeedConflict()
		}
		byID[w.ID] = w
	}
	for _, w := range all {
		if w.ID < 1 || aggregate[w.ID] {
			return nil, standSeedConflict()
		}
		aggregate[w.ID] = true
	}
	out := make([]domain.StandSeedUpstreamMember, 0, 1000)
	for ordinal, m := range plan.Members {
		id, ok := journal[m.Number]
		w := byID[id]
		if !ok || m.Ordinal != ordinal || !aggregate[id] || w.ID != id || w.UnitekID == nil || w.ArmitsID == nil || *w.UnitekID != m.UnitekID || *w.ArmitsID != m.ArmitsID {
			return nil, standSeedConflict()
		}
		out = append(out, domain.StandSeedUpstreamMember{Ordinal: ordinal, WellID: id, UnitekID: *w.UnitekID, ArmitsID: *w.ArmitsID})
		delete(byID, id)
	}
	if len(byID) != 0 {
		return nil, standSeedConflict()
	}
	return out, nil
}

func (r *Repository) prepareStandUpstreamSource(ctx context.Context, target, planHash string, desired domain.TelemetrySource) (domain.TelemetrySource, error) {
	var zero domain.TelemetrySource
	body := mustStandJSON(struct {
		Plan   string                 `json:"plan_sha256"`
		Source domain.TelemetrySource `json:"source"`
	}{planHash, desired})
	request := domain.StandSeedRequest{RequestID: uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("stand-source-prepare:"+target+":"), body...)).String(), Body: body}
	commitment, e := domain.StandSeedRequestCommitment(request)
	if e != nil {
		return zero, e
	}
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	if e = standUpstreamOperatorTx(ctx, tx); e != nil {
		return zero, e
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('stand-seed:'||$1::text,0))`, target); e != nil {
		return zero, e
	}
	key := "upstream:source-prepare-v1"
	var stored string
	e = tx.QueryRow(ctx, `SELECT commitment FROM stand_seed_operation WHERE target_id=$1 AND operation_key=$2 FOR UPDATE`, target, key).Scan(&stored)
	if e == pgx.ErrNoRows {
		var occupied bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM telemetry_source WHERE id=$1)`, desired.ID).Scan(&occupied); e != nil {
			return zero, e
		}
		if occupied {
			return zero, standSeedConflict()
		}
		if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_operation(target_id,operation_key,request_id,commitment,request)VALUES($1,$2,$3,$4,$5)`, target, key, request.RequestID, commitment, mustStandJSON(request)); e != nil {
			return zero, e
		}
	} else if e != nil {
		return zero, e
	} else if stored != commitment {
		return zero, standSeedConflict()
	}
	if e = tx.Commit(ctx); e != nil {
		return zero, e
	}
	source, e := r.Source(ctx, desired.ID)
	if isMissing(e) {
		source, e = r.MutateSource(ctx, domain.SourceMutation{Kind: domain.SourceCreate, Source: desired})
	}
	if e != nil {
		return zero, e
	}
	expected := desired
	if source.Status == "paused" {
		expected.Status = "paused"
		expected.ProfileVersion = 2
	}
	sourceHash, e := domain.StandSeedSourceConfigSHA256(source)
	if e != nil {
		return zero, e
	}
	expectedHash, e := domain.StandSeedSourceConfigSHA256(expected)
	if e != nil {
		return zero, e
	}
	if sourceHash != expectedHash || source.LastMeasured != nil || source.LastReceived != nil || source.Error != "" || source.EncryptedSecret != "" {
		return zero, standSeedConflict()
	}
	if source.Status == "draft" {
		source, e = r.MutateSource(ctx, domain.SourceMutation{Kind: domain.SourceStatus, Source: domain.TelemetrySource{ID: desired.ID, Status: "paused"}})
		if e != nil {
			return zero, e
		}
	}
	receipt := domain.StandSeedReceipt{ReceiptID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("stand-source-ready:"+commitment)).String(), Payload: mustStandJSON(source)}
	op := domain.StandSeedOperation{TargetID: target, Key: key, Request: request, Commitment: commitment}
	if e = r.CompleteStandSeedOperation(ctx, op, receipt); e != nil {
		return zero, e
	}
	return source, nil
}

// PublishStandSeedUpstreamCredentials создаёт только новые dedicated roles и публикует
// прежний upstream в одной транзакции; собственный completed receipt разрешает exact retry.
func (r *Repository) PublishStandSeedUpstreamCredentials(ctx context.Context, b domain.StandSeedBinding, reader, writer StandSeedCredential) error {
	return r.publishStandSeedCredentials(ctx, b, reader, writer, nil)
}

// PublishStandSeedApplicationCredentials preserves the same atomic publisher with current protected profile checks.
func (r *Repository) PublishStandSeedApplicationCredentials(ctx context.Context, p StandSeedApplicationProfile, b domain.StandSeedBinding, reader, writer StandSeedCredential) error {
	if p.TargetID != b.TargetID || p.PlanSHA256 != b.PlanSHA256 || p.RecipeSHA256 != b.RecipeSHA256 {
		return standSeedConflict()
	}
	return r.publishStandSeedCredentials(ctx, b, reader, writer, &p)
}
func (r *Repository) publishStandSeedCredentials(ctx context.Context, b domain.StandSeedBinding, reader, writer StandSeedCredential, profile *StandSeedApplicationProfile) error {
	if e := validateStandBinding(b); e != nil {
		return e
	}
	if reader.Role == writer.Role || !standFreshCredential(reader, "stand_seed_ro_") || !standFreshCredential(writer, "stand_seed_rw_") {
		return fmt.Errorf("fresh dedicated stand credentials required")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if profile != nil {
		if e = standApplicationBoundaryTx(ctx, tx, *profile); e != nil {
			return e
		}
	}
	if e = standUpstreamOperatorTx(ctx, tx); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('stand-seed:'||$1::text,0))`, b.TargetID); e != nil {
		return e
	}
	// Password digests bind retries without persisting plaintext in the app journal.
	body := mustStandJSON(struct {
		Binding                                        domain.StandSeedBinding `json:"binding"`
		Reader, Writer                                 string
		ReaderCredentialSHA256, WriterCredentialSHA256 string
	}{b, reader.Role, writer.Role, standCredentialSHA(reader), standCredentialSHA(writer)})
	key := "upstream:credentials-v1"
	request := domain.StandSeedRequest{RequestID: uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("stand-credentials:"+b.TargetID+":"), body...)).String(), Body: body}
	commitment, e := domain.StandSeedRequestCommitment(request)
	if e != nil {
		return e
	}
	var saved string
	var state string
	e = tx.QueryRow(ctx, `SELECT commitment,state FROM stand_seed_operation WHERE target_id=$1 AND operation_key=$2 FOR UPDATE`, b.TargetID, key).Scan(&saved, &state)
	if e == pgx.ErrNoRows {
		for _, credential := range []StandSeedCredential{reader, writer} {
			var exists bool
			if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1)`, credential.Role).Scan(&exists); e != nil {
				return e
			}
			if exists {
				return fmt.Errorf("stand role exists without its original publication receipt")
			}
			var ddl string
			if e = tx.QueryRow(ctx, `SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD %L',$1::text,$2::text)`, credential.Role, credential.Password).Scan(&ddl); e != nil {
				return fmt.Errorf("prepare stand credential failed")
			}
			if _, e = tx.Exec(ctx, ddl); e != nil {
				return fmt.Errorf("create stand credential failed")
			}
		}
		if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_operation(target_id,operation_key,request_id,commitment,request)VALUES($1,$2,$3,$4,$5)`, b.TargetID, key, request.RequestID, commitment, mustStandJSON(request)); e != nil {
			return e
		}
	} else if e != nil {
		return e
	} else if state != "completed" || saved != commitment {
		return standSeedConflict()
	}
	if e = publishStandSeedUpstreamTx(ctx, tx, b.TargetID, reader.Role, writer.Role, b); e != nil {
		return e
	}
	op := domain.StandSeedOperation{TargetID: b.TargetID, Key: key, Request: request, Commitment: commitment}
	receipt := domain.StandSeedReceipt{ReceiptID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("stand-credentials-ready:"+commitment)).String(), Payload: body}
	if e = completeStandSeedOperationTx(ctx, tx, op, receipt); e != nil {
		return e
	}
	if profile != nil {
		if e = standApplicationBoundaryTx(ctx, tx, *profile); e != nil {
			return e
		}
	}
	if e = standUpstreamOperatorTx(ctx, tx); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func standFreshCredential(c StandSeedCredential, prefix string) bool {
	return strings.HasPrefix(c.Role, prefix) && len(c.Role) == len(prefix)+32 && standLowerHex(c.Role[len(prefix):], 32) && standLowerHex(c.Password, 64)
}
func standLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			if c < 'a' || c > 'f' {
				return false
			}
		}
	}
	return true
}
func standCredentialSHA(c StandSeedCredential) string {
	h := sha256.Sum256([]byte(c.Role + "\x00" + c.Password))
	return hex.EncodeToString(h[:])
}

// VerifyStandSeedUpstreamPublication читает commit через actual application connection.
func (r *Repository) VerifyStandSeedUpstreamPublication(ctx context.Context, want domain.StandSeedBinding) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = standUpstreamOperatorTx(ctx, tx); e != nil {
		return e
	}
	got, e := standUpstreamBindingTx(ctx, tx, want.SourceID)
	if e != nil {
		return e
	}
	if got == nil || !reflect.DeepEqual(*got, want) {
		return standSeedConflict()
	}
	var exact bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stand_seed_operation WHERE target_id=$1 AND operation_key='upstream:credentials-v1' AND state='completed') AND EXISTS(SELECT 1 FROM stand_seed_operation WHERE target_id=$1 AND operation_key='upstream:stand-seed-v1' AND state='completed')`, want.TargetID).Scan(&exact); e != nil {
		return e
	}
	if !exact {
		return standSeedConflict()
	}
	return tx.Commit(ctx)
}

// RequireStandSeedOwnerAuthority проверяет тот же current90/session guard в
// caller-owned privileged transaction (например Task6 installer), до DDL и commit.
func RequireStandSeedOwnerAuthority(ctx context.Context, tx pgx.Tx) error {
	return standUpstreamOperatorTx(ctx, tx)
}
