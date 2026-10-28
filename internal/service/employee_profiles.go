package service

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type EmployeeProfileStore interface {
	OrganizationTreePeople(context.Context, int64, domain.OrganizationTreeQuery) ([]domain.OrganizationTreePerson, error)
	ListPeople(context.Context, int64, domain.PeopleQuery) (domain.PeoplePage, error)
	EmployeeProfile(context.Context, int64, int64) (domain.EmployeeProfile, error)
}

func ValidateProfile(u *domain.UserAccessChange) error {
	if !u.Profile.Present {
		return nil
	}
	bad := func() error {
		return domain.NewError(domain.Invalid, "Некорректный профиль сотрудника")
	}
	p := u.Profile.Value
	if u.Profile.Null || !p.Revision.Present || p.Revision.Null || !p.JobTitle.Present || !p.ManagerID.Present || !p.Workplace.Present || p.Workplace.Null {
		return bad()
	}
	if u.ID == nil && p.Revision.Value != 0 || u.ID != nil && p.Revision.Value < 1 {
		return bad()
	}
	for _, v := range []domain.Field[string]{p.JobTitle, p.Workplace.Value.Organization, p.Workplace.Value.Division, p.Workplace.Value.Department} {
		if !v.Present || !v.Null && (!utf8.ValidString(v.Value) || utf8.RuneCountInString(strings.TrimSpace(v.Value)) > 200) {
			return bad()
		}
	}
	for _, part := range []struct {
		field domain.Field[string]
		code  string
	}{{p.FirstName, "profile_first_name_invalid"}, {p.LastName, "profile_last_name_invalid"}, {p.MiddleName, "profile_middle_name_invalid"}} {
		v := part.field
		if v.Present && !v.Null && (!utf8.ValidString(v.Value) || utf8.RuneCountInString(strings.TrimSpace(v.Value)) > 120) {
			return domain.NewError(domain.Invalid, part.code)
		}
	}
	if p.BirthDate.Present && !p.BirthDate.Null {
		v := strings.TrimSpace(p.BirthDate.Value)
		if v != "" {
			d, err := time.Parse(time.DateOnly, v)
			if err != nil || d.Year() < 1 || d.Format(time.DateOnly) != v || v > time.Now().UTC().Format(time.DateOnly) {
				return domain.NewError(domain.Invalid, "profile_birth_date_invalid")
			}
		}
	}
	r := p.Workplace.Value.Reference
	if r.Present && !r.Null && (!r.Value.NGDUID.Present || r.Value.NGDUID.Null || !r.Value.DepartmentID.Present) {
		return bad()
	}
	if !p.ManagerID.Null && (p.ManagerID.Value < 1 || u.ID != nil && p.ManagerID.Value == *u.ID) {
		return bad()
	}
	return nil
}
func NormalizeProfile(p domain.ProfileInput) domain.ManagedProfile {
	text := func(f domain.Field[string]) *string {
		v := strings.TrimSpace(f.Value)
		if f.Null || v == "" {
			return nil
		}
		return &v
	}
	var manager *int64
	if !p.ManagerID.Null {
		v := p.ManagerID.Value
		manager = &v
	}
	var ref *domain.WorkplaceReference
	if r := p.Workplace.Value.Reference; r.Present && !r.Null {
		ref = &domain.WorkplaceReference{NGDUID: r.Value.NGDUID.Value}
		if !r.Value.DepartmentID.Null {
			v := r.Value.DepartmentID.Value
			ref.DepartmentID = &v
		}
	}
	return domain.ManagedProfile{FirstName: text(p.FirstName), LastName: text(p.LastName), MiddleName: text(p.MiddleName), BirthDate: text(p.BirthDate), Revision: p.Revision.Value, JobTitle: text(p.JobTitle), Workplace: domain.Workplace{Reference: ref, Organization: text(p.Workplace.Value.Organization), Division: text(p.Workplace.Value.Division), Department: text(p.Workplace.Value.Department)}, ManagerID: manager}
}
func (a *Access) peopleStore(ctx context.Context) (EmployeeProfileStore, int64, error) {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || !p.Authenticated {
		return nil, 0, domain.NewError(domain.Unauthorized, "Войдите в систему")
	}
	if !a.Enabled() || p.AccountID == nil || p.Mechanism != "session" {
		return nil, 0, domain.NewError(domain.Forbidden, "Требуется персональный вход")
	}
	s, ok := a.store.(EmployeeProfileStore)
	if !ok {
		return nil, 0, domain.NewError(domain.Unavailable, "Справочник недоступен")
	}
	return s, *p.AccountID, nil
}
func (a *Access) ListPeople(ctx context.Context, q domain.PeopleQuery) (domain.PeoplePage, error) {
	s, id, e := a.peopleStore(ctx)
	if e != nil {
		return domain.PeoplePage{}, e
	}
	return s.ListPeople(ctx, id, q)
}
func (a *Access) EmployeeProfile(ctx context.Context, target int64) (domain.EmployeeProfile, error) {
	s, id, e := a.peopleStore(ctx)
	if e != nil {
		return domain.EmployeeProfile{}, e
	}
	return s.EmployeeProfile(ctx, id, target)
}

// ProfileDisplayName составляет отображаемое ФИО из непустых структурированных частей.
func ProfileDisplayName(p domain.ManagedProfile, fallback string) string {
	parts := []string{}
	for _, v := range []*string{p.LastName, p.FirstName, p.MiddleName} {
		if v != nil && *v != "" {
			parts = append(parts, *v)
		}
	}
	if len(parts) == 0 {
		return fallback
	}
	return strings.Join(parts, " ")
}
