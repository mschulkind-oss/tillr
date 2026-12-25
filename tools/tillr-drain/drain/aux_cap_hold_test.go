package drain

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
)

// auxCapHold runs the slot check and hold that the auxiliary callers (split call, repeated
// unfixed, rewrite call, left undone and filing read) run for one auxiliary run, and returns
// the decision it leaves.
func auxCapHold(p *planner, express bool, itemID, backend, seat string) Decision {
	d := Decision{ItemID: itemID, Seat: seat, Action: ActionHold, Reason: ReasonNoLane}
	if !auxiliaryAgentSlotOpen(p, express, itemID, backend, seat) {
		holdAuxiliaryAgentCap(p, &d)
	}
	return d
}

// A full or zero cap holds an auxiliary run with the reason of the cap that refused it. The
// hold names the cap, its active count and the runs holding it.
func TestAuxiliaryCapHoldReportsCapReason(t *testing.T) {
	runOn := func(id string, backend, seat string, workKeys ...string) internalplanner.ActiveRun {
		return internalplanner.ActiveRun{RunID: id, ItemID: "item-" + id, Backend: backend, Seat: seat, WorkKeys: workKeys}
	}
	cases := []struct {
		name     string
		backend  map[string]int
		seat     map[string]int
		work     map[string]int
		runs     map[string]internalplanner.ActiveRun
		itemID   string
		seatName string
		want     string
		capText  string
		deferred []string
	}{
		{name: "backend zero", backend: map[string]int{"fixture": 0}, itemID: "item-a", seatName: "design",
			want: drainmodel.ReasonBackendCapped, capText: "backend cap fixture (0/0)"},
		{name: "backend full", backend: map[string]int{"fixture": 1}, itemID: "item-a", seatName: "design",
			runs: map[string]internalplanner.ActiveRun{"run-b": runOn("run-b", "fixture", "build")}, want: drainmodel.ReasonBackendCapped,
			capText: "backend cap fixture (1/1)", deferred: []string{"run-b"}},
		{name: "seat zero", seat: map[string]int{"design": 0}, itemID: "item-a", seatName: "design",
			want: drainmodel.ReasonSeatCapped, capText: "seat cap design (0/0)"},
		{name: "seat full", seat: map[string]int{"design": 1}, itemID: "item-a", seatName: "design",
			runs: map[string]internalplanner.ActiveRun{"run-s": runOn("run-s", "other", "design")}, want: drainmodel.ReasonSeatCapped,
			capText: "seat cap design (1/1)", deferred: []string{"run-s"}},
		{name: "fixer work zero", work: map[string]int{"fixer": 0}, itemID: "fixer-w", seatName: "design",
			want: drainmodel.ReasonWorkCapped, capText: "work cap fixer (0/0)"},
		{name: "fixer work full", work: map[string]int{"fixer": 1}, itemID: "fixer-w", seatName: "design",
			runs: map[string]internalplanner.ActiveRun{"run-f": runOn("run-f", "other", "build", "fixer")}, want: drainmodel.ReasonWorkCapped,
			capText: "work cap fixer (1/1)", deferred: []string{"run-f"}},
	}
	for _, tc := range cases {
		for _, worktrees := range []bool{false, true} {
			name := tc.name
			if worktrees {
				name += " item worktrees"
			}
			t.Run(name, func(t *testing.T) {
				occ := internalplanner.OccupancySnapshot{Runs: tc.runs, ByBackend: map[string]int{}, BySeat: map[string]int{}}
				for _, r := range tc.runs {
					occ.ByBackend[r.Backend]++
					occ.BySeat[r.Seat]++
				}
				p := internalplanner.NewCapHoldProbe(Pass{ItemWorktrees: worktrees}, occ, tc.backend, tc.seat, tc.work, 2)
				d := auxCapHold(p, false, tc.itemID, "fixture", tc.seatName)
				if d.Action != ActionHold || d.Reason != tc.want {
					t.Fatalf("aux decision = %+v, want hold with reason %s", d, tc.want)
				}
				if !strings.Contains(d.CapHold, tc.capText) {
					t.Fatalf("aux CapHold = %q, want it to name %q", d.CapHold, tc.capText)
				}
				for _, run := range tc.deferred {
					if !strings.Contains(d.DeferredBy, run) {
						t.Fatalf("aux DeferredBy = %q, want the holding run %q", d.DeferredBy, run)
					}
				}
			})
		}
	}
}

// An auxiliary run refused because the ordinary pool is full, with no cap refusing it, is still
// held as agent-limit.
func TestAuxiliaryPoolFullStaysAgentLimit(t *testing.T) {
	occ := internalplanner.OccupancySnapshot{
		Ordinary:  map[string]string{"run-o": "lane-o"},
		ByBackend: map[string]int{}, BySeat: map[string]int{},
	}
	p := internalplanner.NewCapHoldProbe(Pass{ItemWorktrees: true}, occ, map[string]int{"fixture": 5}, nil, map[string]int{"fixer": 5}, 1)
	d := auxCapHold(p, false, "item-pool", "fixture", "design")
	if d.Reason != drainmodel.ReasonAgentLimit {
		t.Fatalf("aux decision reason = %q, want %s for a full ordinary pool", d.Reason, drainmodel.ReasonAgentLimit)
	}
	if !strings.Contains(d.CapHold, "ordinary pool cap (1/1)") {
		t.Fatalf("aux CapHold = %q, want the ordinary pool cap named", d.CapHold)
	}
}
