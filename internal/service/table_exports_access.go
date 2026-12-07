package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *TableExports) readAccessExport(ctx context.Context, in domain.TableExportSelection, req domain.TableRequest, actor int64) (domain.ExportDocument, error) {
	if s.deps.Access == nil {
		return domain.ExportDocument{}, unavailableExport()
	}
	q := domain.AccessPageQuery{Table: &req, GraphRevision: in.Context.GraphRevision}
	switch in.ReportKey {
	case "access-users":
		store, ok := s.deps.Access.store.(interface {
			ListManagedAccountViews(context.Context, int64, domain.AccessPageQuery) (domain.AccountAccessViewPage, error)
		})
		if !ok {
			return domain.ExportDocument{}, unavailableExport()
		}
		page, e := store.ListManagedAccountViews(ctx, actor, q)
		return projectExport(in, domain.TableRows[domain.AccountAccessView]{Items: page.Items, HasMore: page.NextCursor != nil}, e, map[string]func(domain.AccountAccessView) domain.ExportCell{
			"user": func(r domain.AccountAccessView) domain.ExportCell {
				return exportString(r.Account.Name + "\n" + r.Account.Login)
			},
			"roles": func(r domain.AccountAccessView) domain.ExportCell {
				roles := []string{}
				for _, v := range r.Authorization.Assignments.Roles {
					roles = append(roles, v.Name)
				}
				groups := []string{}
				for _, v := range r.Authorization.Assignments.Groups {
					groups = append(groups, "Группа «"+v.Name+"»")
				}
				text := strings.Join(roles, ", ")
				if text == "" {
					text = "Роли не назначены"
				}
				if len(groups) > 0 {
					text += "\n" + strings.Join(groups, ", ")
				}
				if len(groups) == 0 && len(r.Authorization.Assignments.DirectRoleIDs) > 0 {
					text += "\nНазначены напрямую"
				}
				return exportString(text)
			},
			"organization": func(r domain.AccountAccessView) domain.ExportCell {
				return exportString(exportOrganization(r.Authorization.Organization))
			},
			"status": func(r domain.AccountAccessView) domain.ExportCell {
				if r.Account.Active {
					return exportString("Активен")
				}
				return exportString("Отключён")
			},
		})
	case "access-roles":
		store, ok := s.deps.Access.store.(interface {
			ListAccessRoles(context.Context, int64, domain.AccessPageQuery) (domain.RolePage, error)
		})
		if !ok {
			return domain.ExportDocument{}, unavailableExport()
		}
		page, e := store.ListAccessRoles(ctx, actor, q)
		return projectExport(in, domain.TableRows[domain.AccessRole]{Items: page.Items, HasMore: page.NextCursor != nil}, e, map[string]func(domain.AccessRole) domain.ExportCell{"name": func(r domain.AccessRole) domain.ExportCell { return exportString(r.Name) }, "description": func(r domain.AccessRole) domain.ExportCell { return exportString(r.Description) }, "permissions": func(r domain.AccessRole) domain.ExportCell {
			if len(r.PermissionKeys) == 0 {
				return exportString("Нет разрешений")
			}
			return exportString(fmt.Sprintf("Настраиваемый набор (%d)", len(r.PermissionKeys)))
		}, "scope": func(r domain.AccessRole) domain.ExportCell { return exportString("Действия") }})
	case "access-groups":
		store, ok := s.deps.Access.store.(interface {
			ListAccessGroups(context.Context, int64, domain.AccessPageQuery) (domain.GroupPage, error)
		})
		if !ok {
			return domain.ExportDocument{}, unavailableExport()
		}
		page, e := store.ListAccessGroups(ctx, actor, q)
		return projectExport(in, domain.TableRows[domain.AccessGroup]{Items: page.Items, HasMore: page.NextCursor != nil}, e, map[string]func(domain.AccessGroup) domain.ExportCell{"name": func(r domain.AccessGroup) domain.ExportCell { return exportString(r.Name) }, "description": func(r domain.AccessGroup) domain.ExportCell { return exportString(r.Description) }, "roles": func(r domain.AccessGroup) domain.ExportCell {
			if len(r.RoleIDs) == 0 {
				return exportString("Нет ролей")
			}
			ids := []string{}
			for _, id := range r.RoleIDs {
				ids = append(ids, fmt.Sprintf("ID %d", id))
			}
			return exportString(strings.Join(ids, ", "))
		}, "members": func(r domain.AccessGroup) domain.ExportCell { return exportString("—") }})
	}
	return domain.ExportDocument{}, invalidExport()
}
func exportOrganization(o *domain.OrganizationScope) string {
	if o == nil {
		return "Прежняя область доступа"
	}
	switch o.Kind {
	case "organization":
		return "Вся организация"
	case "none":
		return "Подразделение не назначено"
	case "ngdu":
		if o.NGDUID != nil {
			return "НГДУ " + strconv.FormatInt(*o.NGDUID, 10)
		}
	case "department":
		if o.NGDUID != nil && o.DepartmentID != nil {
			return "НГДУ " + strconv.FormatInt(*o.NGDUID, 10) + " / Цех " + strconv.FormatInt(*o.DepartmentID, 10)
		}
	}
	return "Не задана"
}
