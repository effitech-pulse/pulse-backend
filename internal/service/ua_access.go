package service

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UAAccess struct {
	contextResolver UAContextResolver
	store           UAAccessStore
	authMode        string
	scope           FundScope
	policy          domain.UAPolicy
	now             func() time.Time
	cursorKey       []byte
}

func NewUAAccess(store UAAccessStore, opts UAOptions) (*UAAccess, error) {
	if store == nil || (opts.AuthMode != "local" && opts.AuthMode != "legacy") {
		return nil, fmt.Errorf("UA requires store and auth mode")
	}
	if e := opts.Policy.Validate(); e != nil {
		return nil, e
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if len(opts.CursorKey) != 0 && len(opts.CursorKey) != 32 {
		return nil, fmt.Errorf("UA cursor key must have 32 bytes")
	}
	key := append([]byte(nil), opts.CursorKey...)
	if len(key) == 0 {
		key = make([]byte, 32)
		if _, e := rand.Read(key); e != nil {
			return nil, e
		}
	}
	return &UAAccess{contextResolver: opts.ContextResolver, store: store, authMode: opts.AuthMode, scope: opts.Scope, policy: opts.Policy, now: opts.Now, cursorKey: key}, nil
}
func (s *UAAccess) readScope(ctx context.Context) (domain.UAScope, error) {
	p, ok := domain.CurrentPrincipal(ctx)
	out := domain.UAScope{Principal: p, AppScope: "research", PolicyVersion: s.policy.Version}
	out.SessionDigest = domain.CurrentUASessionDigest(ctx)
	if s.authMode != "local" || p.CompatibilityAuthority() || !ok || !domain.RBACEnforced(ctx) || !p.Authenticated || p.Mechanism != "session" || p.AccountID == nil || *p.AccountID <= 0 || p.Authorization == nil || p.Authorization.AccountID != *p.AccountID {
		return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	out.Now = s.now().UTC()
	if s.scope != nil {
		c, wells, e := s.scope.Members(ctx)
		if e != nil {
			return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
		}
		out.AppScope = "cohort"
		out.CohortVersion = c.Version
		out.ActiveCohortVersion = c.Version
		out.WellIDs = make([]int64, 0, len(wells))
		for _, w := range wells {
			out.WellIDs = append(out.WellIDs, w.ID)
		}
		if s.contextResolver != nil {
			resolved, e := s.contextResolver.ResolveStandSeedUAContext(ctx, c.Version, *p.AccountID)
			if e != nil {
				return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
			}
			if resolved.AppScope != "cohort" || resolved.ActiveCohortVersion != c.Version || resolved.CohortVersion == "" {
				return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
			}
			out.CohortVersion = resolved.CohortVersion
			out.WellIDs = resolved.WellIDs
		}

	}
	return out, nil
}
func (s *UAAccess) state(ctx context.Context) (domain.UAScope, domain.UAAccessState, error) {
	scope, e := s.readScope(ctx)
	if e != nil {
		return scope, domain.UAAccessState{}, e
	}
	v, e := s.store.UAAccessState(ctx, scope)
	if e != nil {
		return scope, v, e
	}
	if !v.Activation.RestoreReady {
		return scope, v, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return scope, v, nil
}
func (s *UAAccess) Capabilities(ctx context.Context) (domain.UACapabilities, error) {
	scope, v, e := s.state(ctx)
	if e != nil {
		return domain.UACapabilities{}, e
	}
	a := v.Activation
	version := s.policy.Version
	if version == "" {
		version = "off"
	}
	notice := s.policy.Approved && v.AcknowledgedAt == nil
	gate := func(on bool, p domain.Permission, needsNotice bool) domain.UAGate {
		reason := "enabled"
		if !on || !s.policy.Approved || !a.PolicyApproved || a.PolicyVersion != s.policy.Version || a.CatalogVersion != domain.UACatalogVersion {
			reason = "feature_off"
		} else if v.Authorization.Require(p) != nil {
			reason = "permission_required"
		} else if needsNotice && notice {
			reason = "notice_required"
		}
		return domain.UAGate{Enabled: reason == "enabled", Reason: reason}
	}
	out := domain.UACapabilities{SchemaVersion: "ua-v1", CatalogVersion: domain.UACatalogVersion, PolicyVersion: version, Generation: strconv.FormatInt(a.Generation, 10), Timezone: domain.UATimezone, Retention: domain.DefaultUARetention(), WindowsDays: []int{7, 28, 90}, DefaultWindowDays: 28}
	out.Tasks = gate(a.Tasks, domain.UATasksSelf, true)
	out.SelfHistory = gate(a.SelfHistory, domain.UAResultsSelfRead, false)
	out.SelfUsage = gate(a.Collection, domain.UAUsageSelfRead, false)
	out.ManagerWork = gate(a.Tasks, domain.UAWorkEmployeeRead, false)
	out.ManagerUsage = gate(a.ManagerUsage, domain.UAUsageEmployeeRead, false)
	out.Product = gate(a.Product, domain.UAProductRead, false)
	out.Feedback = gate(a.Feedback, domain.UAFeedbackSubmit, false)
	has := func(p domain.Permission) bool {
		for _, key := range v.EmployeePermissions {
			if key == p {
				return true
			}
		}
		return false
	}
	for _, x := range []struct {
		gate *domain.UAGate
		p    domain.Permission
	}{{&out.ManagerWork, domain.UAWorkEmployeeRead}, {&out.ManagerUsage, domain.UAUsageEmployeeRead}} {
		if x.gate.Enabled && !has(x.p) {
			*x.gate = domain.UAGate{Reason: "permission_required"}
		}
	}
	out.CanCreatePersonal = out.Tasks.Enabled
	out.CanManageTasks = gate(a.Tasks, domain.UATasksEmployeeManage, true).Enabled && has(domain.UATasksEmployeeManage)
	out.CanReadEmployeeResults = out.ManagerWork.Enabled
	out.CanReadEmployeeUsage = out.ManagerUsage.Enabled
	out.Notice = domain.UANoticeState{Required: notice, Version: version}
	if v.AcknowledgedAt != nil {
		t := domain.UATimestamp(*v.AcknowledgedAt)
		out.Notice.AcknowledgedAt = &t
	}
	out.Collection = domain.UACollectionCapability{Reason: "feature_off"}
	if a.Collection && s.policy.Approved && a.PolicyApproved && a.PolicyVersion == s.policy.Version && a.CatalogVersion == domain.UACatalogVersion {
		out.Collection.Reason = "not_enrolled"
		if v.Enrolled {
			if notice {
				out.Collection.Reason = "notice_required"
			} else {
				if !v.SessionVerified || scope.SessionDigest == "" {
					return domain.UACapabilities{}, domain.UAErrorf(domain.Unauthorized, "session_expired")
				}
				expires := time.Unix(scope.Now.Unix(), 0).UTC().Add(15 * time.Minute)
				token, e := sealUACollectionToken(s.cursorKey, domain.UACollectionToken{Purpose: "collection", SubjectID: *scope.Principal.AccountID, SessionDigest: scope.SessionDigest, Epoch: v.Authorization.Epoch, PolicyVersion: s.policy.Version, Generation: a.Generation, AppScope: scope.AppScope, CohortVersion: scope.CohortVersion, CohortID: v.CohortID, IssuedAt: scope.Now.Unix(), ExpiresAt: expires.Unix()})
				if e != nil {
					return domain.UACapabilities{}, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
				}
				at := domain.UATimestamp(expires)
				out.Collection = domain.UACollectionCapability{Enabled: true, Reason: "enabled", Token: &token, TokenExpiresAt: &at}
			}
		}
	}
	return out, nil
}
func (s *UAAccess) Policy(ctx context.Context) (domain.UAPolicyView, error) {
	if _, _, e := s.state(ctx); e != nil {
		return domain.UAPolicyView{}, e
	}
	p := s.policy
	if !p.Approved {
		p = domain.UAPolicy{Version: "off", Purpose: "Функции UA и сбор использования выключены.", EmployeeRecipients: []string{}, NoticeText: "Сбор использования выключен."}
	}
	return domain.UAPolicyView{Version: p.Version, Purpose: p.Purpose, CatalogVersion: domain.UACatalogVersion, EmployeeRecipients: append([]string{}, p.EmployeeRecipients...), Retention: domain.DefaultUARetention(), ContactText: p.ContactText, NoticeText: p.NoticeText}, nil
}
func (s *UAAccess) AcknowledgeNotice(ctx context.Context, in domain.UANoticeInput) (domain.UANoticeReceipt, error) {
	scope, _, e := s.state(ctx)
	if e != nil {
		return domain.UANoticeReceipt{}, e
	}
	if !s.policy.Approved || in.PolicyVersion != s.policy.Version || !uaUUID(in.RequestID) {
		return domain.UANoticeReceipt{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return s.store.UAAcknowledgeNotice(ctx, scope, in)
}
func uaUUID(s string) bool {
	if len(s) != 36 || s[14] != '4' || !containsByte("89ab", s[19]) {
		return false
	}
	for i, c := range []byte(s) {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !containsByte("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
func containsByte(s string, b byte) bool {
	for i := range s {
		if s[i] == b {
			return true
		}
	}
	return false
}
