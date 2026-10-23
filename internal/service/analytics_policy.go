package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// AnalyticsPolicy resolves server identity; a missing principal is never legacy.
type AnalyticsPolicy struct {
	Enabled bool
	Legacy  bool
	Scope   FundScope
}

func (a AnalyticsPolicy) Resolve(ctx context.Context) (domain.AnalyticsAccess, error) {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok {
		return domain.AnalyticsAccess{}, domain.NewError(domain.Unauthorized, "Войдите в систему")
	}
	out := domain.AnalyticsAccess{Principal: p, Scope: p.Scope, DisabledReasons: []string{}}
	switch {
	case a.Legacy && p.Mechanism == "legacy" && !p.Authenticated && p.AccountID == nil && p.Role == "admin":
		out.Namespace = "legacy_workspace"
	case !a.Legacy && p.Authenticated && p.Mechanism == "session" && p.AccountID != nil && *p.AccountID > 0:
		out.Namespace = "account"
		id := *p.AccountID
		out.OwnerAccountID = &id
	default:
		return out, domain.NewError(domain.Unauthorized, "Войдите в систему")
	}
	out.Enabled = a.Enabled && (p.Role == "admin" || p.Role == "technologist")
	if !a.Enabled {
		out.DisabledReasons = append(out.DisabledReasons, "builder_disabled")
	}
	if p.Role != "admin" && p.Role != "technologist" {
		out.DisabledReasons = append(out.DisabledReasons, "role_not_supported")
	}
	out.CanCreate = out.Enabled
	out.CanRead = out.Enabled
	out.CanEdit = out.Enabled
	out.CanDelete = out.Enabled
	out.CanPreview = out.Enabled
	out.CanQuery = out.Enabled
	out.Scope.Funds = slices.Clone(p.Scope.Funds)
	if p.Scope.NGDUs != nil {
		v := slices.Clone(*p.Scope.NGDUs)
		out.Scope.NGDUs = &v
	}
	if p.Scope.Departments != nil {
		v := slices.Clone(*p.Scope.Departments)
		out.Scope.Departments = &v
	}
	if a.Scope != nil {
		c, w, err := a.Scope.Members(ctx)
		if err != nil {
			return domain.AnalyticsAccess{}, err
		}
		out.CohortVersion = c.Version
		out.WellIDs = []int64{}
		for _, v := range w {
			if p.Allows(v) {
				out.WellIDs = append(out.WellIDs, v.ID)
			}
		}
		slices.Sort(out.WellIDs)
	}
	raw, err := json.Marshal(struct {
		Principal domain.Principal
		Scope     domain.AccessScope
		Wells     []int64
		Version   string
		Namespace string
	}{p, out.Scope, out.WellIDs, out.CohortVersion, out.Namespace})
	if err != nil {
		return domain.AnalyticsAccess{}, err
	}
	sum := sha256.Sum256(raw)
	out.ScopeRevision = hex.EncodeToString(sum[:])
	return out, nil
}
