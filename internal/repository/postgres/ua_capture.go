package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaOriginGapKey struct{ Day, Cohort, Policy, AppScope, CohortVersion string }
type uaOriginGapFlags struct{ Read, Gate bool }
type uaCaptureState struct {
	ledgerRequired  bool
	ledger          domain.UAReadLedgerGuard
	originGaps      map[uaOriginGapKey]uaOriginGapFlags
	appScope        string
	cohortVersion   string
	producerRole    string
	clock           func() time.Time
	filePolicy      *domain.FileJobPolicy
	reports         chan struct{}
	mu              sync.Mutex
	degraded        map[string]bool
	eligibilityGaps map[string]bool
	processID       string
	sources         domain.UASourceCapabilities
	personal        bool
}

func newUACaptureState() *uaCaptureState {
	return &uaCaptureState{appScope: "research", producerRole: "api", clock: time.Now, originGaps: make(map[uaOriginGapKey]uaOriginGapFlags), reports: make(chan struct{}, 2), degraded: make(map[string]bool), eligibilityGaps: make(map[string]bool), processID: uuid.NewString(), personal: true, sources: domain.UASourceCapabilities{Wells: true, Telemetry: true, Risks: true, PeriodChecks: true, EquipmentPassport: true, Tasks: true}}
}
func (r *Repository) WithUAProducer(appScope, cohortVersion, role string) *Repository {
	if appScope == "research" {
		cohortVersion = ""
	}
	if (appScope == "research" || appScope == "cohort") && (role == "api" || role == "file_worker") {
		r.uaCapture.appScope = appScope
		r.uaCapture.cohortVersion = cohortVersion
		r.uaCapture.producerRole = role
	}
	return r
}
func (r *Repository) WithUAClock(now func() time.Time) *Repository {
	if now != nil {
		r.uaCapture.clock = now
	}
	return r
}
func (r *Repository) WithUASources(personal bool, sources domain.UASourceCapabilities) *Repository {
	r.uaCapture.personal = personal
	r.uaCapture.sources = sources
	return r
}
func (r *Repository) uaDegrade(at time.Time, read bool) {
	r.uaCapture.mu.Lock()
	defer r.uaCapture.mu.Unlock()
	day := at.UTC().Format("2006-01-02")
	r.uaCapture.degraded[day] = r.uaCapture.degraded[day] || read
}
func (r *Repository) uaDegradeOrigin(at time.Time, origin *domain.UAOutcomeOrigin, read, gate bool) {
	if origin == nil {
		return
	}
	r.uaCapture.mu.Lock()
	defer r.uaCapture.mu.Unlock()
	key := uaOriginGapKey{at.UTC().Format("2006-01-02"), origin.CohortID, origin.PolicyVersion, origin.AppScope, origin.CohortVersion}
	flags := r.uaCapture.originGaps[key]
	flags.Read = flags.Read || read
	flags.Gate = flags.Gate || gate
	r.uaCapture.originGaps[key] = flags
}
func uaOutcomeOrigin(ctx context.Context, action domain.UAActionID) *domain.UAOutcomeOrigin {
	v, ok := domain.CurrentUARequestOrigin(ctx)
	kind, actor, _ := uaSourceAttribution(ctx)
	if !ok || kind != "personal" || actor == nil || v.SubjectID != *actor || v.ActionID != action || v.IntentID == "" || v.CohortID == "" || v.AcceptedAt.IsZero() || domain.ValidateUAAction(action, domain.UAUse) != nil {
		return nil
	}
	origin := domain.UAOutcomeOrigin{IntentID: v.IntentID, SubjectID: v.SubjectID, Action: action, AcceptedAt: v.AcceptedAt, CohortID: v.CohortID, AppScope: v.AppScope, CohortVersion: v.CohortVersion, PolicyVersion: v.PolicyVersion}
	raw, e := json.Marshal(origin)
	if e != nil {
		return nil
	}
	return uaReadOrigin(raw, actor, action)
}
func uaOriginBytes(ctx context.Context, action domain.UAActionID) []byte {
	v := uaOutcomeOrigin(ctx, action)
	if v == nil {
		return nil
	}
	raw, e := json.Marshal(v)
	if e != nil || len(raw) > 2048 {
		return nil
	}
	return raw
}
func uaReadOrigin(raw []byte, actor *int64, action domain.UAActionID) *domain.UAOutcomeOrigin {
	if len(raw) == 0 || len(raw) > 2048 || actor == nil {
		return nil
	}
	var v domain.UAOutcomeOrigin
	if json.Unmarshal(raw, &v) != nil || v.SubjectID != *actor || v.Action != action || v.SubjectID <= 0 || v.CohortID == "" || len(v.CohortID) > 120 || v.PolicyVersion == "" || len(v.PolicyVersion) > 200 || v.AcceptedAt.IsZero() {
		return nil
	}
	id, e := uuid.Parse(v.IntentID)
	if e != nil || id.Version() != 4 || id.String() != v.IntentID {
		return nil
	}
	if v.AppScope != "research" && v.AppScope != "cohort" || v.AppScope == "research" && v.CohortVersion != "" || v.AppScope == "cohort" && v.CohortVersion == "" {
		return nil
	}
	return &v
}
func uaSourceIdentity(kind, key string, revision int64, phase domain.UAOutcomeKind) string {
	return fmt.Sprintf("%s:%s:%d:%s", kind, key, revision, phase)
}

