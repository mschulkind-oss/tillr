package planner

// NewCapHoldProbe returns a planner that holds only the state a claim check reads: the cap
// maps, the occupancy snapshot and the ordinary pool limit. Drain tests use it to drive the
// real slot and cap checks, and so the hold reason they record, without a store or a pass.
func NewCapHoldProbe(tick Pass, occ OccupancySnapshot, backendCaps, seatCaps, workCaps map[string]int, runningAgentLimit int) *Planner {
	return &Planner{
		Tick:                 tick,
		RunningAgentLimit:    runningAgentLimit,
		ActiveOrdinaryAgents: occ.Ordinary,
		ActiveExpressAgents:  occ.Express,
		activeRuns:           occ.Runs,
		activeByBackend:      occ.ByBackend,
		activeBySeat:         occ.BySeat,
		backendCaps:          backendCaps,
		seatCaps:             seatCaps,
		workCaps:             workCaps,
		Assigned:             map[string]bool{},
	}
}
