package drain

import (
	"context"
	"os"
	"path/filepath"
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
func TestConflictAnswerCheckToolingObstacleRetryKeepsCommittedAnswer(t *testing.T) {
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
	if !ok || c.Status != "awaiting" || c.WaitingOn != "design" || c.DesignRunID != check.RunRequest.RunID {
		t.Fatalf("tooling hold changed the committed answer's conflict state: %+v (ok=%v)", c, ok)
	}
	if strings.Contains(c.Text, "named no next actor") || strings.Contains(c.Text, "The design seat is dispatched again") {
		t.Fatalf("check tooling obstacle was misclassified as an empty answer: %s", c.Text)
	}

	retry, err := retryDesignRun(t, f, l, check.RunRequest.RunID)
	if err != nil {
		t.Fatalf("retry check run: %v", err)
	}
	if retry.ReraisesConflict != "" {
		t.Fatalf("check retry re-raised the conflict: %+v", retry)
	}
	if c, ok := conflictOf(t, f, "item-a"); !ok || c.Status != "awaiting" || c.DesignRunID != check.RunRequest.RunID {
		t.Fatalf("check retry discarded the waiting conflict: %+v (ok=%v)", c, ok)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL, leased_until=NULL WHERE lane_id=?`, check.LaneID)
		return err
	})
	planned := decisionFor(t, l, "item-a")
	next := planned.decision
	if next.Action != ActionDispatch || next.Workflow == nil || next.Workflow.Name != "conflict-answer" || next.NodeIndex != 1 {
		t.Fatalf("tooling retry did not resume the check node: %+v", next)
	}
	if next.AnswerRunID != d.RunRequest.RunID || next.RetryCandidate == nil || next.RetryCandidate.HeadSHA != answerHead || next.NodeBaseSHA != answerHead {
		t.Fatalf("tooling retry did not preserve answer %s at %s: answer=%q candidate=%+v nodeBase=%s", d.RunRequest.RunID, answerHead, next.AnswerRunID, next.RetryCandidate, next.NodeBaseSHA)
	}
	l.cfg.Stage = &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	ok, work, err := l.applyPlan(ctx, planned, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("applyPlan check retry: ok=%v err=%v", ok, err)
	}
	if staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, base, &LoopResult{}); err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches check retry: staged=%d err=%v", len(staged), err)
	}
	if got := runGit(t, lane, "rev-parse", "HEAD"); got != answerHead {
		stagedBase, _ := os.ReadFile(filepath.Join(RunDir(f.root, work.Decision.RunRequest.RunID), BaseSHAFile))
		t.Fatalf("check retry lane HEAD = %s, want committed answer %s; base=%s nodeBase=%s stagedBase=%q workingDir=%s log=%s", got, answerHead, base, work.Decision.NodeBaseSHA, strings.TrimSpace(string(stagedBase)), work.Decision.RunRequest.WorkingDir, runGit(t, lane, "log", "-3", "--format=%H %P %s"))
	}
}
