package integration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaLoadSeedSubject struct {
	Eligibility   domain.UAEligibilityInput
	SessionDigest string
}
type uaLoadSeedConfig struct {
	Now                  time.Time
	Seed                 uint32
	FullDays             int
	IntentsPerDay        int
	OutcomesPerDay       int
	Subjects             []uaLoadSeedSubject
	AppScope             string
	CohortVersion        string
	CohortID             string
	PolicyVersion        string
	ActivationGeneration int64
}
type uaLoadReplay struct {
	SubjectID int64
	Events    []domain.UAIntentEvent
}
type uaLoadSeedResult struct {
	Intents, DeliveryRows, Outcomes, EligibilityRows, CoverageRows, QuotaRows int64
	Replay                                                                    []uaLoadReplay
}

type uaLoadPrepared struct {
	cfg           uaLoadSeedConfig
	today         time.Time
	count         [100]int
	offset        [101]int
	eligibilityFP [100][32]byte
	actionFP      [8][32]byte
	features      [8]domain.UAFeature
}

var uaLoadActions = [8]domain.UAActionID{"wells.export", "well_card.save_metadata", "telemetry.apply", "risks.select_run", "checks.submit_period", "reviews.save_check", "equipment_passport.preview_manual", "ua_tasks.edit"}

func uaLoadPrepare(cfg uaLoadSeedConfig) (*uaLoadPrepared, error) {
	invalid := errors.New("invalid synthetic UA load config")
	_, zone := cfg.Now.Zone()
	if zone != 0 || cfg.Now.Hour() < 12 || cfg.FullDays < 2 || cfg.FullDays > 90 || cfg.IntentsPerDay < 1600 || cfg.IntentsPerDay > 100000 || cfg.IntentsPerDay%400 != 0 || cfg.OutcomesPerDay <= 0 || cfg.OutcomesPerDay > 100000 || len(cfg.Subjects) != 100 || cfg.ActivationGeneration <= 0 || cfg.PolicyVersion == "" || len(cfg.PolicyVersion) > 200 || cfg.CohortID == "" || len(cfg.CohortID) > 120 {
		return nil, invalid
	}
	if cfg.AppScope != "research" && cfg.AppScope != "cohort" || cfg.AppScope == "research" && cfg.CohortVersion != "" || cfg.AppScope == "cohort" && cfg.CohortVersion == "" {
		return nil, invalid
	}
	cfg.Subjects = slices.Clone(cfg.Subjects)
	slices.SortFunc(cfg.Subjects, func(a, b uaLoadSeedSubject) int {
		if a.Eligibility.Authorization.AccountID < b.Eligibility.Authorization.AccountID {
			return -1
		}
		if a.Eligibility.Authorization.AccountID > b.Eligibility.Authorization.AccountID {
			return 1
		}
		return 0
	})
	p := &uaLoadPrepared{cfg: cfg, today: cfg.Now.UTC().Truncate(24 * time.Hour)}
	features := domain.UAFeatures()
	copy(p.features[:], features)
	for fi, action := range uaLoadActions {
		feature, err := domain.UAActionFeature(action, domain.UAUse)
		if err != nil || feature != features[fi] {
			return nil, invalid
		}
		raw, err := json.Marshal(struct {
			Catalog string
			Action  domain.UAActionID
			Stage   domain.UAStage
		}{domain.UACatalogVersion, action, domain.UAUse})
		if err != nil {
			return nil, err
		}
		p.actionFP[fi] = sha256.Sum256(raw)
	}
	for i, subject := range cfg.Subjects {
		auth := subject.Eligibility.Authorization
		if auth.AccountID <= 0 || auth.Epoch <= 0 || auth.Require() != nil || i > 0 && cfg.Subjects[i-1].Eligibility.Authorization.AccountID == auth.AccountID || !subject.Eligibility.Sources.PeriodChecks || auth.Require("checks.read") != nil || len(subject.SessionDigest) != 64 {
			return nil, invalid
		}
		for _, c := range subject.SessionDigest {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return nil, invalid
			}
		}
		eligible := domain.EvaluateUAEligibility(subject.Eligibility)
		if len(eligible) != 8 {
			return nil, invalid
		}
		for fi, row := range eligible {
			if row.Feature != features[fi] || !row.Available {
				return nil, invalid
			}
		}
		raw, err := json.Marshal(subject.Eligibility)
		if err != nil {
			return nil, err
		}
		p.eligibilityFP[i] = sha256.Sum256(raw)
		n := 3 * cfg.IntentsPerDay / 400
		if i < 20 {
			n = cfg.IntentsPerDay / 50
		}
		p.count[i] = n
		p.offset[i+1] = p.offset[i] + n

	}
	return p, nil
}
func (p *uaLoadPrepared) rotation(day, subject int) int {
	return int((uint64(p.cfg.Seed) + uint64(day)*17 + uint64(subject)*31) % 8)
}
func (p *uaLoadPrepared) day(index int) time.Time { return p.today.AddDate(0, 0, index-p.cfg.FullDays) }
func (p *uaLoadPrepared) uuid(namespace int, ordinal int64) string {
	return fmt.Sprintf("%08x-%04x-4000-8000-%012x", p.cfg.Seed, namespace, ordinal)
}
func uaLoadUUID(text string) pgtype.UUID  { var id pgtype.UUID; _ = id.Scan(text); return id }
func uaLoadDate(at time.Time) pgtype.Date { return pgtype.Date{Time: at, Valid: true} }

type uaLoadIntent struct {
	day, subject, local, feature int
	ordinal                      int64
	accepted                     time.Time
	intent, event                string
}

func (p *uaLoadPrepared) intent(day, subject, local int) uaLoadIntent {
	ordinal := int64(day*p.cfg.IntentsPerDay + p.offset[subject] + local + 1)
	batchOrdinal := p.offset[subject] + local/20*20
	at := p.day(day).Add(time.Duration(batchOrdinal) * (12 * time.Hour / time.Duration(p.cfg.IntentsPerDay))).Truncate(time.Microsecond)
	return uaLoadIntent{day, subject, local, (local + p.rotation(day, subject)) % 8, ordinal, at, p.uuid(1, ordinal), p.uuid(2, ordinal)}
}
func (p *uaLoadPrepared) intentIndex(index int64) uaLoadIntent {
	day := int(index / int64(p.cfg.IntentsPerDay))
	within := int(index % int64(p.cfg.IntentsPerDay))
	subject := sort.Search(100, func(si int) bool { return within < p.offset[si+1] })
	return p.intent(day, subject, within-p.offset[subject])
}

