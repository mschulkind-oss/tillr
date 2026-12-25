package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// workAtomicHold runs the atomic claim check for one decision, as the claim transaction does.
func workAtomicHold(t *testing.T, ctx context.Context, storePath string, l *Loop, d Decision) (reason, capHold, waiting string) {
	t.Helper()
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		var cErr error
		reason, capHold, waiting, cErr = l.checkAtomicBackendSeatCaps(rd, time.Now(), nil, nil, nil, d)
		return cErr
	}); err != nil {
		t.Fatal(err)
	}
	return reason, capHold, waiting
}

// workClaimDecision is a single-node claim of itemID on the fixture backend and the build seat.
func workClaimDecision(itemID, runID, workflow string) Decision {
	return Decision{ItemID: itemID, Seat: "build", SelectedWorkflow: workflow, RunRequest: &run.Request{RunID: runID, Backend: "fixture", Seat: "build"}}
}

// A zero fixer cap holds the ad-hoc slot check and the atomic claim, and reports work-capped
// naming the cap, its count and its runs.
func TestZeroFixerWorkCapHoldsAdHocAndAtomicClaims(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	storeCapOp(t, f.storePath, runtimeconfig.WorkCaps, "fixer", runtimeconfig.CapOp{Kind: runtimeconfig.CapSetNumber, Cap: 0})

	ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-fix-zero", "lane-fix-zero", "fixer-zero", "fixture", "", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if ok || hold != "work cap fixer (0/0)" {
		t.Fatalf("ad-hoc fixer claim: ok=%v hold=%q, want refused at work cap fixer (0/0)", ok, hold)
	}
	reason, capHold, _ := workAtomicHold(t, ctx, f.storePath, l, workClaimDecision("fixer-zero", "run-fix-claim", ""))
	if reason != drainmodel.ReasonWorkCapped || capHold != "work cap fixer (0/0)" {
		t.Fatalf("atomic fixer claim: reason=%q capHold=%q, want work-capped at work cap fixer (0/0)", reason, capHold)
	}
}

// A zero mechanic cap holds the ad-hoc mechanic slot, and a zero workflow cap holds the atomic claim
// of an item that selected that workflow.
func TestZeroMechanicAndWorkflowWorkCapsHoldClaims(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	storeCapOp(t, f.storePath, runtimeconfig.WorkCaps, "mechanic", runtimeconfig.CapOp{Kind: runtimeconfig.CapSetNumber, Cap: 0})
	storeCapOp(t, f.storePath, runtimeconfig.WorkCaps, "scouted-design@v1", runtimeconfig.CapOp{Kind: runtimeconfig.CapSetNumber, Cap: 0})

	ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-mech-zero", "lane-mech-zero", "alert-zero", "fixture", "", "mechanic", "")
	if err != nil {
		t.Fatal(err)
	}
	if ok || hold != "work cap mechanic (0/0)" {
		t.Fatalf("ad-hoc mechanic claim: ok=%v hold=%q, want refused at work cap mechanic (0/0)", ok, hold)
	}
	reason, capHold, _ := workAtomicHold(t, ctx, f.storePath, l, workClaimDecision("item-wf-zero", "run-wf-zero", "scouted-design@v1"))
	if reason != drainmodel.ReasonWorkCapped || capHold != "work cap scouted-design@v1 (0/0)" {
		t.Fatalf("atomic workflow claim: reason=%q capHold=%q, want work-capped at scouted-design@v1 (0/0)", reason, capHold)
	}
}

// A positive fixer cap admits one fixer item. Its second parallel run counts once and is admitted,
// while a different fixer item is held at the full cap.
func TestPositiveFixerWorkCapCountsItemOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	storeCapOp(t, f.storePath, runtimeconfig.WorkCaps, "fixer", runtimeconfig.CapOp{Kind: runtimeconfig.CapSetNumber, Cap: 1})

	if ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-fix-one", "lane-fix-one", "fixer-one", "fixture", "", "triage", ""); err != nil || !ok {
		t.Fatalf("first fixer claim: ok=%v hold=%q err=%v, want admitted", ok, hold, err)
	}
	if ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-fix-two", "lane-fix-two", "fixer-two", "fixture", "", "triage", ""); err != nil || ok || !strings.Contains(hold, "work cap fixer (1/1)") {
		t.Fatalf("second fixer item: ok=%v hold=%q err=%v, want held at work cap fixer (1/1)", ok, hold, err)
	}
	if ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-fix-one-b", "lane-fix-one-b", "fixer-one", "fixture", "", "triage", ""); err != nil || !ok {
		t.Fatalf("parallel run of the counted fixer item: ok=%v hold=%q err=%v, want admitted", ok, hold, err)
	}
}

// A positive workflow cap holds the atomic claim of a new item at the full count, names the run
// holding the cap, and admits a run of the item already counted under it.
func TestPositiveWorkflowWorkCapHoldsNewItemAtomically(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	storeCapOp(t, f.storePath, runtimeconfig.WorkCaps, "scouted-design@v1", runtimeconfig.CapOp{Kind: runtimeconfig.CapSetNumber, Cap: 1})
	l.scale.extraRuns = map[string]internalplanner.ActiveRun{
		"run-other": {RunID: "run-other", LaneID: "lane-other", ItemID: "item-other", Backend: "fixture", Seat: "build", Pool: "ordinary", WorkKeys: []string{"scouted-design@v1"}},
	}

	reason, capHold, waiting := workAtomicHold(t, ctx, f.storePath, l, workClaimDecision("item-new", "run-new-wf", "scouted-design@v1"))
	if reason != drainmodel.ReasonWorkCapped || capHold != "work cap scouted-design@v1 (1/1)" || waiting != "run-other" {
		t.Fatalf("new item: reason=%q capHold=%q waiting=%q, want work-capped (1/1) held by run-other", reason, capHold, waiting)
	}
	if reason, _, _ := workAtomicHold(t, ctx, f.storePath, l, workClaimDecision("item-other", "run-other-next", "scouted-design@v1")); reason != "" {
		t.Fatalf("counted item's next run held: reason=%q", reason)
	}
}
