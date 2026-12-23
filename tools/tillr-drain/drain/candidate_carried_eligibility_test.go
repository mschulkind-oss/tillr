package drain

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
)

// TestCarriedCandidateIsGateEligibleNotLandEligible pins D-RHV2's eligibility invariant: after a
// carry clears the nine stale hold and conflict/reopen fields, the carried candidate is
// gate-eligible and is not land-eligible until a fresh gate verdict arrives.
func TestCarriedCandidateIsGateEligibleNotLandEligible(t *testing.T) {
	t.Parallel()
	const runID, itemID = "run-elig-1", "item-elig-1"
	now := time.UnixMilli(1_800_000_000_000).UTC()
	oldCand := judgesettle.Candidate{ItemID: itemID, RunID: runID, LaneID: "lane-1", BaseSHA: "old-base", HeadSHA: "old-head"}
	work := &internalplanner.PendingWork{
		Decision:         Decision{ItemID: itemID, LaneID: "lane-1", RunRequest: &run.Request{RunID: runID, ItemID: itemID, LaneID: "lane-1"}},
		BaseSHA:          "old-base",
		Candidate:        &oldCand,
		Gated:            true,
		DirtyHold:        &internalplanner.DirtyHold{Root: "/tmp/dirty", Candidate: oldCand},
		RedCapHold:       &internalplanner.RedCapHold{Root: "/tmp/cap", Candidate: oldCand},
		RepairHold:       &internalplanner.RepairHold{ItemID: itemID, Cause: "conflict"},
		GateStall:        &internalplanner.GateStallHold{Candidate: oldCand, HeadTree: "tree-old", GatesInFlight: 1},
		ConflictHeadSHA:  "old-head",
		ConflictTrunkSHA: "old-trunk",
		ConflictPaths:    []string{"a.go"},
		ReopenedHeadSHA:  "old-head",
		ReopenedBaseSHA:  "old-base",
	}
	state := internalplanner.NewPendingHistoryState()
	state.Works[itemID] = work
	state.ByRun[runID] = work

	carried := judgesettle.Candidate{ItemID: itemID, RunID: runID, LaneID: "lane-1", BaseSHA: "new-base", HeadSHA: "new-head"}
	payload, err := json.Marshal(carried)
	if err != nil {
		t.Fatal(err)
	}
	if err := internalplanner.FoldPendingHistory(nil, 0, state, []event.Event{
		{Kind: runhistory.CandidateCarriedKind, ObjectType: "run", ObjectID: ptrString(runID), Payload: payload, At: now, Seq: 1},
	}); err != nil {
		t.Fatal(err)
	}
	got := state.ByRun[runID]
	if got == nil {
		t.Fatal("carried work missing")
	}
	elig := pendingEligibility(got)
	if !gateland.GateEligible(elig, runID) {
		t.Fatalf("carried candidate not GateEligible: %+v", elig)
	}
	if gateland.LandEligible(elig, runID) {
		t.Fatalf("carried candidate must not be LandEligible before a gate verdict: %+v", elig)
	}
}

func ptrString(s string) *string { return &s }