type uaLoadOutcome struct {
	subject, feature int
	kind             domain.UAOutcomeKind
	code             any
	origin           *uaLoadIntent
	recorded         time.Time
	identity         string
}

// outcomeSlots maps distinct synchronous terminal facts, reserving a small
// explicit unknown sample and separate next-day source facts. No Q1 jobs ran.
func (p *uaLoadPrepared) outcomeSlots(day, subject, before int) int {
	count := before
	if subject%10 == 0 {
		if before > 0 {
			count--
		}
		if before > 1 && day < p.cfg.FullDays && p.lateOutcome(day+1, subject) {
			count--
		}
	}
	return count
}
func (p *uaLoadPrepared) lateOutcome(day, subject int) bool {
	return day > 0 && subject%10 == 0 && p.intent(day-1, subject, 1).feature != 4
}
func (p *uaLoadPrepared) outcome(index int64) uaLoadOutcome {
	day := int(index / int64(p.cfg.OutcomesPerDay))
	within := int(index % int64(p.cfg.OutcomesPerDay))
	subject := sort.Search(100, func(si int) bool { return within < p.cfg.OutcomesPerDay*p.offset[si+1]/p.cfg.IntentsPerDay })
	start := p.cfg.OutcomesPerDay * p.offset[subject] / p.cfg.IntentsPerDay
	slot := within - start
	var origin *uaLoadIntent
	if p.lateOutcome(day, subject) {
		if slot == 0 {
			i := p.intent(day-1, subject, 1)
			origin = &i
		} else {
			slot--
		}
	}
	if origin == nil {
		capacity := p.outcomeSlots(day, subject, p.count[subject])
		if slot < capacity {
			local := sort.Search(p.count[subject], func(j int) bool { return p.outcomeSlots(day, subject, j+1) > slot })
			i := p.intent(day, subject, local)
			origin = &i
		}
	}
	feature := int(index % 8)
	kind := domain.UACommitted
	var code any
	identity := fmt.Sprintf("ua-load:%08x:unproven:%012x", p.cfg.Seed, index+1)
	at := p.day(day).Add(time.Minute)
	if origin != nil {
		feature = origin.feature
		identity = fmt.Sprintf("ua-load:%08x:intent:%012x", p.cfg.Seed, origin.ordinal)
		if origin.day == day {
			fraction := time.Duration(2)
			span := p.day(day).Add(12 * time.Hour).Sub(origin.accepted)
			if feature == 4 {
				span = min(span, 15*time.Minute)
			}
			at = origin.accepted.Add(span * fraction / 3).Truncate(time.Microsecond)
		}
	}
	switch feature {
	case 0:
		kind = domain.UAExportGenerated
	case 2:
		kind = domain.UADisplaySuccess
	case 3:
		kind = domain.UAOutcomeError
		code = "processing_failed"
	case 5:
		kind = domain.UANoOp
	case 6:
		kind = domain.UAPreviewReady
	}
	// A small explicit unprovable sample preserves source-actor erasure coverage.
	// Never relabel an unprovable source fact as another committed source fact.
	if origin != nil && feature != 4 && index%257 == 256 {
		origin = nil
		identity = fmt.Sprintf("ua-load:%08x:unproven:%012x", p.cfg.Seed, index+1)
	}
	return uaLoadOutcome{subject, feature, kind, code, origin, at, identity}
}

