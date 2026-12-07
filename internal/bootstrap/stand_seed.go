package bootstrap

import "github.com/effitech-pulse/pulse-backend/internal/service"

// NewStandSeed собирает операторский сценарий из typed ports без побочных эффектов.
// CLI до подключения свежего runtime reader и receipt adapters закрыт для writes.
func NewStandSeed(runtime service.StandSeedRuntimePort, phases service.StandSeedPhasePort) *service.StandSeed {
	return service.NewStandSeed(runtime, phases)
}

// NewStandSeedCollection wires existing Integrations; it creates no alternate ingest path.
func NewStandSeedCollection(store service.StandSeedCollectionStore, integrations *service.Integrations) *service.StandSeedCollection {
	return service.NewStandSeedCollection(store, integrations)
}
