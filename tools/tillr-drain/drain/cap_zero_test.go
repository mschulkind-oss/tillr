package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// storeCapOp stores one cap override through the same merge the `tillr drain alloc` face uses.
func storeCapOp(t *testing.T, storePath, mapName, name string, op runtimeconfig.CapOp) {
	t.Helper()
	op.Map, op.Name = mapName, name
	if _, err := runtimeconfig.MergeCaps(context.Background(), storePath, []runtimeconfig.CapOp{op}, "test", time.Now(), false); err != nil {
		t.Fatal(err)
	}
}

// atomicCapHold runs the atomic claim check for one backend and seat, as the claim transaction does.
func atomicCapHold(t *testing.T, ctx context.Context, storePath string, l *Loop, backend, seat string) (reason, capHold string) {
	t.Helper()
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	claim := Decision{ItemID: "item-claim-zero", Seat: seat, RunRequest: &run.Request{RunID: "run-claim-zero", Backend: backend, Seat: seat}}
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		var cErr error
		reason, capHold, _, cErr = l.checkAtomicBackendSeatCaps(rd, time.Now(), nil, nil, nil, claim)
		return cErr
	}); err != nil {
		t.Fatal(err)
	}
	return reason, capHold
}

// A zero backend cap holds the ad-hoc slot check and the atomic claim, and reports backend-capped.
func TestZeroBackendCapHoldsAdHocAndAtomicClaims(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.BackendCaps = map[string]int{"fixture": 0}

	ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-zero-1", "lane-zero-1", "item-zero-1", "fixture", "", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if ok || hold != "backend cap fixture (0/0)" {
		t.Fatalf("ad-hoc slot on a zero-capped backend: ok=%v hold=%q, want refused at backend cap fixture (0/0)", ok, hold)
	}
	reason, capHold := atomicCapHold(t, ctx, f.storePath, l, "fixture", "build")
	if reason != drainmodel.ReasonBackendCapped || !strings.Contains(capHold, "backend cap fixture (0/0)") {
		t.Fatalf("atomic claim: reason=%q capHold=%q, want backend-capped naming fixture (0/0)", reason, capHold)
	}
}

// A zero seat cap, stored as an override, holds the ad-hoc slot and the atomic claim and reports
// seat-capped. Storing null then removes the cap, so the same checks admit the claim.
func TestStoredZeroSeatCapHoldsThenNoneLeavesUncapped(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	storeCapOp(t, f.storePath, runtimeconfig.SeatCaps, "build", runtimeconfig.CapOp{Kind: runtimeconfig.CapSetNumber, Cap: 0})

	ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-seat-zero", "lane-seat-zero", "item-seat-zero", "", "build", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if ok || hold != "seat cap build (0/0)" {
		t.Fatalf("ad-hoc slot in a zero-capped seat: ok=%v hold=%q, want refused at seat cap build (0/0)", ok, hold)
	}
	reason, capHold := atomicCapHold(t, ctx, f.storePath, l, "fixture", "build")
	if reason != drainmodel.ReasonSeatCapped || !strings.Contains(capHold, "seat cap build (0/0)") {
		t.Fatalf("atomic claim: reason=%q capHold=%q, want seat-capped naming build (0/0)", reason, capHold)
	}

	storeCapOp(t, f.storePath, runtimeconfig.SeatCaps, "build", runtimeconfig.CapOp{Kind: runtimeconfig.CapNone})
	ok, hold, err = l.tryAcquireAdHocCapSlot(ctx, "run-seat-none", "lane-seat-none", "item-seat-none", "", "build", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("a stored null should leave the seat uncapped; hold=%q", hold)
	}
	if reason, capHold := atomicCapHold(t, ctx, f.storePath, l, "fixture", "build"); reason != "" || capHold != "" {
		t.Fatalf("atomic claim after null: reason=%q capHold=%q, want no hold", reason, capHold)
	}
}

