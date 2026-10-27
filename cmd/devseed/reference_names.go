package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type referenceRename struct {
	Kind          domain.ReferenceKind
	ID            int64
	Before, After string
}
type referenceNamesResult struct {
	Target   string `json:"target_id"`
	Renamed  int    `json:"renamed"`
	Replayed int    `json:"replayed"`
}
type referenceNameReceipt struct {
	Target       string               `json:"target_id"`
	Kind         domain.ReferenceKind `json:"kind"`
	ID           int64                `json:"id"`
	ObservedName string               `json:"observed_name"`
	ResultName   string               `json:"result_name"`
	Updated      bool                 `json:"updated"`
}

func referenceNames() []referenceRename {
	out := make([]referenceRename, 0, 8)
	for _, id := range []int64{9101, 9102} {
		out = append(out, referenceRename{domain.NGDUReference, id, fmt.Sprintf("ДЕМО НГДУ %d", id), fmt.Sprintf("НГДУ %d", id)})
	}
	for _, id := range []int64{9111, 9112, 9113, 9121, 9122, 9123} {
		out = append(out, referenceRename{domain.DepartmentReference, id, fmt.Sprintf("ДЕМО ЦДНГ %d", id), fmt.Sprintf("ЦДНГ %d", id)})
	}
	return out
}

// existingDevCredentials открывает только уже существующий regular0600 файл.
func existingDevCredentials(path string, p domain.DevSeedPlan) ([]domain.DevCredential, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("absolute existing credentials-out required")
	}
	fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, fmt.Errorf("existing private credential file required")
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("credentials must be regular0600")
	}
	dec := json.NewDecoder(io.LimitReader(f, 32768))
	dec.DisallowUnknownFields()
	var creds []domain.DevCredential
	if e = dec.Decode(&creds); e != nil {
		return nil, fmt.Errorf("invalid credentials")
	}
	var extra any
	if dec.Decode(&extra) != io.EOF || len(creds) != len(p.Personas) {
		return nil, fmt.Errorf("invalid credentials")
	}
	for i, c := range creds {
		if c.Login != p.Personas[i].Login || len(c.Password) < 15 || len(c.Password) > 72 {
			return nil, fmt.Errorf("credential binding mismatch")
		}
	}
	return creds, nil
}

func referenceNamesPhase(ctx context.Context, r *postgres.Repository, p domain.DevSeedPlan, target, path string) (referenceNamesResult, error) {
	creds, e := existingDevCredentials(path, p)
	if e != nil {
		return referenceNamesResult{}, e
	}
	access, e := service.NewAccess(r, true)
	if e != nil {
		return referenceNamesResult{}, e
	}
	access = access.WithRBACMode(domain.RBACEnforce)
	account, token, e := access.Login(ctx, creds[0].Login, creds[0].Password, "devseed-reference-names")
	if e != nil {
		return referenceNamesResult{}, e
	}
	defer access.Logout(context.WithoutCancel(ctx), token)
	if account.ID != 1 || account.Login != "demo.admin" {
		return referenceNamesResult{}, fmt.Errorf("exact maintenance account required")
	}
	view, e := access.SessionView(ctx, token)
	if e != nil {
		return referenceNamesResult{}, e
	}
	actor := domain.WithRBACMode(domain.WithPrincipal(ctx, access.ViewPrincipal(view)), domain.RBACEnforce)
	return renameDevReferences(actor, r, p, target)
}

