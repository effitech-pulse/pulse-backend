package bootstrap

import (
	"context"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func buildUAMaintenance(ctx context.Context, store *postgres.Repository, access *service.UAAccess) func() {
	if access == nil || !domain.RBACEnforced(ctx) || !access.MaintenanceEnabled() {
		return nil
	}
	return service.StartUAMaintenance(ctx, store)
}
