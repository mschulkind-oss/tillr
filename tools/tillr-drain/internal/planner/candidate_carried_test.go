package planner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// TestCandidateCarriedKindClearsStaleHoldsAndConflictBindings pins D-RHV2: a carried candidate
// drops every pre-rewrite hold and conflict/reopen binding. Gate/land eligibility is asserted in
// the drain package, which may import gateland.
func TestCandidateCarriedKindClearsStaleHoldsAndConflictBindings(t *testing.T) {
	t.Parallel()
	const runID, itemID = "run-carried-1", "item-carried-1"
	now := time.UnixMilli(1_800_000_000_000).UTC()
	oldCand := judgesettle.Candidate{ItemID: itemID, RunID: runID, LaneID: "lane-1", BaseSHA: "old-base", HeadSHA: "old-head"}
	work := &PendingWork{
		Decision:         Decision{ItemID: itemID, LaneID: "lane-1", RunRequest: &run.Request{RunID: runID, ItemID: itemID, LaneID: "lane-1"}},
		BaseSHA:          "old-base",
		Candidate:        &oldCand,
		Gated:            true,
		DirtyHold:        &DirtyHold{Root: "/tmp/dirty", Candidate: oldCand},
		RedCapHold:       &RedCapHold{Root: "/tmp/cap", Candidate: oldCand},
		RepairHold:       &RepairHold{ItemID: itemID, Cause: "conflict"},
		GateStall:        &GateStallHold{Candidate: oldCand, HeadTree: "tree-old", GatesInFlight: 1},
		ConflictHeadSHA:  "old-head",
		ConflictTrunkSHA: "old-trunk",
		ConflictPaths:    []string{"a.go"},
		ReopenedHeadSHA:  "old-head",
		ReopenedBaseSHA:  "old-base",
	}
	state := NewPendingHistoryState()
	state.Works[itemID] = work
	state.ByRun[runID] = work

	carried := judgesettle.Candidate{ItemID: itemID, RunID: runID, LaneID: "lane-1", BaseSHA: "new-base", HeadSHA: "new-head"}
	payload, err := json.Marshal(carried)
	if err != nil {
		t.Fatal(err)
	}
	if err := FoldPendingHistory(nil, 0, state, []event.Event{
		{Kind: runhistory.CandidateCarriedKind, ObjectType: "run", ObjectID: ptr(runID), Payload: payload, At: now, Seq: 1},
	}); err != nil {
		t.Fatal(err)
	}

	got := state.ByRun[runID]
	if got == nil {
		t.Fatal("carried work missing from ByRun")
	}
	if got.DirtyHold != nil || got.RedCapHold != nil || got.RepairHold != nil || got.GateStall != nil {
		t.Fatalf("stale holds survived CandidateCarriedKind: dirty=%v redcap=%v repair=%v stall=%v",
			got.DirtyHold, got.RedCapHold, got.RepairHold, got.GateStall)
	}
	if got.ConflictHeadSHA != "" || got.ConflictTrunkSHA != "" || got.ConflictPaths != nil {
		t.Fatalf("conflict bindings survived: head=%q trunk=%q paths=%v", got.ConflictHeadSHA, got.ConflictTrunkSHA, got.ConflictPaths)
	}
	if got.ReopenedHeadSHA != "" || got.ReopenedBaseSHA != "" {
		t.Fatalf("reopen bindings survived: head=%q base=%q", got.ReopenedHeadSHA, got.ReopenedBaseSHA)
	}
	if got.BaseSHA != "new-base" || got.Candidate == nil || got.Candidate.HeadSHA != "new-head" {
		t.Fatalf("carried bindings not replaced: base=%q candidate=%+v", got.BaseSHA, got.Candidate)
	}
	if got.Gated || got.JudgeLanded || got.Examining || got.Examiner != nil {
		t.Fatalf("carried candidate kept gate/examiner state: %+v", got)
	}
}

