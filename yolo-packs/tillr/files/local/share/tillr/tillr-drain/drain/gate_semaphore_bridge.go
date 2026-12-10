package drain

import "github.com/mschulkind-oss/tillr-drain/internal/gateland"

const (
	DefaultMaxConcurrentGates = gateland.DefaultMaxConcurrentGates
	DefaultReservedGateSlots  = gateland.DefaultReservedGateSlots
	DefaultFastGateSlots      = gateland.DefaultFastGateSlots
	DefaultKeepWarmThreshold  = gateland.DefaultKeepWarmThreshold

	GateTierTrunkRepair = gateland.GateTierTrunkRepair
	GateTierExpress     = gateland.GateTierExpress
	GateTierOrdinary    = gateland.GateTierOrdinary
)

type (
	GateTier              = gateland.GateTier
	GatePriority          = gateland.GatePriority
	GatePermit            = gateland.GatePermit
	GateSemaphore         = gateland.GateSemaphore
	GateSemaphoreSnapshot = gateland.GateSemaphoreSnapshot
	GateSemaphoreStats    = gateland.GateSemaphoreStats
)

func NewGateSemaphore(ordinaryCap int) *GateSemaphore {
	return gateland.NewGateSemaphore(ordinaryCap)
}

func NewGateSemaphoreWithPools(ordinaryCap, reservedCap, fastCap int) *GateSemaphore {
	return gateland.NewGateSemaphoreWithPools(ordinaryCap, reservedCap, fastCap)
}

func IsFastGatePaths(paths []string) bool {
	return gateland.IsFastGatePaths(paths)
}
