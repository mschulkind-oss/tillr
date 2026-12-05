package drain_test

import (
	"context"
	"os"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

// TestReturnedAttemptOnAnAlreadyJudgedHeadIsStillANoOp is the other half of the rule: the
// equal-head refusal stands when the gate already answered that head. The first run commits
// and the gate fails it; the returned run reports done without changing anything, so its head
// is the one the gate judged, and it is refused as `candidate-no-op` without a second gate run.
func TestReturnedAttemptOnAnAlreadyJudgedHeadIsStillANoOp(t *testing.T) {
	adapter := stub(t, "adapter", counting+`case "$TILLR_RUN_ID" in
 *-a1-n1)
`+committingAdapterBody+` ;;
esac
printf 'RESULT: done\n'
`)
	f := newLoopFixture(t, adapter)
	t.Cleanup(func() { cleanupStoreRuns(t, f.store) })
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
	stage := &recordingStager{passStager: passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"candidate.txt"}}, limit: 3}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stage.stop = cancel
	loop := f.newLoopWith(t, 1, f.steps(t, always(t, "gate", 1), always(t, "land", 0), always(t, "verdict", 0)), stage, os.Stderr)

	result, err := loop.Run(ctx)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	steps := map[string]string{}
	for _, r := range refusalsOf(t, eventsOf(t, f.store)) {
		steps[r.runID] = r.step
	}
	if steps["run-item_041-a1-n1"] != drain.RefusalGate || steps["run-item_041-a2-n1"] != drain.RefusalNoOp {
		t.Fatalf("refusals %v, want a1 refused by the gate and a2 refused as %s on the head the gate already judged: %s", steps, drain.RefusalNoOp, result.Detail)
	}
	if n := countMatching(lines(t, f.count), "gate --item"); n != 1 {
		t.Fatalf("the gate ran %d times, want once: the unchanged head was gated again: %s", n, result.Detail)
	}
}
