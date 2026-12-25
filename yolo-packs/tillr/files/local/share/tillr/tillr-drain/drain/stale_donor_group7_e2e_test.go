package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// evaluatorAtNodeOne is a two-stage workflow whose evaluator slot "evaluate" is node 1.
const evaluatorAtNodeOne = `{"name":"write-then-judge","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"},{"id":"evaluate","kind":"agent","seat":"review","access":"read_only","judge_classes":["verification-only"]}],"edges":[{"from_node":"work","to_node":"evaluate"}],"exit":{"requires_nodes":["work","evaluate"],"evaluator_slot":"evaluate"}}`

// D-ISD4 test group 7: an evaluator node carries decision.SplitDonor built on A. A design
// document update for item-a lands on trunk B before staging, so the donor is proved stale and
// dropped at staging on non-pool lane "item-a". Continue stays false, so the attempt starts clean
// at B. The continue flag itself is not observable from outside stageDispatches, so the test
// asserts its effects: the dropped donor, a clean HEAD at B and no carried file.
func TestStageDispatchesEvaluatorSplitDonorDroppedAtStaging(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	d.LaneID = "item-a"
	wf, err := decodeWorkflow([]byte(evaluatorAtNodeOne), "write-then-judge@v1")
	if err != nil {
		t.Fatalf("decode evaluator workflow: %v", err)
	}
	d.Workflow = wf
	d.NodeIndex = 1
	stale := offTrunkCommit(t, f.root, base, "stale-split.txt", "stale split\n")
	d.SplitDonor = &item.SplitDonor{SHA: stale, BaseSHA: base}
	tip := landItemADesignDoc(t, f)

	staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{})
	if err != nil {
		t.Fatalf("evaluator split donor stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("staged %d decisions, want 1", len(staged))
	}
	if staged[0].SplitDonor != nil {
		t.Fatalf("stale split donor %s was not dropped: %+v", stale, staged[0].SplitDonor)
	}
	wt := l.lanePath("item-a")
	if got := headOf(t, wt); got != tip {
		t.Fatalf("staged HEAD = %s, want trunk B %s", got, tip)
	}
	if _, err := os.Stat(filepath.Join(wt, "stale-split.txt")); !os.IsNotExist(err) {
		t.Fatalf("stale-split.txt carried into the attempt: %v", err)
	}
}
