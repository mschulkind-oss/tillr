package planner

import "testing"

// TestDocumentDeskCountUsesLiveOrNewlyAssignedAgents reproduces the distinction between
// a lane lease and a pool berth: an idle held desk remains exclusive to its owner, but only
// a live agent or a new assignment occupies running-agent capacity.
func TestDocumentDeskCountUsesLiveOrNewlyAssignedAgents(t *testing.T) {
	t.Parallel()
	const idle = "desk-idle"
	const live = "desk-live"
	const assigned = "desk-assigned"
	const unlaunched = "desk-unlaunched"
	p := &planner{
		Held:            map[string]bool{idle: true, live: true, assigned: true, unlaunched: true},
		unlaunchedLanes: map[string]bool{unlaunched: true},
		Assigned:        map[string]bool{assigned: true, "lane-ordinary": true},
		ActiveOrdinaryAgents: map[string]string{
			"run-ordinary": "lane-ordinary",
		},
		activeRuns: map[string]ActiveRun{
			"run-live":       {RunID: "run-live", LaneID: live, Pool: "desk"},
			"run-unlaunched": {RunID: "run-unlaunched", LaneID: unlaunched, Pool: "desk"},
			"run-ordinary":   {RunID: "run-ordinary", LaneID: "lane-ordinary", Pool: "ordinary"},
		},
	}

	if got := p.documentDeskCount(); got != 2 {
		t.Fatalf("documentDeskCount = %d, want 2 (live plus newly assigned)", got)
	}
	if !p.Held[idle] || !p.Held[unlaunched] {
		t.Fatal("documentDeskCount must not clear held lane leases")
	}
	if got := len(p.ActiveOrdinaryAgents); got != 1 {
		t.Fatalf("documentDeskCount changed ordinary active count to %d, want 1", got)
	}
}