func uaLoadPreflight(ctx context.Context, pool *pgxpool.Pool, p *uaLoadPrepared) (string, error) {
	var schema string
	if err := pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		return "", err
	}
	if schema == "" || schema == "public" || strings.HasPrefix(schema, "pg_") {
		return "", errors.New("load seed requires a disposable private schema")
	}
	var active bool
	if err := pool.QueryRow(ctx, `SELECT generation=$1 AND policy_approved AND policy_version=$2 AND catalog_version=$3 AND restore_ready AND collection AND tasks AND cutoff_at<=$4 FROM ua_activation WHERE id`, p.cfg.ActivationGeneration, p.cfg.PolicyVersion, domain.UACatalogVersion, p.day(0)).Scan(&active); err != nil {
		return "", err
	}
	if !active {
		return "", errors.New("load activation does not match supplied synthetic truth")
	}
	ids := make([]int64, 100)
	epochs := make([]int64, 100)
	digests := make([]string, 100)
	for i, s := range p.cfg.Subjects {
		ids[i] = s.Eligibility.Authorization.AccountID
		epochs[i] = s.Eligibility.Authorization.Epoch
		digests[i] = s.SessionDigest
	}
	var valid int
	if err := pool.QueryRow(ctx, `WITH expected AS(SELECT * FROM unnest($1::bigint[],$2::bigint[],$3::text[]) AS e(id,epoch,digest)) SELECT count(*) FROM expected e JOIN auth_user u ON u.id=e.id AND u.active AND u.authz_epoch=e.epoch JOIN auth_session s ON s.token_hash=e.digest AND s.user_id=e.id AND s.authz_epoch=e.epoch AND s.expires_at>$4 JOIN ua_enrollment n ON n.subject_id=e.id AND n.cohort_id=$5 AND n.app_scope=$6 AND n.cohort_version=$7 AND n.enabled_from<=$8 AND(n.enabled_to IS NULL OR n.enabled_to>$4) JOIN ua_policy_notice notice ON notice.subject_id=e.id AND notice.policy_version=$9 AND notice.acknowledged_at<=$4 WHERE NOT EXISTS(SELECT 1 FROM ua_subject_erasure er WHERE er.subject_id=e.id)`, ids, epochs, digests, p.cfg.Now, p.cfg.CohortID, p.cfg.AppScope, p.cfg.CohortVersion, p.day(0), p.cfg.PolicyVersion).Scan(&valid); err != nil {
		return "", err
	}
	if valid != 100 {
		return "", errors.New("load subject/session/enrollment/notice metadata mismatch")
	}
	var permissionIDs []int64
	var keys []string
	for _, subject := range p.cfg.Subjects {
		for _, key := range subject.Eligibility.Authorization.Permissions {
			permissionIDs = append(permissionIDs, subject.Eligibility.Authorization.AccountID)
			keys = append(keys, string(key))
		}
	}
	var permissions int
	if err := pool.QueryRow(ctx, `WITH expected AS(SELECT * FROM unnest($1::bigint[],$2::text[]) AS e(id,key)), roles AS(SELECT user_id,role_id FROM auth_user_role UNION SELECT m.user_id,r.role_id FROM auth_group_member m JOIN auth_group_role r USING(group_id)) SELECT count(*) FROM expected e WHERE EXISTS(SELECT 1 FROM roles r JOIN auth_role_permission p ON p.role_id=r.role_id WHERE r.user_id=e.id AND p.permission_key=e.key)`, permissionIDs, keys).Scan(&permissions); err != nil {
		return "", err
	}
	if permissions != len(keys) {
		return "", errors.New("load authorization permission metadata mismatch")
	}
	var cohortValid bool
	if err := pool.QueryRow(ctx, `SELECT count(*)=100 AND bool_and(cohort_id=$1) FROM ua_enrollment WHERE app_scope=$2 AND cohort_version=$3 AND enabled_from<=$4 AND(enabled_to IS NULL OR enabled_to>$4)`, p.cfg.CohortID, p.cfg.AppScope, p.cfg.CohortVersion, p.cfg.Now).Scan(&cohortValid); err != nil {
		return "", err
	}
	if !cohortValid {
		return "", errors.New("load cohort admission does not match supplied subjects")
	}
	var extra bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_feedback WHERE recorded_at>=$1 AND recorded_at<=$2 AND app_scope=$3 AND cohort_version=$4 AND(actor_id IS NULL OR NOT(actor_id=ANY($5::bigint[]))))`, p.day(0), p.cfg.Now, p.cfg.AppScope, p.cfg.CohortVersion, ids).Scan(&extra); err != nil {
		return "", err
	}
	if extra {
		return "", errors.New("load universe contains additional retained feedback authors")
	}
	for _, table := range []string{"ua_intent", "ua_intent_delivery", "ua_outcome", "ua_eligibility_day", "ua_coverage_day", "ua_ingest_day"} {
		var populated bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+pgx.Identifier{schema, table}.Sanitize()+`)`).Scan(&populated); err != nil {
			return "", err
		}
		if populated {
			return "", errors.New("load target tables must be empty; no seed retry/upsert")
		}
	}
	return schema, nil
}

type uaLoadCopySource struct {
	ctx                 context.Context
	start, total, index int64
	row                 func(int64) ([]any, error)
	err                 error
}

func (s *uaLoadCopySource) Next() bool {
	if s.err != nil || s.index >= s.total {
		return false
	}
	if err := s.ctx.Err(); err != nil {
		s.err = err
		return false
	}
	s.index++
	return true
}
func (s *uaLoadCopySource) Values() ([]any, error) {
	values, err := s.row(s.start + s.index - 1)
	if err != nil {
		s.err = err
	}
	return values, err
}
func (s *uaLoadCopySource) Err() error { return s.err }
func uaLoadCopyChunk(ctx context.Context, pool *pgxpool.Pool, schema, table string, columns []string, source *uaLoadCopySource) (int64, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	n, err := tx.CopyFrom(ctx, pgx.Identifier{schema, table}, columns, source)
	if err != nil {
		return 0, err
	}
	if n != source.total {
		return 0, errors.New("load COPY count mismatch")
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return n, nil
}

// seedUALoad writes only six projection/quota tables in a caller-owned disposable
// schema. Historical inputs are explicit synthetic truth, never current-role backfill.
// Every COPY transaction streams at most10000rows; partial failure requires caller cleanup.
func seedUALoad(ctx context.Context, pool *pgxpool.Pool, cfg uaLoadSeedConfig) (uaLoadSeedResult, error) {
	if ctx == nil || pool == nil {
		return uaLoadSeedResult{}, errors.New("load seed requires context and caller pool")
	}
	if err := ctx.Err(); err != nil {
		return uaLoadSeedResult{}, err
	}
	p, err := uaLoadPrepare(cfg)
	if err != nil {
		return uaLoadSeedResult{}, err
	}
	schema, err := uaLoadPreflight(ctx, pool, p)
	if err != nil {
		return uaLoadSeedResult{}, fmt.Errorf("load preflight: %w", err)
	}
	var result uaLoadSeedResult
	days := int64(cfg.FullDays + 1)
	tables := []struct {
		name    string
		columns []string
		total   int64
		count   *int64
		row     func(int64) ([]any, error)
	}{
		{"ua_intent", []string{"subject_id", "intent_id", "event_id", "feature", "action", "catalog_version", "stage", "accepted_at", "accepted_day", "cohort_id", "fingerprint", "session_digest", "authz_epoch", "policy_version", "activation_generation", "app_scope", "cohort_version"}, days * int64(cfg.IntentsPerDay), &result.Intents, func(index int64) ([]any, error) {
			i := p.intentIndex(index)
			sub := p.cfg.Subjects[i.subject]
			fp := p.actionFP[i.feature]
			return []any{sub.Eligibility.Authorization.AccountID, uaLoadUUID(i.intent), uaLoadUUID(i.event), string(p.features[i.feature]), string(uaLoadActions[i.feature]), domain.UACatalogVersion, "use", i.accepted, uaLoadDate(p.day(i.day)), cfg.CohortID, fp[:], sub.SessionDigest, sub.Eligibility.Authorization.Epoch, cfg.PolicyVersion, cfg.ActivationGeneration, cfg.AppScope, cfg.CohortVersion}, nil
		}},
		{"ua_intent_delivery", []string{"subject_id", "event_id", "intent_id", "slot"}, days * int64(cfg.IntentsPerDay) * 2, &result.DeliveryRows, func(index int64) ([]any, error) {
			i := p.intentIndex(index / 2)
			slot := int16(index%2 + 1)
			event := p.deliveryEvent(i, slot)
			return []any{p.cfg.Subjects[i.subject].Eligibility.Authorization.AccountID, uaLoadUUID(event), uaLoadUUID(i.intent), slot}, nil
		}},
		{"ua_outcome", []string{"source_identity", "action", "intent_id", "subject_id", "cohort_id", "feature", "kind", "code", "recorded_at", "recorded_day", "source_actor_id", "app_scope", "cohort_version"}, days * int64(cfg.OutcomesPerDay), &result.Outcomes, func(index int64) ([]any, error) {
			o := p.outcome(index)
			actor := p.cfg.Subjects[o.subject].Eligibility.Authorization.AccountID
			var intent, subject, cohort any
			if o.origin != nil {
				intent = uaLoadUUID(o.origin.intent)
				subject = actor
				cohort = cfg.CohortID
			}
			day := int(index / int64(cfg.OutcomesPerDay))
			return []any{o.identity, string(uaLoadActions[o.feature]), intent, subject, cohort, string(p.features[o.feature]), string(o.kind), o.code, o.recorded, uaLoadDate(p.day(day)), actor, cfg.AppScope, cfg.CohortVersion}, nil
		}},
		{"ua_eligibility_day", []string{"day", "subject_id", "feature", "cohort_id", "available", "reason", "policy_version", "catalog_version", "epoch", "fingerprint", "app_scope", "cohort_version"}, days * 800, &result.EligibilityRows, func(index int64) ([]any, error) {
			day, si, fi := int(index/800), int(index/8%100), int(index%8)
			subject := p.cfg.Subjects[si]
			fp := p.eligibilityFP[si]
			return []any{uaLoadDate(p.day(day)), subject.Eligibility.Authorization.AccountID, string(p.features[fi]), cfg.CohortID, true, "available", cfg.PolicyVersion, domain.UACatalogVersion, subject.Eligibility.Authorization.Epoch, fp[:], cfg.AppScope, cfg.CohortVersion}, nil
		}},
		{"ua_coverage_day", []string{"day", "cohort_id", "policy_version", "catalog_version", "gate_complete", "collector_complete", "eligibility_complete", "quota_gap", "erasure_revision", "heartbeat_at", "degraded", "read_gap", "eligibility_gap"}, days, &result.CoverageRows, func(index int64) ([]any, error) {
			heartbeat := p.day(int(index)).Add(12 * time.Hour)
			if int(index) == cfg.FullDays {
				heartbeat = cfg.Now
			}
			return []any{uaLoadDate(p.day(int(index))), cfg.CohortID, cfg.PolicyVersion, domain.UACatalogVersion, true, true, true, false, int64(0), heartbeat, false, false, false}, nil
		}},
		{"ua_ingest_day", []string{"day", "subject_id", "accepted_count", "exhausted"}, days * 101, &result.QuotaRows, func(index int64) ([]any, error) {
			day, si := int(index/101), int(index%101)
			var id int64
			count := cfg.IntentsPerDay
			cap := 100000
			if si > 0 {
				id = p.cfg.Subjects[si-1].Eligibility.Authorization.AccountID
				count = p.count[si-1]
				cap = 2000
			}
			return []any{uaLoadDate(p.day(day)), id, int32(count), count == cap}, nil
		}},
	}
	for _, table := range tables {
		for start := int64(0); start < table.total; start += 10000 {
			if err := ctx.Err(); err != nil {
				return uaLoadSeedResult{}, err
			}
			n := min(int64(10000), table.total-start)
			copied, err := uaLoadCopyChunk(ctx, pool, schema, table.name, table.columns, &uaLoadCopySource{ctx: ctx, start: start, total: n, row: table.row})
			if err != nil {
				return uaLoadSeedResult{}, fmt.Errorf("load COPY %s: %w", table.name, err)
			}
			*table.count += copied
		}
	}
	for si, subject := range p.cfg.Subjects {
		r := uaLoadReplay{SubjectID: subject.Eligibility.Authorization.AccountID}
		for local := 0; local < min(20, p.count[si]); local++ {
			i := p.intent(cfg.FullDays, si, local)
			r.Events = append(r.Events, domain.UAIntentEvent{EventID: i.event, IntentID: i.intent, ActionID: uaLoadActions[i.feature], Stage: domain.UAUse})
		}
		result.Replay = append(result.Replay, r)
	}
	return result, nil
}

func uaLoadPureConfig() uaLoadSeedConfig {
	cfg := uaLoadSeedConfig{Now: time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC), Seed: 0x1234, FullDays: 2, IntentsPerDay: 1600, OutcomesPerDay: 1600, AppScope: "research", CohortID: "synthetic-load", PolicyVersion: "p1", ActivationGeneration: 1}
	for i := 0; i < 100; i++ {
		cfg.Subjects = append(cfg.Subjects, uaLoadSeedSubject{SessionDigest: fmt.Sprintf("%064x", i+1), Eligibility: domain.UAEligibilityInput{Authorization: domain.AuthorizationSnapshot{AccountID: int64(100 - i), Epoch: 1, Active: true, Permissions: []domain.Permission{"wells.read", "telemetry.read", "risks.read", "checks.read", "checks.review", "equipment_passports.read", domain.UATasksSelf}}, Personal: true, Enrolled: true, PolicyApproved: true, Collection: true, VisibleWell: true, Sources: domain.UASourceCapabilities{Wells: true, Telemetry: true, Risks: true, PeriodChecks: true, EquipmentPassport: true, Tasks: true}}})
	}
	return cfg
}
func TestUALoadSeedPureDistribution(t *testing.T) {
	cfg := uaLoadPureConfig()
	p, err := uaLoadPrepare(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p.offset[100] != 1600 || p.count[0] != 32 || p.count[20] != 12 || len(p.cfg.Subjects) != 100 || p.cfg.Subjects[0].Eligibility.Authorization.AccountID != 1 {
		t.Fatal("missing deterministic hot/cold/sorted distribution")
	}
	if cfg.Subjects[0].Eligibility.Authorization.AccountID != 100 {
		t.Fatal("input subjects mutated")
	}
}

func TestUALoadSeedPureIdentitiesBandsAndRates(t *testing.T) {
	cfg := uaLoadPureConfig()
	p, err := uaLoadPrepare(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.uuid(1, 1); got != "00001234-0001-4000-8000-000000000001" {
		t.Fatal("UUID contract changed")
	}
	second, _ := uaLoadPrepare(cfg)
	seen := map[string]bool{}
	appPosts := map[int64]int{}
	accountPosts := map[[2]int64]int{}
	for day := 0; day <= 2; day++ {
		for si := 0; si < 100; si++ {
			mask := uint8(0)
			for local := 0; local < p.count[si]; local++ {
				i := p.intent(day, si, local)
				if i != second.intent(day, si, local) {
					t.Fatal("generator nondeterministic")
				}
				mask |= 1 << i.feature
				for _, id := range []string{i.intent, i.event} {
					if seen[id] {
						t.Fatal("identity collision")
					}
					seen[id] = true
				}
				if i.accepted.After(cfg.Now) || i.accepted.Before(p.day(day)) || !i.accepted.Before(p.day(day).Add(12*time.Hour)) {
					t.Fatal("invalid accepted timestamp")
				}
				if local%20 == 0 {
					minute := i.accepted.Unix() / 60
					appPosts[minute] += 2
					accountPosts[[2]int64{int64(si), minute}] += 2
				}
			}
			if mask != 255 {
				t.Fatal("subject/day did not cover all8features")
			}
		}
	}
	for _, n := range appPosts {
		if n > 1000 {
			t.Fatal("app POST budget infeasible")
		}
	}
	for _, n := range accountPosts {
		if n > 60 {
			t.Fatal("account POST budget infeasible")
		}
	}
	cross, unproven := 0, 0
	terminals := map[string]bool{}
	for index := int64(0); index < 4800; index++ {
		o := p.outcome(index)
		if !reflect.DeepEqual(o, second.outcome(index)) {
			t.Fatal("outcome stream nondeterministic")
		}
		if o.recorded.After(cfg.Now) || o.recorded.Before(p.day(int(index/1600))) {
			t.Fatal("outcome timestamp outsideday")
		}
		if o.origin == nil {
			unproven++
			continue
		}
		if o.origin.subject != o.subject || o.origin.feature != o.feature || o.recorded.Before(o.origin.accepted) {
			t.Fatal("linked outcome lost origin")
		}
		if o.origin.day < int(index/1600) {
			cross++
		}
		if o.feature == 4 && o.recorded.Sub(o.origin.accepted) > 20*time.Minute {
			t.Fatal("period projection outside20m source horizon")
		}
		if o.kind == domain.UAWaiting {
			t.Fatal("synchronous period source produced waiting")
		}
		if terminals[o.origin.intent] {
			t.Fatal("duplicate terminal fact for intent")
		}
		terminals[o.origin.intent] = true
	}
	if cross == 0 || unproven == 0 {
		t.Fatal("outcomes disguised as 1:1 acceptance stream")
	}
	for si := 0; si < 100; si += 10 {
		for day := 0; day <= 2; day++ {
			if terminals[p.intent(day, si, 0).intent] {
				t.Fatal("unknown use got terminal")
			}
		}
	}
	literal := []byte(`{"Catalog":"ua-catalog-v1","Action":"wells.export","Stage":"use"}`)
	fp := sha256.Sum256(literal)
	if p.actionFP[0] != fp {
		t.Fatal("fingerprint casing/order changed")
	}
	// Validate max-profile quotas without enumerating or seeding the full profile.
	cfg.FullDays = 90
	cfg.IntentsPerDay = 100000
	cfg.OutcomesPerDay = 100000
	full, err := uaLoadPrepare(cfg)
	if err != nil || full.count[0] != 2000 || full.count[20] != 750 || full.offset[100] != 100000 {
		t.Fatal("fixed100subject quota distribution invalid")
	}
}
func TestUALoadSeedPureRejectsInvalidTruth(t *testing.T) {
	cases := map[string]func(*uaLoadSeedConfig){
		"subjects": func(c *uaLoadSeedConfig) { c.Subjects = c.Subjects[:99] }, "duplicate": func(c *uaLoadSeedConfig) {
			c.Subjects[1].Eligibility.Authorization.AccountID = c.Subjects[0].Eligibility.Authorization.AccountID
		},
		"epoch": func(c *uaLoadSeedConfig) { c.Subjects[0].Eligibility.Authorization.Epoch = 0 }, "inactive": func(c *uaLoadSeedConfig) { c.Subjects[0].Eligibility.Authorization.Active = false }, "eligibility": func(c *uaLoadSeedConfig) { c.Subjects[0].Eligibility.VisibleWell = false },
		"periodgate": func(c *uaLoadSeedConfig) { c.Subjects[0].Eligibility.Sources.PeriodChecks = false }, "periodpermission": func(c *uaLoadSeedConfig) {
			c.Subjects[0].Eligibility.Authorization.Permissions = []domain.Permission{domain.UATasksSelf}
		},
		"digest": func(c *uaLoadSeedConfig) { c.Subjects[0].SessionDigest = strings.Repeat("A", 64) }, "fulldays": func(c *uaLoadSeedConfig) { c.FullDays = 91 }, "fewdays": func(c *uaLoadSeedConfig) { c.FullDays = 1 }, "density": func(c *uaLoadSeedConfig) { c.IntentsPerDay = 1601 }, "lowdensity": func(c *uaLoadSeedConfig) { c.IntentsPerDay = 1200 }, "quota": func(c *uaLoadSeedConfig) { c.IntentsPerDay = 100400 }, "outcomes": func(c *uaLoadSeedConfig) { c.OutcomesPerDay = 0 }, "clock": func(c *uaLoadSeedConfig) { c.Now = c.Now.Add(-time.Hour) }, "zone": func(c *uaLoadSeedConfig) { c.Now = c.Now.In(time.FixedZone("east", 3600)) }, "generation": func(c *uaLoadSeedConfig) { c.ActivationGeneration = 0 }, "policy": func(c *uaLoadSeedConfig) { c.PolicyVersion = "" }, "cohort": func(c *uaLoadSeedConfig) { c.CohortID = "" }, "app": func(c *uaLoadSeedConfig) { c.AppScope = "cohort" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := uaLoadPureConfig()
			mutate(&cfg)
			if _, err := uaLoadPrepare(cfg); err == nil {
				t.Fatal("invalid synthetictruth accepted")
			}
		})
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	source := &uaLoadCopySource{ctx: canceled, total: 10000, row: func(int64) ([]any, error) { t.Fatal("canceled COPY generated row"); return nil, nil }}
	if source.Next() || !errors.Is(source.Err(), context.Canceled) {
		t.Fatal("COPY ignored cancellation")
	}
}

// TestUALoadSeedPGTiny catches omitted COPY rows, misbound metadata, coupled
// subject/feature distributions and outcomes that collapse into a 1:1 stream.
// This is a projection fixture check, not evidence of actual Q1 execution.
func TestUALoadSeedPGTiny(t *testing.T) {
	pool := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg := uaLoadPureConfig()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	var role int64
	if err := pool.QueryRow(ctx, `INSERT INTO auth_role(name) VALUES('synthetic UA load') RETURNING id`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, len(cfg.Subjects[0].Eligibility.Authorization.Permissions))
	for i, key := range cfg.Subjects[0].Eligibility.Authorization.Permissions {
		keys[i] = string(key)
	}
	exec(`INSERT INTO auth_role_permission(role_id,permission_key) SELECT $1,k FROM unnest($2::text[]) k`, role, keys)
	oldest := cfg.Now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -2)
	for i := range cfg.Subjects {
		subject := &cfg.Subjects[i]
		if err := pool.QueryRow(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope,authz_epoch) VALUES($1,'Synthetic load','unused','viewer','{"funds":["operational"]}',1) RETURNING id`, fmt.Sprintf("ua-load-%03d", i)).Scan(&subject.Eligibility.Authorization.AccountID); err != nil {
			t.Fatal(err)
		}
		id := subject.Eligibility.Authorization.AccountID
		exec(`INSERT INTO auth_user_role(user_id,role_id) VALUES($1,$2)`, id, role)
		exec(`INSERT INTO auth_session(token_hash,user_id,authz_epoch,created_at,expires_at) VALUES($1,$2,1,$3,$4)`, subject.SessionDigest, id, oldest, cfg.Now.Add(time.Hour))
		exec(`INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from) VALUES($1,$2,$3,$4,$5)`, id, cfg.CohortID, cfg.AppScope, cfg.CohortVersion, oldest)
		exec(`INSERT INTO ua_policy_notice(subject_id,policy_version,acknowledged_at) VALUES($1,$2,$3)`, id, cfg.PolicyVersion, oldest)
	}
	// All caller changes are confined to this synthetic schema and its accounts.
	exec(`UPDATE ua_activation SET generation=$1,policy_approved=true,policy_version=$2,restore_ready=true,collection=true,tasks=true,cutoff_at=$3`, cfg.ActivationGeneration, cfg.PolicyVersion, oldest)
	bad := cfg
	bad.Subjects = slices.Clone(cfg.Subjects)
	bad.Subjects[0].SessionDigest = strings.Repeat("f", 64)
	if _, err := seedUALoad(ctx, pool, bad); err == nil {
		t.Fatal("accepted caller session mismatch")
	}
	result, err := seedUALoad(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if result.Intents != 4800 || result.DeliveryRows != 9600 || result.Outcomes != 4800 || result.EligibilityRows != 2400 || result.CoverageRows != 3 || result.QuotaRows != 303 {
		t.Fatalf("wrong COPY receipts: %+v", result)
	}
	for _, check := range []struct {
		name, query string
		want        int64
	}{
		{"intents", `SELECT count(*) FROM ua_intent`, 4800},
		{"deliveries", `SELECT count(*) FROM ua_intent_delivery`, 9600},
		{"outcomes", `SELECT count(*) FROM ua_outcome`, 4800},
		{"eligibility", `SELECT count(*) FROM ua_eligibility_day`, 2400},
		{"coverage", `SELECT count(*) FROM ua_coverage_day`, 3},
		{"quotas", `SELECT count(*) FROM ua_ingest_day`, 303},
		{"subject/day all features", `SELECT count(*) FROM (SELECT subject_id,accepted_day FROM ua_intent GROUP BY 1,2 HAVING count(DISTINCT feature)=8) g`, 300},
		{"hot subject/days", `SELECT count(*) FROM (SELECT subject_id,accepted_day FROM ua_intent GROUP BY 1,2 HAVING count(*)=32) g`, 60},
		{"cold subject/days", `SELECT count(*) FROM (SELECT subject_id,accepted_day FROM ua_intent GROUP BY 1,2 HAVING count(*)=12) g`, 240},
		{"source header second alias", `SELECT count(*) FROM ua_intent i JOIN ua_intent_delivery d USING(subject_id,intent_id) WHERE d.slot=2 AND d.event_id=i.intent_id`, 4800},
		{"two valid slots", `SELECT count(*) FROM (SELECT i.subject_id,i.intent_id FROM ua_intent i JOIN ua_intent_delivery d USING(subject_id,intent_id) GROUP BY i.subject_id,i.intent_id,i.event_id HAVING count(*)=2 AND count(DISTINCT d.event_id)=2 AND bool_or(d.slot=1 AND d.event_id=i.event_id) AND bool_or(d.slot=2 AND d.event_id<>i.event_id)) g`, 4800},
		{"metadata mismatch", `SELECT count(*) FROM ua_intent i LEFT JOIN auth_session s ON s.token_hash=i.session_digest AND s.user_id=i.subject_id AND s.authz_epoch=i.authz_epoch LEFT JOIN ua_enrollment e ON e.subject_id=i.subject_id AND e.cohort_id=i.cohort_id AND e.app_scope=i.app_scope AND e.cohort_version=i.cohort_version WHERE s.user_id IS NULL OR e.subject_id IS NULL OR i.authz_epoch<>1 OR i.activation_generation<>1 OR i.policy_version<>'p1' OR i.catalog_version<>'ua-catalog-v1' OR i.stage<>'use'`, 0},
		{"counter mismatch", `WITH actual AS(SELECT accepted_day AS day,subject_id,count(*) AS n FROM ua_intent GROUP BY 1,2 UNION ALL SELECT accepted_day,0,count(*) FROM ua_intent GROUP BY 1) SELECT count(*) FROM actual a FULL JOIN ua_ingest_day q USING(day,subject_id) WHERE a.n IS DISTINCT FROM q.accepted_count::bigint OR q.exhausted`, 0},
		{"period source horizon", `SELECT count(*) FROM ua_outcome o JOIN ua_intent i USING(subject_id,intent_id) WHERE o.action='checks.submit_period' AND o.recorded_at>i.accepted_at+interval '20 minutes'`, 0},
		{"outcome date mismatch", `SELECT count(*) FROM ua_outcome WHERE recorded_day<>(recorded_at AT TIME ZONE 'UTC')::date`, 0},
		{"linked outcome mismatch", `SELECT count(*) FROM ua_outcome o LEFT JOIN ua_intent i USING(subject_id,intent_id) WHERE o.intent_id IS NOT NULL AND (i.intent_id IS NULL OR o.source_actor_id<>i.subject_id OR o.action<>i.action OR o.feature<>i.feature OR o.cohort_id<>i.cohort_id OR o.app_scope<>i.app_scope OR o.cohort_version<>i.cohort_version OR o.recorded_at<i.accepted_at)`, 0},
		{"coverage gaps", `SELECT count(*) FROM ua_coverage_day WHERE NOT(gate_complete AND collector_complete AND eligibility_complete) OR quota_gap OR degraded OR read_gap OR eligibility_gap OR erasure_revision<>0 OR policy_version<>'p1' OR catalog_version<>'ua-catalog-v1' OR cohort_id<>'synthetic-load'`, 0},
		{"unexpected rate state", `SELECT count(*) FROM ua_ingest_rate`, 0},
	} {
		var got int64
		if err := pool.QueryRow(ctx, check.query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", check.name, err)
		}
		if got != check.want {
			t.Fatalf("%s: got %d want %d", check.name, got, check.want)
		}
	}
	for _, check := range []struct{ name, query string }{
		{"cross-day linked outcome", `SELECT EXISTS(SELECT 1 FROM ua_outcome o JOIN ua_intent i USING(subject_id,intent_id) WHERE o.recorded_day>i.accepted_day)`},
		{"use without terminal outcome", `SELECT EXISTS(SELECT 1 FROM ua_intent i WHERE NOT EXISTS(SELECT 1 FROM ua_outcome o WHERE o.subject_id=i.subject_id AND o.intent_id=i.intent_id AND o.kind NOT IN('waiting','unknown')))`},
		{"no fabricated waiting", `SELECT NOT EXISTS(SELECT 1 FROM ua_outcome WHERE kind='waiting')`},
		{"nullable attribution with known source actor", `SELECT EXISTS(SELECT 1 FROM ua_outcome o JOIN auth_user u ON u.id=o.source_actor_id WHERE o.intent_id IS NULL AND o.subject_id IS NULL AND o.cohort_id IS NULL)`},
	} {
		var got bool
		if err := pool.QueryRow(ctx, check.query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", check.name, err)
		}
		if !got {
			t.Fatal(check.name)
		}
	}

	// Expose actual report-query load instead of treating nullable rows as cohort facts.
	rows, err := pool.Query(ctx, `SELECT feature,kind,count(*) FILTER(WHERE cohort_id=$1),count(*) FILTER(WHERE cohort_id IS NULL) FROM ua_outcome GROUP BY feature,kind ORDER BY feature,kind`, cfg.CohortID)
	if err != nil {
		t.Fatal(err)
	}
	var attributed, unproven int64
	for rows.Next() {
		var feature, kind string
		var linked, nullable int64
		if err := rows.Scan(&feature, &kind, &linked, &nullable); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		attributed += linked
		unproven += nullable
		t.Logf("outcomes feature=%s kind=%s target_cohort=%d nullable=%d", feature, kind, linked, nullable)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("outcomes total target_cohort=%d nullable=%d", attributed, unproven)
	if attributed*100 < 95*4800 || unproven == 0 || attributed+unproven != 4800 {
		t.Fatal("vacuous outcome attribution")
	}
	var contributingFeatures int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM(SELECT feature FROM ua_outcome WHERE cohort_id=$1 GROUP BY feature HAVING count(DISTINCT subject_id)>=5 AND count(*)>=5) g`, cfg.CohortID).Scan(&contributingFeatures); err != nil || contributingFeatures != 8 {
		t.Fatal("missing nonvacuous feature contributors", contributingFeatures, err)
	}
	var repeated int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM(SELECT subject_id FROM ua_outcome WHERE cohort_id=$1 GROUP BY subject_id HAVING count(DISTINCT recorded_day)=3) g`, cfg.CohortID).Scan(&repeated); err != nil || repeated != 100 {
		t.Fatal("outcome authors not repeated across all days", repeated, err)
	}
	var invalid int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ua_intent WHERE accepted_day<>(accepted_at AT TIME ZONE 'UTC')::date OR accepted_at<$1 OR accepted_at>$2`, oldest, cfg.Now).Scan(&invalid); err != nil || invalid != 0 {
		t.Fatal("intent timestamps", invalid, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ua_outcome WHERE recorded_at<$1 OR recorded_at>$2`, oldest, cfg.Now).Scan(&invalid); err != nil || invalid != 0 {
		t.Fatal("outcome timestamps", invalid, err)
	}
	for fi, action := range uaLoadActions {
		raw, err := json.Marshal(struct {
			Catalog string
			Action  domain.UAActionID
			Stage   domain.UAStage
		}{domain.UACatalogVersion, action, domain.UAUse})
		if err != nil {
			t.Fatal(err)
		}
		fp := sha256.Sum256(raw)
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM ua_intent WHERE action=$1 AND fingerprint<>$2`, string(action), fp[:]).Scan(&invalid); err != nil || invalid != 0 {
			t.Fatal("action fingerprint", fi, invalid, err)
		}
	}
	for _, subject := range cfg.Subjects {
		raw, err := json.Marshal(subject.Eligibility)
		if err != nil {
			t.Fatal(err)
		}
		fp := sha256.Sum256(raw)
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM ua_eligibility_day WHERE subject_id=$1 AND (fingerprint<>$2 OR epoch<>1 OR NOT available OR reason<>'available' OR cohort_id<>$3 OR policy_version<>$4 OR catalog_version<>$5 OR app_scope<>$6 OR cohort_version<>$7)`, subject.Eligibility.Authorization.AccountID, fp[:], cfg.CohortID, cfg.PolicyVersion, domain.UACatalogVersion, cfg.AppScope, cfg.CohortVersion).Scan(&invalid); err != nil || invalid != 0 {
			t.Fatal("eligibility fingerprint/metadata", invalid, err)
		}
	}
	if len(result.Replay) != 100 {
		t.Fatal("missing replay subjects")
	}
	for _, replay := range result.Replay {
		if len(replay.Events) < 1 || len(replay.Events) > 20 {
			t.Fatal("unbounded/empty replay")
		}
		for _, event := range replay.Events {
			var exists bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_intent i JOIN ua_intent_delivery d USING(subject_id,intent_id) WHERE i.subject_id=$1 AND i.intent_id=$2 AND d.event_id=$3 AND d.slot=1 AND i.action=$4 AND i.stage=$5 AND i.accepted_day=$6)`, replay.SubjectID, event.IntentID, event.EventID, string(event.ActionID), string(event.Stage), cfg.Now.UTC().Truncate(24*time.Hour)).Scan(&exists); err != nil || !exists {
				t.Fatal("replay identity", exists, err)
			}
		}
	}
	if _, err := seedUALoad(ctx, pool, cfg); err == nil {
		t.Fatal("accepted populated target")
	}
}

func TestUALoadSeedPureOutcomeCoverage(t *testing.T) {
	for _, full := range []bool{true, false} {
		cfg := uaLoadPureConfig()
		if full {
			cfg.FullDays = 90
			cfg.IntentsPerDay = 100000
			cfg.OutcomesPerDay = 100000
		}
		p, err := uaLoadPrepare(cfg)
		if err != nil {
			t.Fatal(err)
		}

		// Exact count from bounded subject/day capacities; inspect only the explicit
		// 1/257 unprovable positions, not the millions of ordinary outcome rows.
		var capacityNull int64
		for day := 0; day <= cfg.FullDays; day++ {
			for si := 0; si < 100; si++ {
				lo := cfg.OutcomesPerDay * p.offset[si] / cfg.IntentsPerDay
				hi := cfg.OutcomesPerDay * p.offset[si+1] / cfg.IntentsPerDay
				cap := p.outcomeSlots(day, si, p.count[si])
				if p.lateOutcome(day, si) {
					cap++
				}
				valid := min(cap, hi-lo)
				capacityNull += int64(hi - lo - valid)
				begin := int64(day*cfg.OutcomesPerDay + lo)
				stop := begin + int64(valid)
				for index := begin + (256-begin%257+257)%257; index < stop; index += 257 {
					if p.outcome(index).origin == nil {
						capacityNull++
					}
				}
			}
		}
		expectedRows := int64((cfg.FullDays + 1) * cfg.OutcomesPerDay)
		if (expectedRows-capacityNull)*100 < 95*expectedRows {
			t.Fatalf("full=%t arithmetic target coverage %d/%d", full, expectedRows-capacityNull, expectedRows)
		}
		t.Logf("full=%t exact arithmetic outcome rows target_cohort=%d nullable=%d", full, expectedRows-capacityNull, capacityNull)
		if !full {
			var actualNull int64
			for index := int64(0); index < 4800; index++ {
				if p.outcome(index).origin == nil {
					actualNull++
				}
			}
			if actualNull != capacityNull {
				t.Fatal("tiny arithmetic disagreement", actualNull, capacityNull)
			}
		}
		linked, total := 0, 0
		bands := [3][8]map[int]bool{}
		for bi := range bands {
			for fi := range bands[bi] {
				bands[bi][fi] = map[int]bool{}
			}
		}
		authors := [8]map[int]bool{}
		for fi := range authors {
			authors[fi] = map[int]bool{}
		}
		// Bounded stratification covers every day/subject interval without enumerating 9.1m rows.
		for day := 0; day <= cfg.FullDays; day++ {
			for si := 0; si < 100; si++ {
				lo := int64(cfg.OutcomesPerDay * p.offset[si] / cfg.IntentsPerDay)
				hi := int64(cfg.OutcomesPerDay * p.offset[si+1] / cfg.IntentsPerDay)
				for sample := int64(0); sample < min(int64(20), hi-lo); sample++ {
					index := int64(day*cfg.OutcomesPerDay) + lo + sample*(hi-lo)/min(int64(20), hi-lo)
					o := p.outcome(index)
					total++
					if o.origin != nil {
						linked++
						authors[o.feature][o.subject] = true
						for bi, window := range []int{7, 28, 90} {
							if day >= cfg.FullDays-window && day < cfg.FullDays {
								bands[bi][o.feature][o.subject] = true
							}
						}
					}
				}
			}
		}
		if linked*100 < 95*total {
			t.Fatalf("full=%t target-cohort outcome coverage %d/%d below95%%", full, linked, total)
		}
		for fi, a := range authors {
			if len(a) < 5 {
				t.Fatalf("full=%t feature=%d contributing authors=%d", full, fi, len(a))
			}
		}
		if full {
			for bi := range bands {
				for fi := range bands[bi] {
					if len(bands[bi][fi]) < 5 {
						t.Fatalf("band=%d feature=%d contributing authors=%d", bi, fi, len(bands[bi][fi]))
					}
				}
			}
		}
	}
}

func TestUALoadSeedPureIndependentOutcomeCount(t *testing.T) {
	cfg := uaLoadPureConfig()
	cfg.OutcomesPerDay = 1631 // independent, neither equal to intents nor divisible by8
	p, err := uaLoadPrepare(cfg)
	if err != nil {
		t.Fatal(err)
	}
	terminal := map[string]bool{}
	for index := int64(0); index < int64(3*1631); index++ {
		o := p.outcome(index)
		if o.recorded.After(cfg.Now) || o.recorded.Before(p.day(int(index/1631))) {
			t.Fatal("independent stream timestamp")
		}
		if o.origin == nil || o.kind == domain.UAWaiting {
			continue
		}
		if terminal[o.origin.intent] {
			t.Fatal("independent count duplicated terminal fact")
		}
		terminal[o.origin.intent] = true
	}
	if len(terminal) == 0 {
		t.Fatal("independent count lost linked facts")
	}
}

func TestUALoadSeedPurePeriodTruthWithoutFilePolicy(t *testing.T) {
	cfg := uaLoadPureConfig()
	for i := range cfg.Subjects {
		cfg.Subjects[i].Eligibility.Sources.FileChecks = false
	}
	p, err := uaLoadPrepare(cfg)
	if err != nil {
		t.Fatal("100-author period truth rejected", err)
	}
	if uaLoadActions[4] != "checks.submit_period" {
		t.Fatal("load depends on capped file policy")
	}
	for i := int64(0); i < 4800; i++ {
		if p.outcome(i).kind == domain.UAWaiting {
			t.Fatal("synchronous period source manufactured Q1 waiting")
		}
	}
}

func (p *uaLoadPrepared) deliveryEvent(i uaLoadIntent, slot int16) string {
	if slot == 2 {
		return i.intent
	}
	return i.event
}
func TestUALoadSeedPureSecondAliasMatchesSourceHeader(t *testing.T) {
	p, e := uaLoadPrepare(uaLoadPureConfig())
	if e != nil {
		t.Fatal(e)
	}
	i := p.intent(0, 0, 0)
	if p.deliveryEvent(i, 2) != i.intent || p.deliveryEvent(i, 1) == i.intent {
		t.Fatal("source header EventID=IntentID requires its existing second alias")
	}
}
