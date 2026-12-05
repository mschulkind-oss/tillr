package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

func designAnswerGraphFixture(t *testing.T, itemID string) (*Loop, graphwire.Writer) {
	t.Helper()
	l := &Loop{}
	l.cfg.Store = filepath.Join(t.TempDir(), "store.db")
	w := graphwire.Writer{Path: l.cfg.Store}
	ctx := context.Background()
	s := graphwire.Stage{
		ItemID: itemID, Attempt: 1, StageID: "one", RunID: "run-w1",
		Kind: graphstore.KindWork, Seat: "build", Write: true,
	}
	if err := w.Record(ctx, s, graphstore.Ending{
		Cause: "objection", NextActor: "design", Evidence: "docs/design/x.md#spec",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	da := graphstore.NodeID("design-of-a1/one")
	if err := w.Execute(ctx, itemID, da, graphwire.Execution{Run: "run-da1", Result: "answered"},
		graphstore.Ending{Cause: "answered", Evidence: "amended docs/design/x.md#spec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	return l, w
}

func isGraphReady(g graphstore.Graph, id graphstore.NodeID) bool {
	for _, r := range graphstore.Ready(g) {
		if r == id {
			return true
		}
	}
	return false
}

// TestDesignAnswerEarlyCutGraphParallelObjectorResume verifies that row 27 schedules
// cut -> gate run -> land attempt (early) when a design answer ends answered with changed
// document_paths, while row 12's objector resume is immediately ready in parallel.
func TestDesignAnswerEarlyCutGraphParallelObjectorResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const itemID = "item-da-early"
	l, w := designAnswerGraphFixture(t, itemID)

	if err := w.ScheduleDesignAnswerCut(ctx, itemID, "run-da1", []string{"docs/design/x.md"}); err != nil {
		t.Fatal(err)
	}
	g, err := w.ReadGraph(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	reID := graphstore.NodeID("resume-of-design-of-a1/one")
	cutID := graphstore.NodeID("cut-of-design-of-a1/one")
	if !isGraphReady(g, reID) {
		t.Fatalf("objector resume %s must be ready in parallel, ready=%v", reID, graphstore.Ready(g))
	}
	if !isGraphReady(g, cutID) {
		t.Fatalf("design cut %s must be ready in parallel, ready=%v", cutID, graphstore.Ready(g))
	}

	l.recordEarlyCutGraph(ctx, itemID, "run-da1", "cut", "cutsha1")
	gateID := graphstore.NodeID("gate-after-" + string(cutID))
	if n := state(t, w, itemID, gateID); n.Kind != graphstore.KindGateRun || n.Rule != "row-23" {
		t.Fatalf("gate = %+v", n)
	}
	l.recordEarlyCutGraph(ctx, itemID, "run-da1", "landed", "")
	landID := graphstore.NodeID("land-after-" + string(gateID))
	if n := state(t, w, itemID, landID); n.Kind != graphstore.KindLandAttempt || n.Brief != graphpolicy.EarlyLanding || n.CurrentState() != graphstore.StateDone {
		t.Fatalf("land = %+v", n)
	}
}

// TestDesignAnswerEarlyCutGraphSequentialSerialization verifies that at most one cut
// gates/lands per item at a time: a second design answer's cut waits until the first
// cut's gate and land attempt finish.
func TestDesignAnswerEarlyCutGraphSequentialSerialization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const itemID = "item-da-seq"
	l, w := designAnswerGraphFixture(t, itemID)

	if err := w.ScheduleDesignAnswerCut(ctx, itemID, "run-da1", []string{"docs/design/a.md"}); err != nil {
		t.Fatal(err)
	}
	l.recordEarlyCutGraph(ctx, itemID, "run-da1", "cut", "cutsha1")

	// Objector's resume raises a second design objection while cut1's gate is still in fog.
	re1 := graphstore.NodeID("resume-of-design-of-a1/one")
	if err := w.Execute(ctx, itemID, re1, graphwire.Execution{Run: "run-w2"},
		graphstore.Ending{Cause: "objection", NextActor: "design", Evidence: "docs/design/b.md#spec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	da2 := graphstore.NodeID("design-of-" + string(re1))
	if err := w.Execute(ctx, itemID, da2, graphwire.Execution{Run: "run-da2", Result: "answered"},
		graphstore.Ending{Cause: "answered", Evidence: "amended docs/design/b.md#spec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	if err := w.ScheduleDesignAnswerCut(ctx, itemID, "run-da2", []string{"docs/design/b.md"}); err != nil {
		t.Fatal(err)
	}

	cut2 := graphstore.NodeID("cut-of-" + string(da2))
	g, _ := w.ReadGraph(ctx, itemID)
	if isGraphReady(g, cut2) {
		t.Fatalf("cut2 must not be ready while cut1 gate is pending; ready=%v", graphstore.Ready(g))
	}

	// Finish cut1's gate and landing -> cut2 becomes ready.
	l.recordEarlyCutGraph(ctx, itemID, "run-da1", "landed", "")
	g, _ = w.ReadGraph(ctx, itemID)
	if !isGraphReady(g, cut2) {
		t.Fatalf("cut2 must become ready after cut1 lands; ready=%v", graphstore.Ready(g))
	}
}

// TestDesignAnswerEarlyCutGraphCancelsUnstartedCutOnSubmit verifies row 26: unstarted
// cuts in fog are removed when the deliverable submits.
func TestDesignAnswerEarlyCutGraphCancelsUnstartedCutOnSubmit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const itemID = "item-da-cancel"
	_, w := designAnswerGraphFixture(t, itemID)

	if err := w.ScheduleDesignAnswerCut(ctx, itemID, "run-da1", []string{"docs/design/x.md"}); err != nil {
		t.Fatal(err)
	}
	re1 := graphstore.NodeID("resume-of-design-of-a1/one")
	if err := w.Execute(ctx, itemID, re1, graphwire.Execution{Run: "run-w2"},
		graphstore.Ending{Cause: "submitted"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, itemID, graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	g, _ := w.ReadGraph(ctx, itemID)
	if _, exists := g.Nodes["cut-of-design-of-a1/one"]; exists {
		t.Fatal("row 26 must remove unstarted cut when deliverable submits")
	}
	if _, hasGate := g.Nodes[graphstore.NodeID("gate-after-"+string(re1))]; !hasGate {
		t.Fatal("deliverable gate must be scheduled on submit")
	}
}

// TestDesignAnswerEarlyCutGraphRow22RevertRecovery verifies that a reverted early
// landing (row 22) records a repair resume on the designer session without interrupting
// a running writer, flushes when the writer ends, and re-cuts (row 24) when answered.
func TestDesignAnswerEarlyCutGraphRow22RevertRecovery(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "docs/design/item-a.md#spec")
	l.cfg.ItemWorktrees = true
	w := graphwire.Writer{Path: f.storePath}
	ctx := context.Background()

	// Seed the item graph through a landed early cut.
	s := graphwire.Stage{
		ItemID: "item-a", Attempt: 1, StageID: "one", RunID: "run-w1",
		Kind: graphstore.KindWork, Seat: "build", Write: true,
	}
	if err := w.Record(ctx, s, graphstore.Ending{
		Cause: "objection", NextActor: "design", Evidence: "docs/design/item-a.md#spec",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, "item-a", graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	da := graphstore.NodeID("design-of-a1/one")
	if err := w.Execute(ctx, "item-a", da, graphwire.Execution{Run: "run-design-1", Result: "answered"},
		graphstore.Ending{Cause: "answered", Evidence: "amended docs/design/item-a.md#spec"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, "item-a", graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	if err := w.ScheduleDesignAnswerCut(ctx, "item-a", "run-design-1", []string{"docs/design/item-a.md"}); err != nil {
		t.Fatal(err)
	}
	l.recordEarlyCutGraph(ctx, "item-a", "run-design-1", "cut", "cutsha")
	l.recordEarlyCutGraph(ctx, "item-a", "run-design-1", "landed", "")

	// Set up worktree + commit for handleEarlyCutRevert + running writer.
	lane := "item-a"
	wt := l.laneTarget(lane)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "add", "--detach", wt, base)
	t.Cleanup(func() { _, _ = l.git(context.Background(), f.root, "worktree", "remove", "--force", wt) })
	writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** fixed doc\n")
	runGit(t, wt, "add", "docs/design/item-a.md")
	runGit(t, wt, "commit", "-qm", "docs: design answer")
	d1 := runGit(t, wt, "rev-parse", "HEAD")

	// Landed commit on trunk that gets reverted.
	runGit(t, f.root, "merge", "--ff-only", d1)
	landedSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := item.RecordConflict(tx, item.Conflict{
			ConflictID:          "c-rev",
			ItemID:              "item-a",
			RunID:               "run-w1",
			BodyRef:             "docs/design/item-a.md#spec",
			Text:                "worker objected to spec",
			Status:              "answered",
			WaitingOn:           "build",
			DesignRunID:         "run-design-1",
			DesignBranchHeadSHA: d1,
		}, time.Now().UTC()); err != nil {
			return err
		}
		// Active running writer on item-a.
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES('run-writer-active', 'item-a', ?, 'fixture', 'running', 1, 0)`, lane)
		return err
	})

	if err := l.handleEarlyCutRevert(ctx, landingOf{itemID: "item-a", runID: "run-design-1"}, landedSHA, "revsha1", []string{"item-a"}, "tillr-docs failed"); err != nil {
		t.Fatal(err)
	}

	// Graph has row 22 resume of designer session, while repair is held until writer finishes.
	landID := graphstore.NodeID("land-after-gate-after-cut-of-design-of-a1/one")
	reID := graphstore.NodeID("resume-of-" + string(landID))
	reNode := state(t, w, "item-a", reID)
	if reNode.Kind != graphstore.KindResume || reNode.Rule != "row-22" || reNode.Seat != "design" {
		t.Fatalf("row 22 resume = %+v", reNode)
	}
	if items := l.actors.ItemsWithEarlyCutRepairs(); len(items) != 1 || items[0] != "item-a" {
		t.Fatalf("expected revert repair queued while writer runs, got %v", items)
	}
	if c, ok := l.latestItemConflict(ctx, "item-a"); !ok || c.WaitingOn != "build" {
		t.Fatalf("running writer must not be interrupted: conflict=%+v", c)
	}

	// End running writer and flush repairs -> routes back to designer.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE runs SET state = 'exited', finished_at = 2 WHERE run_id = 'run-writer-active'`)
		return err
	})
	l.flushPendingEarlyCutRepairs(ctx)
	if items := l.actors.ItemsWithEarlyCutRepairs(); len(items) != 0 {
		t.Fatalf("repairs should be drained after writer exits, got %v", items)
	}
	if c, ok := l.latestItemConflict(ctx, "item-a"); !ok || c.WaitingOn != "design" || c.Status != "raised" {
		t.Fatalf("conflict after flush = %+v, want status=raised waiting_on=design", c)
	}

	// Designer answers the revert repair -> row 24 schedules a fresh cut.
	if err := w.Execute(ctx, "item-a", reID, graphwire.Execution{Run: "run-design-2", Result: "answered"},
		graphstore.Ending{Cause: "answered", Evidence: "restored and fixed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Apply(ctx, "item-a", graphpolicy.Facts{}); err != nil {
		t.Fatal(err)
	}
	if cutAgain := state(t, w, "item-a", "cut-after-"+reID); cutAgain.Kind != graphstore.KindCut || cutAgain.Rule != "row-24" {
		t.Fatalf("repaired revert must re-cut (row 24), got %+v", cutAgain)
	}
}
