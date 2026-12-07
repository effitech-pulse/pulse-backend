package service

import (
	"context"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *Integrations) Fields(ctx context.Context, id string) (domain.SourceFieldCatalog, error) {
	if e := requireFullApplicationScope(ctx, "integrations.read"); e != nil {
		return domain.SourceFieldCatalog{}, e
	}
	if strings.TrimSpace(id) == "" || len(id) > 200 {
		return domain.SourceFieldCatalog{}, domain.NewError(domain.Invalid, "invalid_source_id")
	}
	store, ok := s.store.(interface {
		SourceFieldsCatalog(context.Context, string) (domain.SourceFieldCatalog, error)
	})
	if !ok {
		return domain.SourceFieldCatalog{}, domain.NewError(domain.Unavailable, "source_fields_unavailable")
	}
	return store.SourceFieldsCatalog(ctx, id)
}
func (s *Integrations) SaveFields(ctx context.Context, id string, in domain.SourceFieldsUpdate) (domain.SourceFieldCatalog, error) {
	if e := requireFullApplicationScope(ctx, "integrations.update"); e != nil {
		return domain.SourceFieldCatalog{}, e
	}
	if strings.TrimSpace(id) == "" || len(id) > 200 || in.ExpectedRevision < 0 || len(in.Fields) < 1 || len(in.Fields) > 100 {
		return domain.SourceFieldCatalog{}, domain.NewError(domain.Invalid, "invalid_source_fields")
	}
	source, e := s.store.MutateSource(ctx, domain.SourceMutation{Kind: domain.SourceFieldsUpdateKind, Source: domain.TelemetrySource{ID: id}, FieldsUpdate: &in})
	if e != nil {
		return domain.SourceFieldCatalog{}, e
	}
	return domain.SourceFieldCatalog{SourceID: source.ID, Revision: source.ProfileVersion, Fields: domain.SourceFields(source)}, nil
}