func referenceFence(ctx context.Context, r *postgres.Repository, p domain.DevSeedPlan, target string) error {
	if e := r.ValidateDevReady(ctx, target); e != nil {
		return e
	}
	status, e := r.DevSeedStatus(ctx, p, target)
	if e != nil || status.State != "ready" {
		return fmt.Errorf("exact ready reference target required")
	}
	c, m, e := r.CohortMembers(ctx, p.DatasetVersion)
	if e != nil || c.ManifestSHA256 != p.CohortHash || len(m) != 100 {
		return fmt.Errorf("reference cohort fence failed")
	}
	current, e := r.Wells(ctx, false)
	if e != nil || len(current) != 100 {
		return fmt.Errorf("reference well fence failed")
	}
	byID := map[int64]domain.Well{}
	for _, w := range current {
		byID[w.ID] = w
	}
	for i, w := range m {
		expected := p.Members[i]
		live, ok := byID[w.ID]
		if !ok || w.ID != expected.WellID || w.UnitekID == nil || w.ArmitsID == nil || live.UnitekID == nil || live.ArmitsID == nil || *w.UnitekID != expected.UnitekID || *w.ArmitsID != expected.ArmitsID || *live.UnitekID != expected.UnitekID || *live.ArmitsID != expected.ArmitsID || live.NGDU != expected.NGDU || live.Department != expected.Department {
			return fmt.Errorf("reference membership changed")
		}
	}
	return nil
}

func renameDevReferences(ctx context.Context, r *postgres.Repository, p domain.DevSeedPlan, target string) (referenceNamesResult, error) {
	result := referenceNamesResult{Target: target}
	principal, ok := domain.CurrentPrincipal(ctx)
	if !ok || principal.AccountID == nil || *principal.AccountID != 1 || principal.Authorization == nil || principal.Authorization.Require("references.update") != nil || !principal.Authorization.FullApplicationScope() {
		return result, domain.NewError(domain.Forbidden, "maintenance reference authority required")
	}
	current, e := r.Authorization(ctx, 1)
	if e != nil || !current.Active || current.Epoch != principal.Authorization.Epoch || current.Require("references.update") != nil || !current.FullApplicationScope() {
		return result, domain.NewError(domain.Forbidden, "current reference authority required")
	}
	e = r.WithDevSeedLock(ctx, func() error {
		if e := referenceFence(ctx, r, p, target); e != nil {
			return e
		}
		names := map[domain.ReferenceKind]map[int64]string{}
		for _, kind := range []domain.ReferenceKind{domain.NGDUReference, domain.DepartmentReference} {
			refs, e := r.References(ctx, kind)
			if e != nil {
				return e
			}
			names[kind] = map[int64]string{}
			for _, v := range refs {
				names[kind][v.ID] = v.Name
			}
		}
		// Preflight all eight before changing the first; manual drift is never overwritten.
		for _, item := range referenceNames() {
			name, exists := names[item.Kind][item.ID]
			if !exists || name != item.Before && name != item.After {
				return fmt.Errorf("reference name conflict: %s/%d", item.Kind, item.ID)
			}
		}
		for _, item := range referenceNames() {
			if e := referenceFence(ctx, r, p, target); e != nil {
				return e
			}
			key := "feedback27-reference-" + string(item.Kind) + "-" + strconv.FormatInt(item.ID, 10)
			op, e := r.BeginDevOperation(ctx, p.DatasetVersion, domain.DevSeedOperation{Key: key, Kind: "feedback27-reference-names-v1", RequestID: service.DevOperationID(p, key)})
			if e != nil {
				return e
			}
			if op.State == "completed" {
				var receipt referenceNameReceipt
				if json.Unmarshal(op.Receipt, &receipt) != nil || receipt.Target != target || receipt.Kind != item.Kind || receipt.ID != item.ID || receipt.ResultName != item.After || names[item.Kind][item.ID] != item.After {
					return fmt.Errorf("reference receipt drift")
				}
				result.Replayed++
				continue
			}
			receipt := referenceNameReceipt{Target: target, Kind: item.Kind, ID: item.ID, ObservedName: names[item.Kind][item.ID], ResultName: item.After}
			if receipt.ObservedName != item.After {
				if _, e = r.UpdateReference(ctx, item.Kind, item.ID, item.After); e != nil {
					return e
				}
				receipt.Updated = true
			}
			raw, e := json.Marshal(receipt)
			if e != nil {
				return e
			}
			if e = r.CompleteDevReferenceOperation(ctx, p.DatasetVersion, op, raw); e != nil {
				return e
			}
			if receipt.Updated {
				result.Renamed++
			} else {
				result.Replayed++
			}
		}
		return nil
	})
	return result, e
}
