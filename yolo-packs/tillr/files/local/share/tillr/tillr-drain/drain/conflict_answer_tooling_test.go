package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A design answer run that names a complete OBSTACLE: tooling is a defective tool, not a
// missing actor. It must not be re-dispatched as an empty design run ("named no next
// actor"); the loop holds the item behind its tooling defect instead.
func TestADesignAnswerNamingToolingObstacleIsHeldNotRedispatched(t *testing.T) {
	f, l, d, base := designAnswerFixture(t)
	report := "The design check cannot run.\n" +
		"OBSTACLE: tooling\n" +
		"COMMAND: go test ./drain -run '^TestSlow$'\n" +
		"EVIDENCE: the test hangs\n" +
		"PATHS: tools/tillr-drain/drain/blocked.go\n" +
		"RESULT: blocked\n"
	c := settleDesignReport(t, f, l, d, base, report)
	if strings.Contains(c.Text, "named no next actor") {
		t.Fatalf("a tooling obstacle was misread as a missing actor:\n%s", c.Text)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		hold, ok := active["item-a"]
		if !ok || hold.ReasonCode() != ReasonObstacleTooling {
			t.Fatalf("item-a hold = %+v (ok=%v), want a %s hold", hold, ok, ReasonObstacleTooling)
		}
		return nil
	})
}

// A tooling settlement leaves the conflict awaiting on design, naming its design run, under an
// operator hold. The retry clears that hold, and the next planner pass dispatches the design seat.
func TestADesignAnswerToolingObstacleRetryRaisesNextDesignDispatch(t *testing.T) {
	f, l, d, base := designAnswerFixture(t)
	report := "The design check cannot run.\n" +
		"OBSTACLE: tooling\n" +
		"COMMAND: go test ./drain -run '^TestSlow$'\n" +
		"EVIDENCE: the test hangs\n" +
		"PATHS: tools/tillr-drain/drain/blocked.go\n" +
		"RESULT: blocked\n"
	// The dispatch pass records the design run's conflict as awaiting on that run (pass.go).
	dispatched, _ := conflictOf(t, f, "item-a")
	dispatched.Status, dispatched.DesignRunID = "awaiting", d.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, dispatched, l.cfg.Now())
	})
	c := settleDesignReport(t, f, l, d, base, report)
	if c.Status != "awaiting" || c.WaitingOn != "design" || c.DesignRunID != d.RunRequest.RunID {
		t.Fatalf("settled conflict = %+v, want awaiting on design naming run %s", c, d.RunRequest.RunID)
	}
	if _, err := retryDesignRun(t, f, l, d.RunRequest.RunID); err != nil {
		t.Fatalf("the design retry was refused: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		if hold, ok := active["item-a"]; ok {
			t.Fatalf("the operator hold survived the retry: %+v", hold)
		}
		return nil
	})
	if next := decisionFor(t, l, "item-a").decision; next.Action != ActionDispatch || next.BlockConflict == nil {
		t.Fatalf("the next pass does not dispatch the design seat: %+v", next)
	}
}

// A tooling obstacle from the read-only check is a failure of the check, not a failure of
// the design answer that preceded it. Retrying the check must pin the same candidate head
// and resume at check rather than discarding the answer and dispatching design again.
func TestConflictAnswerCheckToolingObstacleHoldsCommittedAnswer(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Steps = &landingDesignSteps{root: f.root, storePath: f.storePath}
	d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
	lane := l.lanePath(d.LaneID)
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, lane+"/briefs/item-a.md", "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer")
	answerHead := runGit(t, lane, "rev-parse", "HEAD")

	answerReport := "Updated.\nRESULT: done\n"
	answerRec := makeTerminalRunRecord(t, d, answerReport, l.cfg.Now().UTC())
	if handled, err := l.settleNode(ctx, d, answerRec, answerReport, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v), want (true, nil)", handled, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})
	if stop, err := l.pass(ctx, &LoopResult{}); err != nil || stop != "" {
		t.Fatalf("check dispatch pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &LoopResult{})

	var check Decision
	fixtureRead(t, f, func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		check = works["item-a"].Decision
		return nil
	})
	if check.Workflow == nil || check.NodeIndex != 1 || check.AnswerRunID != d.RunRequest.RunID {
		t.Fatalf("check decision = %+v, want node 1 naming answer %s", check, d.RunRequest.RunID)
	}

	toolingReport := "The check launcher failed.\n" +
		"OBSTACLE: tooling\n" +
		"COMMAND: pi scout --model disallowed\n" +
		"EVIDENCE: modelScope rejected the configured scout model\n" +
		"PATHS: tools/tillr-drain\n" +
		"RESULT: blocked\n"
	checkRec := makeTerminalRunRecord(t, check, toolingReport, l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, checkRec) })
	if handled, err := l.settleNode(ctx, check, checkRec, toolingReport, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("check settleNode = (%v, %v), want (true, nil)", handled, err)
	}
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "awaiting" || c.WaitingOn != "design" {
		t.Fatalf("tooling exit changed the committed answer's conflict state: %+v (ok=%v)", c, ok)
	}
	if strings.Contains(c.Text, "named no next actor") || strings.Contains(c.Text, "The design seat is dispatched again") {
		t.Fatalf("check tooling obstacle was misclassified as an empty answer: %s", c.Text)
	}
	if got := runGit(t, lane, "rev-parse", "HEAD"); got != answerHead {
		t.Fatalf("tooling exit moved the lane off the committed answer: HEAD=%s, want %s", got, answerHead)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL WHERE lane_id=?`, d.LaneID)
		return err
	})

	// The first non-verdict exit restarts check once, in a fresh session, against answer's candidate.
	restarted := decisionFor(t, l, "item-a").decision
	if restarted.Action != ActionDispatch || restarted.Workflow == nil || restarted.Workflow.Name != "conflict-answer" || restarted.NodeIndex != 1 {
		t.Fatalf("first tooling exit did not restart check: %+v", restarted)
	}
	if restarted.NodeBaseSHA != answerHead {
		t.Fatalf("restarted check base = %s, want committed answer %s", restarted.NodeBaseSHA, answerHead)
	}

	// The restarted check ends on the same obstacle: that repeat holds the item on the candidate.
	repeatRec := makeTerminalRunRecord(t, restarted, toolingReport, l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, repeatRec) })
	if handled, err := l.settleNode(ctx, restarted, repeatRec, toolingReport, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("repeat check settleNode = (%v, %v), want (true, nil)", handled, err)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "awaiting" || c.WaitingOn != "design" {
		t.Fatalf("repeat tooling hold changed the conflict state: %+v", c)
	}
	if held := decisionFor(t, l, "item-a").decision; held.Action == ActionDispatch && held.NodeIndex == 0 {
		t.Fatalf("repeat check exit restarted answer from trunk: %+v", held)
	}

	// The hold resets the lane, so answer's committed candidate is kept by its pin ref, not by HEAD.
	if got := runGit(t, lane, "rev-parse", pinRef(d.RunRequest.RunID)); got != answerHead {
		t.Fatalf("answer pin after repeat tooling hold = %s, want committed answer %s", got, answerHead)
	}
	if held := decisionFor(t, l, "item-a").decision; held.Action != ActionHold || held.Reason != ReasonJudgeUnreadable {
		t.Fatalf("repeat tooling exit = %+v, want ActionHold/%s on the committed candidate", held, ReasonJudgeUnreadable)
	}
}
