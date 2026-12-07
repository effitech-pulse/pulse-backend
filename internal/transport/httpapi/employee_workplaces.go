package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type workplaceOptionsStore interface {
	WorkplaceOptions(context.Context, int64) (domain.WorkplaceOptions, error)
}

func (s *Server) authWorkplaces(c *gin.Context) error {
	c.Header("Cache-Control", "no-store")
	management, actor, e := s.Access.ManagementStore(c.Request.Context())
	if e != nil {
		return e
	}
	store, ok := management.(workplaceOptionsStore)
	if !ok {
		return domain.NewError(domain.Unavailable, "Справочник недоступен")
	}
	v, e := store.WorkplaceOptions(c.Request.Context(), actor)
	if e != nil {
		return e
	}
	type ref struct {
		ID   decimal `json:"id"`
		Name string  `json:"name"`
	}
	type pair struct {
		NGDUID       decimal `json:"ngdu_id"`
		DepartmentID decimal `json:"department_id"`
	}
	out := struct {
		NGDUs       []ref  `json:"ngdus"`
		Departments []ref  `json:"departments"`
		Pairs       []pair `json:"pairs"`
	}{[]ref{}, []ref{}, []pair{}}
	for _, r := range v.NGDUs {
		out.NGDUs = append(out.NGDUs, ref{decimal(r.ID), r.Name})
	}
	for _, r := range v.Departments {
		out.Departments = append(out.Departments, ref{decimal(r.ID), r.Name})
	}
	for _, p := range v.Pairs {
		out.Pairs = append(out.Pairs, pair{decimal(p.NGDUID), decimal(p.DepartmentID)})
	}
	return writeJSON(c, 200, out)
}