// uaOptionalTx contains an analytics statement failure without aborting its source transaction.
func (r *Repository) uaOptionalTx(ctx context.Context, tx pgx.Tx, at time.Time, read bool, fn func() error) bool {
	var statement, lock, jit string
	fail := func() { r.uaDegrade(at, read) }
	if e := tx.QueryRow(ctx, `SELECT current_setting('statement_timeout'),current_setting('lock_timeout'),current_setting('jit')`).Scan(&statement, &lock, &jit); e != nil {
		fail()
		return false
	}
	if _, e := tx.Exec(ctx, `SAVEPOINT ua_optional_capture`); e != nil {
		fail()
		return false
	}
	_, e := tx.Exec(ctx, `SELECT set_config('statement_timeout','100ms',true),set_config('lock_timeout','50ms',true),set_config('jit','off',true)`)
	if e == nil {
		e = fn()
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if e == nil {
		_, e = tx.Exec(cleanup, `SELECT set_config('statement_timeout',$1,true),set_config('lock_timeout',$2,true),set_config('jit',$3,true)`, statement, lock, jit)
	}
	ok := e == nil
	if !ok {
		fail()
		if _, e = tx.Exec(cleanup, `ROLLBACK TO SAVEPOINT ua_optional_capture`); e != nil {
			fail()
		}
	}
	if _, e = tx.Exec(cleanup, `RELEASE SAVEPOINT ua_optional_capture`); e != nil {
		fail()
		return false
	}
	return ok
}
func (r *Repository) captureUAOutcomeTx(ctx context.Context, tx pgx.Tx, in domain.UASourceCapture) error {
	if domain.ValidateUAAction(in.Action, domain.UAUse) != nil || !r.uaCapture.personal || in.ActorKind != "personal" {
		return nil
	}
	if in.RecordedAt.IsZero() {
		in.RecordedAt = time.Now().UTC()
	}
	if in.SourceIdentity == "" {
		in.SourceIdentity = uaSourceIdentity(in.SourceKind, in.SourceKey, in.Revision, in.Kind)
	}
	ok := r.uaOptionalTx(ctx, tx, in.RecordedAt, in.SourceKind == "read", func() error {
		if e := r.uaLedgerGuardTx(ctx, tx); e != nil {
			return e
		}
		var erasedActor bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, in.ActorAccountID).Scan(&erasedActor); e != nil {
			return e
		}
		if erasedActor {
			return nil
		}
		var enabled bool
		if e := tx.QueryRow(ctx, `SELECT collection AND policy_approved AND restore_ready AND $1>=cutoff_at AND EXISTS(SELECT 1 FROM ua_policy_notice n WHERE n.subject_id=$2 AND n.policy_version=ua_activation.policy_version) FROM ua_activation WHERE id`, in.RecordedAt, in.ActorAccountID).Scan(&enabled); e != nil {
			return e
		}
		if !enabled {
			r.uaDegradeOrigin(in.RecordedAt, in.Origin, in.SourceKind == "read", true)
			return nil
		}
		var subject any
		var cohort any
		var intent any
		var accepted any
		appScope, cohortVersion, policy := "research", "", ""
		origin := in.Origin
		versions, e := r.standSeedProducerVersionsTx(ctx, tx)
		if e != nil {
			return e
		}
		if len(versions) > 1 {
			if in.ActorAccountID == nil {
				return fmt.Errorf("missing stand UA actor")
			}
			a, e := authorization(ctx, tx, *in.ActorAccountID)
			if e != nil {
				return e
			}
			if !a.Active || a.Require() != nil {
				return domain.UAErrorf(domain.Forbidden, "permission_required")
			}
			resolved, e := resolveStandSeedUAContextTx(ctx, tx, r.uaCapture.cohortVersion, *in.ActorAccountID, a)
			if e != nil {
				return e
			}
			if origin == nil {
				appScope = resolved.AppScope
				cohortVersion = resolved.CohortVersion
			} else if origin.AppScope != resolved.AppScope || origin.CohortVersion != resolved.CohortVersion {
				return domain.UAErrorf(domain.Forbidden, "permission_required")
			}
		}
		if origin != nil {
			appScope = origin.AppScope
			cohortVersion = origin.CohortVersion
			policy = origin.PolicyVersion
		}
		if origin != nil && in.ActorKind == "personal" && in.ActorAccountID != nil && origin.SubjectID == *in.ActorAccountID && origin.Action == in.Action {
			var erased, notice bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1),EXISTS(SELECT 1 FROM ua_policy_notice n JOIN ua_activation a ON a.id WHERE n.subject_id=$1 AND n.policy_version=a.policy_version)`, origin.SubjectID).Scan(&erased, &notice); e != nil {
				return e
			}
			if erased {
				return nil
			}
			if !notice {
				r.uaDegrade(in.RecordedAt, false)
				r.uaDegradeOrigin(in.RecordedAt, origin, in.SourceKind == "read", true)
				return nil
			}
			cutoff := time.Date(in.RecordedAt.Year(), in.RecordedAt.Month(), in.RecordedAt.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
			if !origin.AcceptedAt.Before(cutoff) && !origin.AcceptedAt.After(in.RecordedAt) {
				subject = origin.SubjectID
				cohort = origin.CohortID
				intent = origin.IntentID
				accepted = origin.AcceptedAt
			}
		}
		kind := in.Kind
		if subject == nil {
			kind = domain.UAUnknown
		}
		locator, e := json.Marshal(struct {
			Key      string `json:"key"`
			Revision int64  `json:"revision"`
		}{in.SourceKey, in.Revision})
		if e != nil {
			return e
		}
		if len(locator) > 2048 || len(in.SourceIdentity) > 200 || strings.ContainsAny(string(in.Action), "\r\n") {
			return fmt.Errorf("invalid UA source capture")
		}
		if in.SourceKind != "read" {
			if _, e = tx.Exec(ctx, `INSERT INTO ua_source_fact(source_kind,source_key,source_revision,protected_locator,actor_kind,actor_account_id,source_recorded_at,app_scope,cohort_version,capture_version)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'ua-capture-v1')ON CONFLICT DO NOTHING`, in.SourceKind, in.SourceKey, in.Revision, locator, in.ActorKind, in.ActorAccountID, in.RecordedAt, appScope, cohortVersion); e != nil {
				return e
			}
		}
		_, e = tx.Exec(ctx, `INSERT INTO ua_capture_outbox(source_identity,source_kind,protected_locator,action,recorded_at,intent_id,subject_id,cohort_id,outcome_kind,outcome_code,origin_accepted_at,app_scope,cohort_version,source_actor_id,policy_version)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)ON CONFLICT(source_identity)DO NOTHING`, in.SourceIdentity, in.SourceKind, locator, in.Action, in.RecordedAt, intent, subject, cohort, kind, in.Code, accepted, appScope, cohortVersion, in.ActorAccountID, policy)
		return e
	})
	if !ok {
		r.uaDegradeOrigin(in.RecordedAt, in.Origin, in.SourceKind == "read", false)
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return nil
}

func (r *Repository) RecordUAReadOutcome(ctx context.Context, s domain.UAScope, in domain.UASourceCapture) (err error) {
	defer func() {
		if err != nil {
			r.uaDegrade(in.RecordedAt, true)
			r.uaDegradeOrigin(in.RecordedAt, in.Origin, true, false)
		}
	}()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		r.uaDegrade(in.RecordedAt, true)
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL jit=off`); e != nil {
		return e
	}
	if _, e = r.uaAuthorityTx(ctx, tx, s); e != nil {
		return e
	}
	if e = r.captureUAOutcomeTx(ctx, tx, in); e != nil {
		return e
	}
	if e = r.uaPersistDegradedTx(ctx, tx); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
