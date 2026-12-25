package planner

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// A zero cap pauses its key: it holds every new claim there at the planner preview while
// the active runs finish, and reports its own reason rather than agent-limit.
func TestZeroBackendAndSeatCapHoldNewClaimsAtPreview(t *testing.T) {
	t.Parallel()

	p := &planner{
		Tick:                 Pass{ItemWorktrees: true},
		RunningAgentLimit:    4,
		ActiveOrdinaryAgents: map[string]string{},
		backendCaps:          map[string]int{"agy-build": 0},
		seatCaps:             map[string]int{"review": 0},
		activeByBackend:      map[string]int{},
		activeBySeat:         map[string]int{},
		activeRuns:           map[string]ActiveRun{},
	}

	if p.capCheckOpen("agy-build", "build", "run-b1", WorkClaim{}) {
		t.Fatal("zero backend cap should hold a new claim on agy-build")
	}
	if got, want := p.lastCapHold, "backend cap agy-build (0/0)"; got != want {
		t.Fatalf("lastCapHold = %q, want %q", got, want)
	}
	if got := p.capHoldReason(); got != drainmodel.ReasonBackendCapped {
		t.Fatalf("capHoldReason = %q, want %q", got, drainmodel.ReasonBackendCapped)
	}
	if p.agentSlotOpenFor(false, false, false, "run-b2", "agy-build", "build", WorkClaim{}) {
		t.Fatal("agent slot should be closed by the zero backend cap")
	}

	if p.capCheckOpen("agy-other", "review", "run-s1", WorkClaim{}) {
		t.Fatal("zero seat cap should hold a new claim in seat review")
	}
	if got, want := p.lastCapHold, "seat cap review (0/0)"; got != want {
		t.Fatalf("lastCapHold = %q, want %q", got, want)
	}
	if got := p.capHoldReason(); got != drainmodel.ReasonSeatCapped {
		t.Fatalf("capHoldReason = %q, want %q", got, drainmodel.ReasonSeatCapped)
	}
}

// A key with no entry in the cap map (no cap, including a stored null) never holds a claim.
func TestKeyWithoutCapIsUncapped(t *testing.T) {
	t.Parallel()

	p := &planner{
		backendCaps:     map[string]int{"agy-review": 1},
		seatCaps:        map[string]int{},
		activeByBackend: map[string]int{"agy-build": 5},
		activeBySeat:    map[string]int{"build": 5},
		activeRuns:      map[string]ActiveRun{},
	}
	if !p.capCheckOpen("agy-build", "build", "run-free", WorkClaim{}) {
		t.Fatalf("a key absent from the cap maps should be uncapped; hold=%q", p.lastCapHold)
	}
	if p.lastCapReason != "" {
		t.Fatalf("lastCapReason = %q after an uncapped claim, want empty", p.lastCapReason)
	}
}

// A cap lowered below its active runs leaves those runs running and holds the next claim,
// naming the cap, the active count and the runs holding it.
func TestLoweredCapKeepsActiveRunsAndHoldsNextClaim(t *testing.T) {
	t.Parallel()

	p := &planner{
		backendCaps:     map[string]int{"agy-build": 1},
		seatCaps:        map[string]int{},
		activeByBackend: map[string]int{"agy-build": 2},
		activeBySeat:    map[string]int{},
		activeRuns: map[string]ActiveRun{
			"run-a": {RunID: "run-a", LaneID: "lane-a", Backend: "agy-build", Seat: "build"},
			"run-b": {RunID: "run-b", LaneID: "lane-b", Backend: "agy-build", Seat: "build"},
		},
	}
	if !p.capCheckOpen("agy-build", "build", "run-a", WorkClaim{}) {
		t.Fatal("an already-active run must not be held by the lowered cap")
	}
	if p.capCheckOpen("agy-build", "build", "run-new", WorkClaim{}) {
		t.Fatal("a new claim over the lowered cap should be held")
	}
	if got, want := p.lastCapHold, "backend cap agy-build (2/1)"; got != want {
		t.Fatalf("lastCapHold = %q, want %q", got, want)
	}
	if !strings.Contains(p.lastCapDeferred, "run-a") || !strings.Contains(p.lastCapDeferred, "run-b") {
		t.Fatalf("lastCapDeferred = %q, want both holding runs named", p.lastCapDeferred)
	}
	if got := p.capHoldReason(); got != drainmodel.ReasonBackendCapped {
		t.Fatalf("capHoldReason = %q, want %q", got, drainmodel.ReasonBackendCapped)
	}
}

// CapRoom starts from the active counts, admits one claim per free slot under a zero or
// positive cap, and refuses the rest. A key without a cap never refuses.
func TestCapRoomAdmitsOnlyWhatCapsHaveRoomFor(t *testing.T) {
	t.Parallel()

	snap := OccupancySnapshot{
		ByBackend: map[string]int{"agy-build": 1},
		BySeat:    map[string]int{"build": 1},
	}
	room := NewCapRoom(snap, map[string]int{"agy-build": 2, "agy-zero": 0}, map[string]int{"build": 2})

	if !room.Fits("agy-build", "build") {
		t.Fatal("first child should fit: backend 1/2, seat 1/2")
	}
	room.Claim("agy-build", "build")
	if room.Fits("agy-build", "build") {
		t.Fatal("second child should not fit: backend 2/2")
	}
	if room.Fits("agy-zero", "build") {
		t.Fatal("zero backend cap should refuse every child on that backend")
	}
	if !room.Fits("agy-free", "") {
		t.Fatal("a backend and seat with no cap should always fit")
	}
}
