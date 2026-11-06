package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

var _ service.UAUsageStore = (*Repository)(nil)

func uaIntentFingerprint(event domain.UAIntentEvent) []byte {
	raw, _ := json.Marshal(struct {
		Catalog string
		Action  domain.UAActionID
		Stage   domain.UAStage
	}{domain.UACatalogVersion, event.ActionID, event.Stage})
	h := sha256.Sum256(raw)
	return h[:]
}
func uaCollectionFrame(ctx context.Context, tx pgx.Tx, r *Repository, s domain.UAScope) (domain.UAAccessState, error) {
	v, e := r.uaAuthorityTx(ctx, tx, s)
	if e != nil {
		return v, e
	}
	if !v.SessionVerified {
		return v, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	a := v.Activation
	if !a.Collection {
		return v, domain.UAErrorf(domain.Forbidden, "collection_off")
	}
	if !a.PolicyApproved || a.PolicyVersion != s.PolicyVersion || a.CatalogVersion != domain.UACatalogVersion {
		return v, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	if v.AcknowledgedAt == nil {
		return v, domain.UAErrorf(domain.Forbidden, "notice_required")
	}
	if !v.Enrolled {
		return v, domain.UAErrorf(domain.Forbidden, "collection_off")
	}
	token := s.CollectionToken
	now := uaNow(s).Unix()
	if token.Purpose != "collection" || token.SubjectID != *s.Principal.AccountID || token.Epoch != v.Authorization.Epoch || token.SessionDigest != s.SessionDigest || token.PolicyVersion != a.PolicyVersion || token.Generation != a.Generation || token.AppScope != s.AppScope || token.CohortVersion != s.CohortVersion || token.CohortID != v.CohortID || token.ExpiresAt <= now || token.ExpiresAt-token.IssuedAt != 900 || token.IssuedAt > now {
		return v, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	return v, nil
}
func uaQuotaGap(ctx context.Context, tx pgx.Tx, s domain.UAScope, cohort string) error {
	_, e := tx.Exec(ctx, `INSERT INTO ua_coverage_day(day,cohort_id,policy_version,catalog_version,quota_gap,collector_complete)VALUES($1::date,$2,$3,$4,true,false)ON CONFLICT(day,cohort_id)DO UPDATE SET quota_gap=true,collector_complete=false`, uaNow(s).Format("2006-01-02"), cohort, s.PolicyVersion, domain.UACatalogVersion)
	return e
}

// The global rotating rate row serializes intake; duplicates never race to consume event quota.
func uaIngestRate(ctx context.Context, tx pgx.Tx, s domain.UAScope) (bool, error) {
	minute := uaNow(s).Truncate(time.Minute)
	subject := *s.Principal.AccountID
	for _, id := range []int64{0, subject} {
		if _, e := tx.Exec(ctx, `INSERT INTO ua_ingest_rate(subject_id,minute_start,post_count)VALUES($1,$2,0)ON CONFLICT DO NOTHING`, id, minute); e != nil {
			return false, e
		}
	}
	rows, e := tx.Query(ctx, `SELECT subject_id,minute_start,post_count FROM ua_ingest_rate WHERE subject_id IN(0,$1)ORDER BY subject_id FOR UPDATE`, subject)
	if e != nil {
		return false, e
	}
	type rate struct {
		id int64
		at time.Time
		n  int
	}
	var counters []rate
	for rows.Next() {
		var c rate
		if e = rows.Scan(&c.id, &c.at, &c.n); e != nil {
			rows.Close()
			return false, e
		}
		if !c.at.Equal(minute) {
			c.n = 0
		}
		counters = append(counters, c)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return false, e
	}
	for _, c := range counters {
		limit := s.IngestLimits.AccountPostsPerMinute
		if c.id == 0 {
			limit = s.IngestLimits.AppPostsPerMinute
		}
		if c.n >= limit {
			return false, nil
		}
	}
	for _, c := range counters {
		if _, e = tx.Exec(ctx, `UPDATE ua_ingest_rate SET minute_start=$2,post_count=$3 WHERE subject_id=$1`, c.id, minute, c.n+1); e != nil {
			return false, e
		}
	}
	return true, nil
}
func uaTakeIntentQuota(ctx context.Context, tx pgx.Tx, s domain.UAScope) (bool, error) {
	day := uaNow(s).Format("2006-01-02")
	issuedDay := time.Unix(s.CollectionToken.IssuedAt, 0).UTC().Format("2006-01-02")
	subject := *s.Principal.AccountID
	for _, id := range []int64{0, subject} {
		if _, e := tx.Exec(ctx, `INSERT INTO ua_ingest_day(day,subject_id)VALUES($1::date,$2)ON CONFLICT DO NOTHING`, day, id); e != nil {
			return false, e
		}
	}
	var fenced bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_ingest_day WHERE day IN($1::date,$2::date)AND subject_id IN(0,$3)AND exhausted)`, day, issuedDay, subject).Scan(&fenced); e != nil {
		return false, e
	}
	if fenced {
		return false, nil
	}
	rows, e := tx.Query(ctx, `SELECT subject_id,accepted_count FROM ua_ingest_day WHERE day=$1::date AND subject_id IN(0,$2)ORDER BY subject_id FOR UPDATE`, day, subject)
	if e != nil {
		return false, e
	}
	type counter struct {
		id int64
		n  int
	}
	var counters []counter
	for rows.Next() {
		var c counter
		if e = rows.Scan(&c.id, &c.n); e != nil {
			rows.Close()
			return false, e
		}
		counters = append(counters, c)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return false, e
	}
	for _, c := range counters {
		limit := s.IngestLimits.AccountEventsPerDay
		if c.id == 0 {
			limit = s.IngestLimits.AppEventsPerDay
		}
		if c.n >= limit {
			_, e = tx.Exec(ctx, `UPDATE ua_ingest_day SET exhausted=true WHERE day=$1::date AND subject_id=$2`, day, c.id)
			return false, e
		}
	}
	for _, c := range counters {
		limit := s.IngestLimits.AccountEventsPerDay
		if c.id == 0 {
			limit = s.IngestLimits.AppEventsPerDay
		}
		if _, e = tx.Exec(ctx, `UPDATE ua_ingest_day SET accepted_count=$3,exhausted=$4 WHERE day=$1::date AND subject_id=$2`, day, c.id, c.n+1, c.n+1 >= limit); e != nil {
			return false, e
		}
	}
	return true, nil
}
func uaAcceptedOrigin(ctx context.Context, tx pgx.Tx, s domain.UAScope, intent string) (domain.UARequestOrigin, []byte, bool, error) {
	var out domain.UARequestOrigin
	var fp []byte
	e := tx.QueryRow(ctx, `SELECT intent_id::text,action,subject_id,session_digest,authz_epoch,policy_version,activation_generation,app_scope,cohort_version,cohort_id,accepted_at,fingerprint FROM ua_intent WHERE subject_id=$1 AND intent_id=$2 AND accepted_at>=$3`, *s.Principal.AccountID, intent, uaIntentCutoff(s)).Scan(&out.IntentID, &out.ActionID, &out.SubjectID, &out.SessionDigest, &out.AuthzEpoch, &out.PolicyVersion, &out.Generation, &out.AppScope, &out.CohortVersion, &out.CohortID, &out.AcceptedAt, &fp)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, nil, false, nil
	}
	return out, fp, e == nil, e
}
func (r *Repository) IngestUAIntents(ctx context.Context, s domain.UAScope, in domain.UAIntentBatch) (out domain.UAIngestResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	out.Accepted = []domain.UAIntentAccepted{}
	out.Rejected = []domain.UAIntentRejected{}
	var e error
	s.IngestLimits, e = s.IngestLimits.Bounded()
	if e != nil {
		return out, e
	}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	// Current-authority reads are short OLTP queries; their estimated aggregate cost
	// otherwise triggers JIT compilation exceeding the optional header's 100ms budget.
	if _, e = tx.Exec(ctx, `SET LOCAL jit=off`); e != nil {
		return out, e
	}
	v, e := uaCollectionFrame(ctx, tx, r, s)
	if e != nil {
		return out, e
	}
	if in.CatalogVersion != domain.UACatalogVersion || len(in.Events) < 1 || len(in.Events) > 20 {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	allowed, e := uaIngestRate(ctx, tx, s)
	if e != nil {
		return out, e
	}
	if !allowed {
		if e = uaQuotaGap(ctx, tx, s, v.CohortID); e != nil {
			return out, e
		}
		if e = tx.Commit(ctx); e != nil {
			return out, e
		}
		return out, &domain.UARateLimitError{RetryAfterSeconds: 60 - uaNow(s).Second()}
	}
	if _, e = tx.Exec(ctx, `SAVEPOINT ua_ingest_items`); e != nil {
		return out, e
	}
	eligible, e := r.uaIngestEligibilityTx(ctx, tx, s, v)
	if e != nil {
		r.uaDegrade(uaNow(s), false)
		return out, e
	}
	gap := false
	abort := func(cause error) (domain.UAIngestResult, error) {
		if _, e := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT ua_ingest_items`); e != nil {
			return domain.UAIngestResult{}, e
		}
		if gap {
			if e := uaQuotaGap(ctx, tx, s, v.CohortID); e != nil {
				return domain.UAIngestResult{}, e
			}
		}
		if e := tx.Commit(ctx); e != nil {
			return domain.UAIngestResult{}, e
		}
		return domain.UAIngestResult{}, cause
	}
	reject := func(event domain.UAIntentEvent, code string) {
		out.Rejected = append(out.Rejected, domain.UAIntentRejected{EventID: event.EventID, Code: code})
		if code == "quota_exceeded" {
			gap = true
		}
	}
	for _, event := range in.Events {
		var deliveryIntent string
		e = tx.QueryRow(ctx, `SELECT d.intent_id::text FROM ua_intent_delivery d JOIN ua_intent i USING(subject_id,intent_id) WHERE d.subject_id=$1 AND d.event_id=$2 AND i.accepted_at>=$3`, *s.Principal.AccountID, event.EventID, uaIntentCutoff(s)).Scan(&deliveryIntent)
		delivery := e == nil
		if e != nil && !errors.Is(e, pgx.ErrNoRows) {
			return out, e
		}
		if delivery && deliveryIntent != event.IntentID {
			return abort(domain.UAErrorf(domain.Duplicate, "idempotency_conflict"))
		}
		origin, fp, exists, e := uaAcceptedOrigin(ctx, tx, s, event.IntentID)
		if e != nil {
			return out, e
		}
		fingerprint := uaIntentFingerprint(event)
		if exists {
			if origin.SessionDigest != s.SessionDigest {
				return abort(domain.UAErrorf(domain.Unauthorized, "session_expired"))
			}
			if !bytes.Equal(fp, fingerprint) {
				return abort(domain.UAErrorf(domain.Duplicate, "idempotency_conflict"))
			}
			if !delivery {
				var n int
				if e = tx.QueryRow(ctx, `SELECT count(*) FROM ua_intent_delivery WHERE subject_id=$1 AND intent_id=$2`, origin.SubjectID, origin.IntentID).Scan(&n); e != nil {
					return out, e
				}
				if n >= 2 {
					reject(event, "quota_exceeded")
					continue
				}
				if _, e = tx.Exec(ctx, `INSERT INTO ua_intent_delivery(subject_id,event_id,intent_id,slot)VALUES($1,$2,$3,$4)`, origin.SubjectID, event.EventID, origin.IntentID, n+1); e != nil {
					return out, e
				}
			}
			out.Accepted = append(out.Accepted, domain.UAIntentAccepted{EventID: event.EventID, Replay: true})
			out.Origins = append(out.Origins, origin)
			continue
		}
		feature, e := domain.UAActionFeature(event.ActionID, event.Stage)
		if e != nil {
			reject(event, "invalid_action")
			continue
		}
		if !eligible[feature] {
			reject(event, "invalid_action")
			continue
		}
		taken, e := uaTakeIntentQuota(ctx, tx, s)
		if e != nil {
			return out, e
		}
		if !taken {
			reject(event, "quota_exceeded")
			continue
		}
		origin = domain.UARequestOrigin{IntentID: event.IntentID, ActionID: event.ActionID, SubjectID: *s.Principal.AccountID, SessionDigest: s.SessionDigest, AuthzEpoch: v.Authorization.Epoch, PolicyVersion: s.PolicyVersion, Generation: v.Activation.Generation, AppScope: s.AppScope, CohortVersion: s.CohortVersion, CohortID: v.CohortID, AcceptedAt: uaNow(s).Truncate(time.Microsecond)}
		tag, e := execute(ctx, tx, sqlBuilder.Insert("ua_intent").Columns("subject_id", "intent_id", "event_id", "feature", "action", "catalog_version", "stage", "accepted_at", "accepted_day", "cohort_id", "fingerprint", "session_digest", "authz_epoch", "policy_version", "activation_generation", "app_scope", "cohort_version").Values(origin.SubjectID, event.IntentID, event.EventID, feature, event.ActionID, domain.UACatalogVersion, event.Stage, origin.AcceptedAt, origin.AcceptedAt.Format("2006-01-02"), origin.CohortID, fingerprint, origin.SessionDigest, origin.AuthzEpoch, origin.PolicyVersion, origin.Generation, origin.AppScope, origin.CohortVersion).Suffix("ON CONFLICT DO NOTHING"))
		if e != nil {
			return out, e
		}
		if tag.RowsAffected() != 1 {
			return abort(domain.UAErrorf(domain.Duplicate, "idempotency_conflict"))
		}
		if _, e = execute(ctx, tx, sqlBuilder.Insert("ua_intent_delivery").Columns("subject_id", "event_id", "intent_id", "slot").Values(origin.SubjectID, event.EventID, event.IntentID, 1)); e != nil {
			return out, e
		}
		out.Accepted = append(out.Accepted, domain.UAIntentAccepted{EventID: event.EventID})
		out.Origins = append(out.Origins, origin)
	}
	if gap {
		if e = uaQuotaGap(ctx, tx, s, v.CohortID); e != nil {
			return out, e
		}
	}
	return out, tx.Commit(ctx)
}

func uaIntentCutoff(s domain.UAScope) time.Time {
	now := uaNow(s)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
}
