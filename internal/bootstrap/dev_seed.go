package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// DevDomainClient использует существующие access/passport/work/lifecycle transitions.
type DevDomainClient struct {
	r           *postgres.Repository
	access      *service.Access
	credentials []domain.DevCredential
	token       string
}

func NewDevDomainClient(r *postgres.Repository, c []domain.DevCredential) (*DevDomainClient, error) {
	a, e := service.NewAccess(r, true)
	if e != nil {
		return nil, e
	}
	return &DevDomainClient{r: r, access: a.WithRBACMode(domain.RBACEnforce), credentials: c}, nil
}
func (c *DevDomainClient) actor(ctx context.Context) (context.Context, error) {
	if c.token != "" {
		if view, e := c.access.SessionView(ctx, c.token); e == nil {
			return domain.WithRBACMode(domain.WithPrincipal(ctx, c.access.ViewPrincipal(view)), domain.RBACEnforce), nil
		}
	}
	_, token, e := c.access.Login(ctx, c.credentials[0].Login, c.credentials[0].Password, "devseed")
	if e != nil {
		return ctx, e
	}
	c.token = token
	view, e := c.access.SessionView(ctx, token)
	if e != nil {
		return ctx, e
	}
	return domain.WithRBACMode(domain.WithPrincipal(ctx, c.access.ViewPrincipal(view)), domain.RBACEnforce), nil
}
func (c *DevDomainClient) apply(ctx context.Context, change domain.AccessChange, password *string) (domain.AccessApplyResult, error) {
	ctx, e := c.actor(ctx)
	if e != nil {
		return domain.AccessApplyResult{}, e
	}
	v, e := c.access.Preview(ctx, change, domain.AccessPageQuery{})
	if e != nil {
		return domain.AccessApplyResult{}, e
	}
	return c.access.Apply(ctx, domain.AccessApply{Change: change, GraphRevision: v.GraphRevision, ActorEpoch: v.ActorEpoch, Fingerprint: v.Fingerprint}, password)
}
func marshalDev(v any, e error) ([]byte, error) {
	if e != nil {
		return nil, e
	}
	return json.Marshal(v)
}
func (c *DevDomainClient) sub(ctx context.Context, p domain.DevSeedPlan, key, kind string, fn func(domain.DevSeedOperation) ([]byte, error)) error {
	op, e := c.r.BeginDevOperation(ctx, p.DatasetVersion, domain.DevSeedOperation{Key: key, Kind: kind, RequestID: service.DevOperationID(p, key)})
	if e != nil {
		return e
	}
	if op.State == "completed" {
		return nil
	}
	receipt, e := fn(op)
	if e != nil {
		return fmt.Errorf("%s: %w", key, e)
	}
	return c.r.CompleteDevOperation(ctx, p.DatasetVersion, op, receipt)
}
func (c *DevDomainClient) roles(ctx context.Context) (map[string]int64, error) {
	ctx, e := c.actor(ctx)
	if e != nil {
		return nil, e
	}
	a, _ := domain.CurrentPrincipal(ctx)
	page, e := c.r.ListAccessRoles(ctx, *a.AccountID, domain.AccessPageQuery{Limit: 100})
	if e != nil {
		return nil, e
	}
	out := map[string]int64{}
	for _, r := range page.Items {
		out[r.Name] = r.ID
		if r.BuiltinKey != nil {
			out[*r.BuiltinKey] = r.ID
		}
	}
	return out, nil
}
func (c *DevDomainClient) ExecuteDevOperation(ctx context.Context, p domain.DevSeedPlan, op domain.DevSeedOperation) ([]byte, error) {
	policy := domain.PassportPolicy{AppScope: "cohort", CohortVersion: p.DatasetVersion}
	switch op.Kind {
	case "activate":
		return marshalDev(true, c.r.ActivateRBAC(ctx))
	case "roles":
		// Passport permissions remain under the separate explicit maintenance enrollment.
		perms := []domain.Permission{"analytics.read", "wells.read", "wells.update", "work_records.read", "work_records.update", "work_records.import", "work_records.export", "work_records.history.read"}
		leader := []domain.Permission{"wells.read", "users.read", "users.create", "users.update", "users.scope.assign", "users.roles.assign", "users.groups.assign", "roles.read", "groups.read"}
		for name, keys := range map[string][]domain.Permission{"DEV работы": perms, "DEV руководитель": leader} {
			e := c.sub(ctx, p, "role/"+name, "access-role", func(_ domain.DevSeedOperation) ([]byte, error) {
				roles, e := c.roles(ctx)
				if e != nil {
					return nil, e
				}
				if id := roles[name]; id != 0 {
					return json.Marshal(id)
				}
				v, e := c.apply(ctx, domain.AccessChange{Role: &domain.RoleAccessChange{Name: name, PermissionKeys: keys}}, nil)
				return marshalDev(v, e)
			})
			if e != nil {
				return nil, e
			}
		}
		return json.Marshal(true)
	case "accounts":
		for i, persona := range p.Personas {
			if i == 0 {
				continue
			}
			i, persona := i, persona
			e := c.sub(ctx, p, "account/"+persona.Login, "access-user", func(_ domain.DevSeedOperation) ([]byte, error) {
				if a, _, e := c.r.LoginCredential(ctx, persona.Login); e == nil {
					return json.Marshal(a.ID)
				}
				roles, e := c.roles(ctx)
				if e != nil {
					return nil, e
				}
				ids := []int64{roles[persona.Role]}
				if persona.Role != "viewer" {
					ids = append(ids, roles["DEV работы"])
				}
				if strings.Contains(persona.Login, "leader") {
					ids = append(ids, roles["DEV руководитель"])
				}
				org := domain.OrganizationScope{Kind: "ngdu", NGDUID: &persona.NGDU}
				if persona.Department != 0 {
					org.Kind = "department"
					org.DepartmentID = &persona.Department
				}
				change := domain.UserAccessChange{Login: persona.Login, Name: persona.Name, Active: true, RoleIDs: ids, GroupIDs: []int64{}, ResetPassword: true, Organization: domain.Field[domain.OrganizationScope]{Present: true, Value: org}}
				v, e := c.apply(ctx, domain.AccessChange{User: &change}, &c.credentials[i].Password)
				return marshalDev(v, e)
			})
			if e != nil {
				return nil, e
			}
		}

		for team := 0; team < 2; team++ {
			name := fmt.Sprintf("DEV команда %c", 'A'+team)
			e := c.sub(ctx, p, "group/"+name, "access-group", func(_ domain.DevSeedOperation) ([]byte, error) {
				actor, e := c.actor(ctx)
				if e != nil {
					return nil, e
				}
				a, _ := domain.CurrentPrincipal(actor)
				groups, e := c.r.ListAccessGroups(actor, *a.AccountID, domain.AccessPageQuery{Limit: 100})
				if e != nil {
					return nil, e
				}
				for _, g := range groups.Items {
					if g.Name == name {
						return json.Marshal(g)
					}
				}
				roles, e := c.roles(ctx)
				if e != nil {
					return nil, e
				}
				ids := []int64{}
				for _, persona := range p.Personas {
					if persona.Manager != "" && persona.NGDU == int64(9101+team) {
						account, _, e := c.r.LoginCredential(ctx, persona.Login)
						if e != nil {
							return nil, e
						}
						ids = append(ids, account.ID)
					}
				}
				result, e := c.apply(ctx, domain.AccessChange{Group: &domain.GroupAccessChange{Name: name, Description: "Синтетическая команда; членство не задаёт workplace", RoleIDs: []int64{roles["viewer"]}, MemberIDs: ids}}, nil)
				return marshalDev(result, e)
			})
			if e != nil {
				return nil, e
			}
		}
		return json.Marshal(true)
	case "profiles", "managers":
		for _, persona := range p.Personas {
			persona := persona
			if persona.NGDU == 0 {
				continue
			}
			key := op.Kind + "/" + persona.Login
			e := c.sub(ctx, p, key, "access-profile", func(_ domain.DevSeedOperation) ([]byte, error) {
				target, _, e := c.r.LoginCredential(ctx, persona.Login)
				if e != nil {
					return nil, e
				}
				actor, e := c.actor(ctx)
				if e != nil {
					return nil, e
				}
				principal, _ := domain.CurrentPrincipal(actor)
				v, e := c.r.AccountAccessView(actor, *principal.AccountID, target.ID)
				if e != nil {
					return nil, e
				}
				change := domain.UserAccessChange{ID: &target.ID, Login: target.Login, Name: target.Name, Active: target.Active, Revision: target.Revision, RoleIDs: []int64{}, GroupIDs: []int64{}}
				change.RoleIDs = append(change.RoleIDs, v.Authorization.Assignments.DirectRoleIDs...)
				for _, g := range v.Authorization.Assignments.Groups {
					change.GroupIDs = append(change.GroupIDs, g.ID)
				}
				profile := devProfileInput(*v.Profile)
				if op.Kind == "profiles" {
					if v.Profile.Workplace.Reference != nil {
						return json.Marshal(v.Profile)
					}
					dep := domain.Field[int64]{Present: true, Null: persona.Department == 0, Value: persona.Department}
					profile.JobTitle = domain.Field[string]{Present: true, Value: "Синтетический сотрудник"}
					profile.Workplace.Value.Reference = domain.Field[domain.WorkplaceReferenceInput]{Present: true, Value: domain.WorkplaceReferenceInput{NGDUID: domain.Field[int64]{Present: true, Value: persona.NGDU}, DepartmentID: dep}}
				} else {
					if persona.Manager == "" {
						return json.Marshal(true)
					}
					manager, _, e := c.r.LoginCredential(ctx, persona.Manager)
					if e != nil {
						return nil, e
					}
					if v.Profile.ManagerID != nil {
						if *v.Profile.ManagerID != manager.ID {
							return nil, fmt.Errorf("pending manager drift")
						}
						return json.Marshal(manager.ID)
					}
					profile.ManagerID = domain.Field[int64]{Present: true, Value: manager.ID}
				}
				change.Profile = domain.Field[domain.ProfileInput]{Present: true, Value: profile}
				result, e := c.apply(ctx, domain.AccessChange{User: &change}, nil)
				return marshalDev(result, e)
			})
			if e != nil {
				return nil, e
			}
		}
		return json.Marshal(true)
	case "enrollment":
		for _, persona := range p.Personas[:1] {
			persona := persona
			e := c.sub(ctx, p, "enroll/"+persona.Login, "passport-enroll", func(sub domain.DevSeedOperation) ([]byte, error) {
				if raw, e := c.r.DevEnrollmentReceipt(ctx, sub.RequestID); e != nil || raw != nil {
					return raw, e
				}
				target, _, e := c.r.LoginCredential(ctx, persona.Login)
				if e != nil {
					return nil, e
				}
				actor, e := c.actor(ctx)
				if e != nil {
					return nil, e
				}
				a, _ := domain.CurrentPrincipal(actor)
				v, e := c.r.AccountAccessView(actor, *a.AccountID, target.ID)
				if e != nil {
					return nil, e
				}
				keys := []domain.Permission{"wells.read", "equipment_passports.read", "equipment_passports.history.read", "equipment_passports.export"}
				if persona.Role != "viewer" {
					keys = append(keys, "equipment_passports.update", "equipment_passports.import")
				}
				input := domain.PassportEnrollmentInput{RequestID: sub.RequestID, TargetAccountID: domain.PassportID(target.ID), ExpectedAccountRevision: domain.PassportRevision(target.Revision), ExpectedEpoch: domain.PassportRevision(v.Authorization.Epoch), ExpectedGraphRevision: domain.PassportRevision(v.Authorization.GraphRevision), PermissionKeys: keys}
				receipt, e := c.r.EnrollEquipmentPassportPermissions(ctx, input)
				return marshalDev(receipt, e)
			})
			if e != nil {
				return nil, e
			}
		}

		for _, spec := range []struct {
			name string
			keys []domain.Permission
		}{
			{"DEV оборудование", []domain.Permission{"wells.read", "equipment_passports.read", "equipment_passports.update", "equipment_passports.history.read", "equipment_passports.import", "equipment_passports.export"}},
			{"DEV оборудование чтение", []domain.Permission{"wells.read", "equipment_passports.read", "equipment_passports.history.read", "equipment_passports.export"}},
		} {
			spec := spec
			e := c.sub(ctx, p, "role/"+spec.name, "access-role", func(_ domain.DevSeedOperation) ([]byte, error) {
				roles, e := c.roles(ctx)
				if e != nil {
					return nil, e
				}
				if roles[spec.name] != 0 {
					return json.Marshal(roles[spec.name])
				}
				v, e := c.apply(ctx, domain.AccessChange{Role: &domain.RoleAccessChange{Name: spec.name, PermissionKeys: spec.keys}}, nil)
				return marshalDev(v, e)
			})
			if e != nil {
				return nil, e
			}
		}
		for _, persona := range p.Personas[1:] {
			persona := persona
			e := c.sub(ctx, p, "equipment-grant/"+persona.Login, "access-grant", func(_ domain.DevSeedOperation) ([]byte, error) {
				roles, e := c.roles(ctx)
				if e != nil {
					return nil, e
				}
				name := "DEV оборудование"
				if persona.Role == "viewer" {
					name = "DEV оборудование чтение"
				}
				id := roles[name]
				target, _, e := c.r.LoginCredential(ctx, persona.Login)
				if e != nil {
					return nil, e
				}
				actor, e := c.actor(ctx)
				if e != nil {
					return nil, e
				}
				a, _ := domain.CurrentPrincipal(actor)
				v, e := c.r.AccountAccessView(actor, *a.AccountID, target.ID)
				if e != nil {
					return nil, e
				}
				ids := append([]int64{}, v.Authorization.Assignments.DirectRoleIDs...)
				for _, r := range ids {
					if r == id {
						return json.Marshal(v)
					}
				}
				ids = append(ids, id)
				groups := []int64{}
				for _, g := range v.Authorization.Assignments.Groups {
					groups = append(groups, g.ID)
				}
				change := domain.UserAccessChange{ID: &target.ID, Login: target.Login, Name: target.Name, Active: target.Active, Revision: target.Revision, RoleIDs: ids, GroupIDs: groups}
				result, e := c.apply(ctx, domain.AccessChange{User: &change}, nil)
				return marshalDev(result, e)
			})
			if e != nil {
				return nil, e
			}
		}
		return json.Marshal(true)
	case "work-active":
		actor, e := c.actor(ctx)
		if e != nil {
			return nil, e
		}
		v, e := c.r.SetWorkActivation(actor, op.RequestID, "active")
		return marshalDev(v, e)

	case "equipment":
		for start := 0; start < 95; start += 10 {
			end := start + 10
			if end > 95 {
				end = 95
			}
			start, end := start, end
			key := fmt.Sprintf("register-batch/%d", start)
			e := c.sub(ctx, p, key, "passport", func(op domain.DevSeedOperation) ([]byte, error) {
				if raw, e := c.recoverPassportReceipt(ctx, policy, op.RequestID); e != nil || raw != nil {
					return raw, e
				}
				actor, e := c.actor(ctx)
				if e != nil {
					return nil, e
				}
				if op.PreviewID == 0 {
					rows := []domain.PassportMutation{}
					for i := start; i < end; i++ {
						member := p.Members[i]
						slots := []domain.PassportSlot{"pump", "motor", "control_station"}
						if i >= 80 {
							slots = slots[:1]
						}
						for _, slot := range slots {
							rows = append(rows, domain.PassportMutation{RowKey: fmt.Sprintf("register/%d/%s", member.WellID, slot), WellID: domain.PassportID(member.WellID), ExpectedWellRevision: 1, ExpectedPassportRevision: 0, Slot: slot, Action: "register", PassportAttributesPatch: domain.PassportAttributesPatch{Model: domain.Field[string]{Present: true, Value: "DEV " + string(slot)}}, InstalledOn: domain.Field[domain.PassportDate]{Present: true, Value: "2025-10-26"}})
						}
					}
					preview, e := c.r.PreparePassport(actor, policy, domain.PassportChangeSet{SchemaVersion: domain.PassportSchemaVersion, Rows: rows}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
					if e != nil {
						return nil, e
					}
					op.PreviewID = int64(preview.ID)
					op.Digest = preview.Digest
					if e = c.r.SaveDevPreview(ctx, p.DatasetVersion, op); e != nil {
						return nil, e
					}
				}
				receipt, e := c.r.CommitPassport(actor, policy, domain.PassportCommitInput{PreviewID: domain.PassportID(op.PreviewID), Digest: op.Digest, AcknowledgeWarnings: true, IdempotencyKey: op.RequestID}, "2026-10-26")
				return marshalDev(receipt, e)
			})
			if e != nil {
				return nil, e
			}
		}
		return json.Marshal(true)
	case "archive-works", "work-replacements":
		n := 120
		if op.Kind == "work-replacements" {
			n = 12
		}
		for i := 0; i < n; i++ {
			i := i
			m := p.Members[i%100]
			key := fmt.Sprintf("%s/%03d", op.Kind, i)
			e := c.sub(ctx, p, key, "work", func(sub domain.DevSeedOperation) ([]byte, error) {
				if raw, e := c.recoverWorkReceipt(ctx, policy, sub.RequestID); e != nil || raw != nil {
					return raw, e
				}
				actor, e := c.actor(ctx)
				if e != nil {
					return nil, e
				}
				if sub.PreviewID == 0 {
					w, e := c.r.Well(actor, m.WellID)
					if e != nil {
						return nil, e
					}
					day := p.AsOf.AddDate(0, 0, -364+i*2).Format(time.DateOnly)
					row := domain.WorkMutation{RowKey: key, Action: "create", Intent: "historical_fact", WellID: domain.PassportID(m.WellID), ExpectedWellRevision: domain.PassportRevision(w.Revision), SourceNamespace: "dev_seed_v2", SourceRecordKey: key, Kind: domain.Field[string]{Present: true, Value: []string{"maintenance", "repair", "inspection", "other"}[i%4]}, Description: domain.Field[string]{Present: true, Value: "Синтетическая плановая работа"}, CompletedOn: domain.Field[domain.PassportDate]{Present: true, Value: domain.PassportDate(day)}}
					if op.Kind == "work-replacements" {
						v, e := c.r.ReadPassport(actor, policy, domain.PassportID(m.WellID))
						if e != nil {
							return nil, e
						}
						s := v.Slots[0]
						row.Intent = "apply_replacement"
						row.Kind.Value = "replacement"
						row.CompletedOn.Value = "2026-10-20"
						row.Equipment = &domain.WorkEquipmentPatch{Slot: s.Slot}
						row.Replacement = &domain.PassportMutation{WellID: v.WellID, ExpectedWellRevision: v.WellRevision, ExpectedPassportRevision: v.Revision, Slot: s.Slot, Action: "replace", ComponentID: s.ComponentID, InstallationID: s.ID, PassportAttributesPatch: domain.PassportAttributesPatch{Model: domain.Field[string]{Present: true, Value: "DEV замена из работы"}}}
					}
					v, e := c.r.PrepareWork(actor, policy, domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{row}}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
					if e != nil {
						return nil, e
					}
					sub.PreviewID = int64(v.ID)
					sub.Digest = v.Digest
					if e = c.r.SaveDevPreview(ctx, p.DatasetVersion, sub); e != nil {
						return nil, e
					}
				}
				receipt, e := c.r.CommitWork(actor, policy, domain.WorkCommitRequest{PreviewID: domain.PassportID(sub.PreviewID), Digest: sub.Digest, AcknowledgeWarnings: true, IdempotencyKey: sub.RequestID}, "2026-10-26")
				return marshalDev(receipt, e)
			})
			if e != nil {
				return nil, e
			}
		}
		return json.Marshal(true)
	case "passport-replacements":
		for i := 12; i < 18; i++ {
			m := p.Members[i]
			if i == 12 {
				m = p.Members[0]
			}
			key := fmt.Sprintf("passport-replace/%d", m.WellID)
			e := c.passport(ctx, p, policy, key, func(v domain.PassportView) (domain.PassportMutation, error) {
				s := v.Slots[0]
				return domain.PassportMutation{RowKey: key, WellID: v.WellID, ExpectedWellRevision: v.WellRevision, ExpectedPassportRevision: v.Revision, Slot: s.Slot, Action: "replace", ComponentID: s.ComponentID, InstallationID: s.ID, ReplacementOn: domain.Field[domain.PassportDate]{Present: true, Value: "2026-10-21"}, ChangeReason: "Синтетическая замена", PassportAttributesPatch: domain.PassportAttributesPatch{Model: domain.Field[string]{Present: true, Value: "DEV новый компонент"}}}, nil
			})
			if e != nil {
				return nil, e
			}
		}
		return json.Marshal(true)
	case "corrections":
		for i := 18; i < 26; i++ {
			m := p.Members[i]
			key := fmt.Sprintf("passport-correct/%d", m.WellID)
			e := c.passport(ctx, p, policy, key, func(v domain.PassportView) (domain.PassportMutation, error) {
				s := v.Slots[0]
				action := domain.PassportActionCorrect
				if i%2 == 1 {
					action = domain.PassportActionVoid
				}
				m := domain.PassportMutation{RowKey: key, WellID: v.WellID, ExpectedWellRevision: v.WellRevision, ExpectedPassportRevision: v.Revision, Slot: s.Slot, Action: action, ComponentID: s.ComponentID, InstallationID: s.ID, ChangeReason: "Синтетическая корректировка"}
				if action == domain.PassportActionCorrect {
					m.Model = domain.Field[string]{Present: true, Value: "DEV уточнение"}
				}
				return m, nil
			})
			if e != nil {
				return nil, e
			}
		}
		return json.Marshal(true)
	case "lifecycle":
		for i := 0; i < 6; i++ {
			m := p.Members[i]
			e := c.sub(ctx, p, fmt.Sprintf("metadata/%d", m.WellID), "metadata", func(_ domain.DevSeedOperation) ([]byte, error) {
				actor, e := c.actor(ctx)
				if e != nil {
					return nil, e
				}
				w, e := c.r.Well(actor, m.WellID)
				if e != nil {
					return nil, e
				}
				responsible := "Дежурный технолог DEV"
				if w.Responsible != nil && *w.Responsible == responsible {
					return json.Marshal(w)
				}
				patch := domain.WellPatch{Revision: domain.Field[int64]{Present: true, Value: w.Revision}, Responsible: domain.Field[string]{Present: true, Value: responsible}}
				if i >= 4 {
					patch.Active = domain.Field[bool]{Present: true, Value: false}
				}
				v, e := c.r.PatchWell(actor, w.ID, patch)
				return marshalDev(v, e)
			})
			if e != nil {
				return nil, e
			}
		}

		for i := 96; i < 100; i++ {
			m := p.Members[i]
			e := c.sub(ctx, p, fmt.Sprintf("archive/%d", m.WellID), "lifecycle", func(_ domain.DevSeedOperation) ([]byte, error) {
				actor, e := c.actor(ctx)
				if e != nil {
					return nil, e
				}
				w, e := c.r.Well(actor, m.WellID)
				if e != nil {
					return nil, e
				}
				if w.ArchivedAt != nil {
					return json.Marshal(w)
				}
				v, e := c.r.SetWellArchive(actor, w.ID, &w.Revision, true, "Синтетический архив")
				return marshalDev(v, e)
			})
			if e != nil {
				return nil, e
			}
		}

		if e := c.sub(ctx, p, "restore/2097", "lifecycle", func(_ domain.DevSeedOperation) ([]byte, error) {
			actor, e := c.actor(ctx)
			if e != nil {
				return nil, e
			}
			w, e := c.r.Well(actor, 2097)
			if e != nil {
				return nil, e
			}
			if w.ArchivedAt == nil {
				return json.Marshal(w)
			}
			v, e := c.r.SetWellArchive(actor, w.ID, &w.Revision, false, "Синтетическое восстановление")
			return marshalDev(v, e)
		}); e != nil {
			return nil, e
		}
		return json.Marshal(true)
	case "notifications":
		v, e := c.r.ActivateNotifications(ctx, strings.ReplaceAll(op.RequestID, "-", ""))
		return marshalDev(v, e)
	case "failed-collections":
		return c.failedCollections(ctx, p)
	case "verify":
		actor, e := c.actor(ctx)
		if e != nil {
			return nil, e
		}
		return marshalDev(true, c.r.VerifyDevPeople(actor, p.DatasetVersion))
	}
	return nil, fmt.Errorf("unknown dev domain operation %s", op.Kind)
}
func (c *DevDomainClient) passport(ctx context.Context, p domain.DevSeedPlan, policy domain.PassportPolicy, key string, mutation func(domain.PassportView) (domain.PassportMutation, error)) error {
	return c.sub(ctx, p, key, "passport", func(op domain.DevSeedOperation) ([]byte, error) {
		if raw, e := c.recoverPassportReceipt(ctx, policy, op.RequestID); e != nil || raw != nil {
			return raw, e
		}
		actor, e := c.actor(ctx)
		if e != nil {
			return nil, e
		}
		if op.PreviewID == 0 {
			// well ID is encoded in stable key; recipe owns this internal format.
			var id int64
			for _, part := range strings.Split(key, "/") {
				if _, e := fmt.Sscan(part, &id); e == nil && id >= 2001 {
					break
				}
			}
			v, e := c.r.ReadPassport(actor, policy, domain.PassportID(id))
			if e != nil {
				return nil, e
			}
			m, e := mutation(v)
			if e != nil {
				return nil, e
			}
			preview, e := c.r.PreparePassport(actor, policy, domain.PassportChangeSet{SchemaVersion: domain.PassportSchemaVersion, Rows: []domain.PassportMutation{m}}, domain.PassportProvenance{Source: "manual"}, "2026-10-26")
			if e != nil {
				return nil, e
			}
			op.PreviewID = int64(preview.ID)
			op.Digest = preview.Digest
			if e = c.r.SaveDevPreview(ctx, p.DatasetVersion, op); e != nil {
				return nil, e
			}
		}
		receipt, e := c.r.CommitPassport(actor, policy, domain.PassportCommitInput{PreviewID: domain.PassportID(op.PreviewID), Digest: op.Digest, AcknowledgeWarnings: true, IdempotencyKey: op.RequestID}, "2026-10-26")
		return marshalDev(receipt, e)
	})
}
func (c *DevDomainClient) failedCollections(ctx context.Context, p domain.DevSeedPlan) ([]byte, error) {

	for i := 0; i < 2; i++ {
		source := fmt.Sprintf("dev-controlled-failure-%d", i+1)
		e := c.sub(ctx, p, source, "collection-failure", func(_ domain.DevSeedOperation) ([]byte, error) {
			actor, e := c.actor(ctx)
			if e != nil {
				return nil, e
			}
			if raw, e := c.r.DevFailedCollectionReceipt(ctx, source); e != nil {
				return nil, e
			} else if raw != nil {
				current, e := c.r.Source(actor, source)
				if e != nil {
					return nil, e
				}
				if current.Status != "paused" {
					current.Status = "paused"
					if _, e = c.r.MutateSource(actor, domain.SourceMutation{Kind: domain.SourceStatus, Source: current}); e != nil {
						return nil, e
					}
				}
				return raw, nil
			}
			current, e := c.r.Source(actor, source)
			if e != nil {
				current, e = c.r.MutateSource(actor, domain.SourceMutation{Kind: domain.SourceCreate, Source: domain.TelemetrySource{ID: source, Name: "Контролируемая synthetic ошибка", Kind: "json_pull", Endpoint: "http://synthetic.invalid/dev-controlled-failure", IntervalSeconds: 300, WellIdentity: "pulse", WellField: "well_id", TimeField: "timestamp", Mappings: []domain.Mapping{{Field: "F_out", Parameter: "F_out", Scale: 1}}}})
				if e != nil {
					return nil, e
				}
			}
			if current.Status != "running" {
				current.Status = "running"
				if _, e = c.r.MutateSource(actor, domain.SourceMutation{Kind: domain.SourceStatus, Source: current}); e != nil {
					return nil, e
				}
			}

			integrations := service.NewIntegrations(c.r, devFailureConnector{}, devEmptySecrets{})
			if _, collectErr := integrations.Collect(actor, source, false); collectErr == nil {
				return nil, fmt.Errorf("controlled failure unexpectedly succeeded")
			}
			raw, e := c.r.DevFailedCollectionReceipt(ctx, source)
			if e != nil {
				return nil, e
			}
			if raw == nil {
				return nil, fmt.Errorf("terminal failure receipt missing")
			}
			current.Status = "paused"
			if _, e = c.r.MutateSource(actor, domain.SourceMutation{Kind: domain.SourceStatus, Source: current}); e != nil {
				return nil, e
			}
			return raw, nil
		})
		if e != nil {
			return nil, e
		}
	}
	return json.Marshal(true)
}

func devProfileInput(v domain.ManagedProfile) domain.ProfileInput {
	text := func(p *string) domain.Field[string] {
		f := domain.Field[string]{Present: true, Null: p == nil}
		if p != nil {
			f.Value = *p
		}
		return f
	}
	m := domain.Field[int64]{Present: true, Null: v.ManagerID == nil}
	if v.ManagerID != nil {
		m.Value = *v.ManagerID
	}
	w := domain.WorkplaceInput{Organization: text(v.Workplace.Organization), Division: text(v.Workplace.Division), Department: text(v.Workplace.Department)}
	if v.Workplace.Reference != nil {
		r := v.Workplace.Reference
		d := domain.Field[int64]{Present: true, Null: r.DepartmentID == nil}
		if r.DepartmentID != nil {
			d.Value = *r.DepartmentID
		}
		w.Reference = domain.Field[domain.WorkplaceReferenceInput]{Present: true, Value: domain.WorkplaceReferenceInput{NGDUID: domain.Field[int64]{Present: true, Value: r.NGDUID}, DepartmentID: d}}
	}
	return domain.ProfileInput{Revision: domain.Field[int64]{Present: true, Value: v.Revision}, JobTitle: text(v.JobTitle), ManagerID: m, Workplace: domain.Field[domain.WorkplaceInput]{Present: true, Value: w}}
}

func (c *DevDomainClient) recoverPassportReceipt(ctx context.Context, policy domain.PassportPolicy, request string) ([]byte, error) {
	actor, e := c.actor(ctx)
	if e != nil {
		return nil, e
	}
	raw, e := c.r.DevPassportReceipt(ctx, request)
	if e != nil || raw == nil {
		return raw, e
	}
	var receipt domain.PassportReceipt
	if e = json.Unmarshal(raw, &receipt); e != nil {
		return nil, e
	}
	v, e := c.r.ReadPassportReceipt(actor, policy, receipt.ID)
	return marshalDev(v, e)
}
func (c *DevDomainClient) recoverWorkReceipt(ctx context.Context, policy domain.PassportPolicy, request string) ([]byte, error) {
	actor, e := c.actor(ctx)
	if e != nil {
		return nil, e
	}
	raw, e := c.r.DevWorkReceipt(ctx, request)
	if e != nil || raw == nil {
		return raw, e
	}
	var receipt domain.WorkReceipt
	if e = json.Unmarshal(raw, &receipt); e != nil {
		return nil, e
	}
	v, e := c.r.ReadWorkReceipt(actor, policy, receipt.ID)
	return marshalDev(v, e)
}

// devFailureConnector является явным конечным synthetic fixture, без сетевого запроса.
type devFailureConnector struct{}

func (devFailureConnector) Fetch(ctx context.Context, source domain.TelemetrySource, secret string) ([]map[string]any, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if !strings.HasPrefix(source.ID, "dev-controlled-failure-") || secret != "" {
		return nil, fmt.Errorf("invalid controlled fixture")
	}
	return nil, domain.NewError(domain.Unavailable, "dev controlled synthetic connector failure")
}

type devEmptySecrets struct{}

func (devEmptySecrets) Open(raw string) (string, error) {
	if raw != "" {
		return "", fmt.Errorf("dev fixture must not contain secret")
	}
	return "", nil
}
func (devEmptySecrets) Seal(string) (string, error) {
	return "", fmt.Errorf("dev fixture does not accept secrets")
}