func TestCandidateCarriedObservedTrunkOnlyPreservesGate(t *testing.T) {
	t.Parallel()
	const runID, itemID = "run-carried-observed", "item-carried-observed"
	now := time.UnixMilli(1_800_000_000_000).UTC()
	cand := judgesettle.Candidate{ItemID: itemID, RunID: runID, LaneID: "lane-1", BaseSHA: "same-base", HeadSHA: "same-head", ObservedTrunk: "old-tip"}
	work := &PendingWork{
		Decision: Decision{ItemID: itemID, LaneID: "lane-1", RunRequest: &run.Request{RunID: runID, ItemID: itemID, LaneID: "lane-1"}},
		BaseSHA:  cand.BaseSHA, Candidate: &cand, Gated: true, JudgeLanded: true,
	}
	state := NewPendingHistoryState()
	state.Works[itemID] = work
	state.ByRun[runID] = work
	payload := []byte(`{"base_sha":"same-base","head_sha":"same-head","observed_trunk":"new-tip","gate_binding_changed":false}`)
	if err := FoldPendingHistory(nil, 0, state, []event.Event{
		{Kind: runhistory.CandidateCarriedKind, ObjectType: "run", ObjectID: ptr(runID), Payload: payload, At: now, Seq: 1},
	}); err != nil {
		t.Fatal(err)
	}

	got := state.ByRun[runID]
	if got.Candidate == nil || got.Candidate.ObservedTrunk != "new-tip" {
		t.Fatalf("observed trunk was not refreshed: %+v", got.Candidate)
	}
	if !got.Gated || !got.JudgeLanded {
		t.Fatalf("unchanged gate binding was invalidated: gated=%v judgeLanded=%v", got.Gated, got.JudgeLanded)
	}
}

// TestCarriedCandidateWarmCacheMatchesColdFold pins D-RHV2 cache parity: a warm incremental fold
// of a carried restart must equal a cold fold from sequence zero.
func TestCarriedCandidateWarmCacheMatchesColdFold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const runID, itemID = "run-warm-1", "item-warm-1"
	now := time.UnixMilli(1_800_000_000_000).UTC()
	oldCand := judgesettle.Candidate{ItemID: itemID, RunID: runID, LaneID: "lane-1", BaseSHA: "old-base", HeadSHA: "old-head"}
	work := PendingWork{
		Decision: Decision{ItemID: itemID, LaneID: "lane-1", RunRequest: &run.Request{RunID: runID, ItemID: itemID, LaneID: "lane-1"}},
		BaseSHA:  "old-base",
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if err := runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, runID, work, now); err != nil {
			return err
		}
		return runhistory.AppendEffect(tx, lanepool.DirtyHeldKind, runID, DirtyHold{Root: "/tmp/dirty", Candidate: oldCand}, now.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}

	// Warm the cache with the pre-rewrite history.
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		_, err := LoadFoldedPendingHistoryStateCached(r, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// The carried restart appends the rewritten binding after the cached prefix.
	carried := judgesettle.Candidate{ItemID: itemID, RunID: runID, LaneID: "lane-1", BaseSHA: "new-base", HeadSHA: "new-head"}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		return runhistory.AppendEffect(tx, runhistory.CandidateCarriedKind, runID, carried, now.Add(2*time.Second))
	}); err != nil {
		t.Fatal(err)
	}

	var warm, cold *PendingHistoryState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		if warm, err = LoadFoldedPendingHistoryStateCached(r, true); err != nil {
			return err
		}
		// Cold: a fresh fold from sequence zero, what a restarted process would compute.
		cold = NewPendingHistoryState()
		return FoldPendingHistory(r, 0, cold, nil)
	}); err != nil {
		t.Fatal(err)
	}
	w, c := warm.ByRun[runID], cold.ByRun[runID]
	if w == nil || c == nil {
		t.Fatalf("missing carried work: warm=%v cold=%v", w != nil, c != nil)
	}
	if w.DirtyHold != nil || c.DirtyHold != nil {
		t.Fatalf("DirtyHold survived the carry: warm=%v cold=%v", w.DirtyHold, c.DirtyHold)
	}
	if !reflect.DeepEqual(w, c) {
		t.Fatalf("warm cache diverged from cold fold:\nwarm=%+v\ncold=%+v", w, c)
	}
}

func ptr(s string) *string { return &s }
