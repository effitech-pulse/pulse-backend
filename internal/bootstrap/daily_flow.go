package bootstrap

import (
	"context"
	"fmt"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/dailyflow"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func assembleDailyFlow(ctx context.Context, c config.Config, catalog *service.Catalog, scope service.FundScope, now time.Time, standStores ...standDailyStore) (*service.DailyFlow, error) {
	if err := config.ValidateDailyFlow(c); err != nil {
		return nil, err
	}
	if c.DailyFlowMode == "off" || c.DailyFlowMode == "" {
		return service.NewDailyFlow(catalog, scope, nil, nil, "off"), nil
	}
	if c.DailyFlowMode == "stand_telemetry" {
		if len(standStores) != 1 || standStores[0] == nil {
			return nil, fmt.Errorf("stand daily telemetry reader required")
		}
		return service.NewStandTelemetryDailyFlow(catalog, standStores[0], spreadsheet.DailyFlowWriter{}), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if c.DailyFlowMode == "stand_synthetic" {
		if len(standStores) != 1 || standStores[0] == nil {
			return nil, fmt.Errorf("stand daily receipt reader required")
		}
		retained, e := dailyflow.NewDev(now)
		if e != nil {
			return nil, e
		}
		profile, e := standStores[0].StandSeedDailyFlowProfile(ctx, c.StandSeedTargetID, c.StandSeedRecipeSHA256, retained.Profile())
		if e != nil {
			return nil, e
		}
		provider, e := service.NewStandDailyFlowProvider(profile, c.StandSeedTargetID, c.StandSeedRecipeSHA256, standStores[0], retained)
		if e != nil {
			return nil, e
		}
		if e = service.ValidateDailyFlowCohort(ctx, scope, profile); e != nil {
			return nil, e
		}
		return service.NewDailyFlow(catalog, scope, provider, spreadsheet.DailyFlowWriter{}, c.DailyFlowMode), nil
	}
	var p *dailyflow.Provider
	var err error
	if c.DailyFlowMode == "dev_synthetic" {
		p, err = dailyflow.NewDev(now)
	} else {
		p, err = dailyflow.New(now)
	}
	if err != nil {
		return nil, err
	}
	if err = service.ValidateDailyFlowCohort(ctx, scope, p.Profile()); err != nil {
		return nil, err
	}
	return service.NewDailyFlow(catalog, scope, p, spreadsheet.DailyFlowWriter{}, c.DailyFlowMode), nil
}

type standDailyStore interface {
	service.StandSeedDailyReader
	service.StandTelemetryDailyReader
	StandSeedDailyFlowProfile(context.Context, string, string, domain.DailyFlowProfile) (domain.DailyFlowProfile, error)
}

func buildDailyFlow(ctx context.Context, c config.Config, catalog *service.Catalog, scope service.FundScope, now time.Time, standStores ...standDailyStore) (*service.DailyFlow, error) {
	flow, e := assembleDailyFlow(ctx, c, catalog, scope, now, standStores...)
	if e != nil {
		return nil, e
	}
	for _, store := range standStores {
		if fund, ok := store.(service.FundDailyStore); ok {
			flow.WithFundStore(fund)
		}
	}
	return flow, nil
}
