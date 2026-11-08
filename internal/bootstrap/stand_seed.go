package bootstrap

import "github.com/effitech-pulse/pulse-backend/internal/service"

// NewStandSeed собирает операторский сценарий из typed ports без побочных эффектов.
// CLI до подключения свежего runtime reader и receipt adapters закрыт для writes.
func NewStandSeed(runtime service.StandSeedRuntimePort, phases service.StandSeedPhasePort) *service.StandSeed {
	return service.NewStandSeed(runtime, phases)
}
