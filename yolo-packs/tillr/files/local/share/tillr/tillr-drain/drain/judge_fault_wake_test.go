package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// judgeFixtureWithActiveWriter sets up a waiting candidate item-c that the planner
// judges beside an active overlapping writer item-a, so a gate coordinator owns it.
func judgeFixtureWithActiveWriter(t *testing.T) (refusalLoopFixture, *Loop, Candidate) {
	t.Helper()
	return judgeFixtureWithIDs(t, "item-a", "item-c")
}

// judgeFixtureWithIDs is judgeFixtureWithActiveWriter over the given items: item-a
// is the active writer on lane-1, item-c the judge candidate on lane-2, and any
// further item waits for a lane.
func judgeFixtureWithIDs(t *testing.T, ids ...string) (refusalLoopFixture, *Loop, Candidate) {
	t.Helper()
	f, l := passFixture(t, ids...)
	base := runGit(t, f.root, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "tools/tillr/foo.go"), []byte("package tillr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", "tools/tillr/foo.go")
	runGit(t, f.root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "foo")
	head := runGit(t, f.root, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state) VALUES ('lane-1','busy'), ('lane-2','busy')`); err != nil {
			return err
		}
		if err := appendEffectOn(tx, deliveryDecisionKind, "item", "item-a", deliveryDecision{Kind: "repo", WritePaths: []string{"tools/tillr/foo.go"}}, time.Now().UTC()); err != nil {
			return err
		}
		if err := appendEffectOn(tx, "drain.started", "run", "run-a1", map[string]any{"decision": Decision{ItemID: "item-a", Attempt: 1, From: "queued", Action: ActionDispatch, To: "running", LaneID: "lane-1", Seat: "build", RunRequest: l.cfg.Policy.Request("item-a", "lane-1", "run-a1", "fixture")}}, time.Now().UTC()); err != nil {
			return err
		}
		if err := appendEffectOn(tx, "drain.started", "run", "run-c1", map[string]any{"decision": Decision{ItemID: "item-c", Attempt: 1, From: "queued", Action: ActionDispatch, To: "running", LaneID: "lane-2", Seat: "build", RunRequest: l.cfg.Policy.Request("item-c", "lane-2", "run-c1", "fixture")}}, time.Now().UTC()); err != nil {
			return err
		}
		return appendEffectOn(tx, candidateReadyKind, "run", "run-c1", Candidate{ItemID: "item-c", LaneID: "lane-2", RunID: "run-c1", BaseSHA: base, HeadSHA: head}, time.Now().UTC())
	})
	return f, l, Candidate{ItemID: "item-c", RunID: "run-c1", LaneID: "lane-2", HeadSHA: head, BaseSHA: base}
}

// A judge plan for an unfaulted candidate wakes the gate coordinator; the same plan
// with a live item fault is inert and wakes nobody, so a saturated pass does not
// re-plan on its own signal.
func TestJudgeSignalSkipsFaultedCandidate(t *testing.T) {
	_, l, c := judgeFixtureWithActiveWriter(t)
	var judge *plannedApplication
	plans := mustPlan(t, l)
	for i := range plans {
		if plans[i].decision.ItemID == "item-c" && plans[i].decision.Action == ActionJudge {
			judge = &plans[i]
		}
	}
	if judge == nil {
		t.Fatal("item-c was not planned as a judge beside the active writer")
	}
	gate := make(chan struct{}, 1)
	l.mu.Lock()
	l.gateLand.Gate.Active = true
	l.gateLand.Gate.Wake = gate
	l.mu.Unlock()

	inert, err := l.signalJudgeCoordinator(context.Background(), judge.decision, judge.work)
	if err != nil || inert || len(gate) != 1 {
		t.Fatalf("unfaulted judge: inert=%v err=%v pending wakes=%d, want a gate wake", inert, err, len(gate))
	}
	<-gate

	if err := l.holdItemFault(context.Background(), c, ReasonStaleBase, "restage base did not advance"); err != nil {
		t.Fatal(err)
	}
	inert, err = l.signalJudgeCoordinator(context.Background(), judge.decision, judge.work)
	if err != nil || !inert || len(gate) != 0 {
		t.Fatalf("faulted judge: inert=%v err=%v pending wakes=%d, want inert with no wake", inert, err, len(gate))
	}
}