// A stored null over a policy zero removes the baseline pause: the key is uncapped.
func TestStoredNullOverPolicyZeroLeavesBackendUncapped(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.BackendCaps = map[string]int{"fixture": 0}
	storeCapOp(t, f.storePath, runtimeconfig.BackendCaps, "fixture", runtimeconfig.CapOp{Kind: runtimeconfig.CapNone})

	ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-null-1", "lane-null-1", "item-null-1", "fixture", "", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("a stored null over a policy zero should be uncapped; hold=%q", hold)
	}
}

// Lowering a cap below its active runs leaves those runs alone and holds the next claim, naming
// the cap and its active count.
func TestLoweredCapLeavesActiveAdHocRunsAndHoldsNext(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	storeCapOp(t, f.storePath, runtimeconfig.BackendCaps, "fixture", runtimeconfig.CapOp{Kind: runtimeconfig.CapSetNumber, Cap: 2})
	for _, id := range []string{"run-low-1", "run-low-2"} {
		ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, id, "lane-"+id, "item-"+id, "fixture", "", "triage", "")
		if err != nil || !ok {
			t.Fatalf("claim %s under cap 2: ok=%v hold=%q err=%v", id, ok, hold, err)
		}
	}
	storeCapOp(t, f.storePath, runtimeconfig.BackendCaps, "fixture", runtimeconfig.CapOp{Kind: runtimeconfig.CapSetNumber, Cap: 1})

	ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-low-3", "lane-low-3", "item-low-3", "fixture", "", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if ok || hold != "backend cap fixture (2/1)" {
		t.Fatalf("claim over a lowered cap: ok=%v hold=%q, want refused at backend cap fixture (2/1)", ok, hold)
	}
	if n := len(l.scale.extraRuns); n != 2 {
		t.Fatalf("active ad-hoc runs = %d after lowering the cap, want both kept (2)", n)
	}
}

// A parallel group starts only the children a backend cap has room for. The capped child stays
// out of the group, so a later pass can start it.
func TestParallelGroupStartsOnlyChildrenWithCapRoom(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Policy = &Policy{
		Seats: map[string]string{"build": "fixture", "verify": "capped"},
		Backends: map[string]Backend{
			"fixture": {Adapter: "true", WorkingDir: WorktreeDir},
			"capped":  {Adapter: "true", WorkingDir: WorktreeDir},
		},
		BackendCaps: map[string]int{"capped": 0},
	}
	wf := &Workflow{
		Name:    "parallel-cap-test",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "scout/a", Kind: "agent", Seat: "build", Access: "read_only"},
			{ID: "scout/b", Kind: "agent", Seat: "build", Access: "read_only"},
			{ID: "scout/c", Kind: "agent", Seat: "verify", Access: "read_only"},
			{ID: "verify", Kind: "agent", Seat: "build", Access: "read_only"},
		},
		Edges: []WorkflowEdge{
			{From: "scout/a", To: "verify"},
			{From: "scout/b", To: "verify"},
			{From: "scout/c", To: "verify"},
		},
		Exit: &WorkflowExit{RequiresNodes: []string{"scout/a", "scout/b", "scout/c", "verify"}, EvaluatorSlot: "verify"},
	}
	d := Decision{
		ItemID:    "item-a",
		LaneID:    "lane-1",
		Attempt:   1,
		Workflow:  wf,
		NodeIndex: 0,
		RunRequest: &run.Request{
			RunID:      "run-item-a-a1-n1",
			ItemID:     "item-a",
			LaneID:     "lane-1",
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return l.claimParallelWithWorks(tx, &d, l.rotationLanes(), nil, nil, nil)
	})
	var got []string
	for _, node := range d.Parallel {
		got = append(got, node.RunRequest.NodeID)
	}
	if strings.Join(got, ",") != "scout/b" {
		t.Fatalf("parallel children = %v, want only scout/b (the capped scout/c stays ready)", got)
	}
}
