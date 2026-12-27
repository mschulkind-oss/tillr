package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr/store"
)

func TestConflictCheckContradictionCycleCeilingRoutesAwayFromDesignSeat(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	d, base := seedAnswerNodeDispatch(t, f, l, "briefs/item-a.md")
	plannedBuildGraph, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "workflows", "planned-build@v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, graph, source) VALUES('item-a', 'planned-build@v1', ?, 'item') ON CONFLICT(item_id) DO UPDATE SET workflow='planned-build@v1', graph=excluded.graph`, string(plannedBuildGraph))
		return err
	})
	answerRunID := d.RunRequest.RunID

	// Record a session ID for answer so prepareDesignContinuation can resume it.
	const answerSessionID = "11111111-1111-4111-8111-111111111111"
	if err := os.MkdirAll(RunDir(f.root, answerRunID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, answerRunID), SessionIDFile), []byte(answerSessionID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	lane := l.lanePath(d.LaneID)
	writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), "")
	runGit(t, lane, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"), "# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** calls MissingFunc\n")
	runGit(t, lane, "add", ".")
	runGit(t, lane, "commit", "-qm", "design answer v1")
	_ = runGit(t, lane, "rev-parse", "HEAD")

	ansRec := makeTerminalRunRecord(t, d, "Updated.\nRESULT: done\n", l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, ansRec) })
	if handled, err := l.settleNode(context.Background(), d, ansRec, "Updated.\nRESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("answer settleNode = (%v, %v)", handled, err)
	}

	var checkDec Decision
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		checkDec = works["item-a"].Decision
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// First contradiction from check.
	c1 := conflictcheck.Contradiction{
		Category:    conflictcheck.CategoryWrongSymbolOrType,
		Path:        "briefs/item-a.md",
		Claim:       "c1 says MissingFunc exists",
		Checked:     "tools/item-a/main.go#MissingFunc",
		SymbolOrKey: "MissingFunc",
		Actual:      "no such function exists",
	}
	v1, _ := json.Marshal(conflictcheck.Verdict{
		Verdict:        conflictcheck.OutcomeContradiction,
		ReadPaths:      []string{"briefs/item-a.md", "tools/item-a/main.go"},
		Contradictions: []conflictcheck.Contradiction{c1},
	})
	verdictPath := filepath.Join(nodeOutputsDir(f.root, checkDec.RunRequest.RunID), "verdict")
	if err := os.MkdirAll(filepath.Dir(verdictPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdictPath, v1, 0o644); err != nil {
		t.Fatal(err)
	}
	// Simulate pass.go:2690 overwriting BlockConflict.DesignRunID with check's RunID on claim.
	checkBC := *checkDec.BlockConflict
	checkBC.DesignRunID = checkDec.RunRequest.RunID
	checkDec.BlockConflict = &checkBC
	checkRec := makeTerminalRunRecord(t, checkDec, "RESULT: done\n", l.cfg.Now().UTC())
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES(?,?,?,?,?,?,?)`, "dec-"+checkRec.RunID, checkRec.ItemID, checkRec.LaneID, checkRec.RunID, "dispatch", "ready", 2); err != nil {
			return err
		}
		return applyTerminal(tx, checkRec)
	})
	// Three earlier cycles with distinct contradictions (so no identical repeat) are on the chain.
	seedConflict, ok := conflictOf(t, f, "item-a")
	if !ok {
		t.Fatal("missing conflict")
	}
	for i := 1; i <= contradictionCycleCeiling-1; i++ {
		mark := designUnanswered{ConflictID: seedConflict.ConflictID, ItemID: "item-a", RunID: fmt.Sprintf("run-earlier-%d", i), Outcome: "check found contradictions", Changes: []string{}, Reraised: true, Cause: designCauseAnswerContradiction, Key: fmt.Sprintf("answer-contradiction\x00earlier-%d", i)}
		if err := l.saveDesignEnding(context.Background(), seedConflict, mark); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(l.laneDirPath(checkDec.LaneID), FenceFile), "")
	if handled, err := l.settleNode(context.Background(), checkDec, checkRec, "RESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("check contradiction settleNode = (%v, %v)", handled, err)
	}

	if trunkNow := runGit(t, f.root, "rev-parse", TrunkRef); trunkNow != base {
		t.Fatalf("trunk moved at the ceiling: got %s, want %s", trunkNow, base)
	}
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "whale" || c.WaitingOn != "whale" {
		t.Fatalf("conflict at the cycle ceiling = %+v (ok=%v), want a whale hold even when no whale is attached", c, ok)
	}

	before := eventCount(t, f.storePath)
	if err := l.settleUnansweredDesignRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := eventCount(t, f.storePath); got != before {
		t.Fatalf("next pass wrote %d event(s) after the cycle breaker tripped, want no re-raise", got-before)
	}
	c, ok = conflictOf(t, f, "item-a")
	if !ok || c.Status != "whale" || c.WaitingOn != "whale" {
		t.Fatalf("next pass bypassed the cycle breaker: conflict = %+v (ok=%v)", c, ok)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		hold, err := commandNodeHold(r, "item-a")
		if err != nil {
			return err
		}
		if hold != "" {
			t.Fatalf("whale conflict was masked by node hold %q", hold)
		}
		return nil
	})
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionHold || d.Reason != ReasonSettleFailed {
		t.Fatalf("next pass did not keep the cycle-ceiling hold: %+v", d)
	}
	for _, want := range []string{"Circuit breaker tripped", "4 design launches on reraised endings", "MissingFunc", "Item spend so far"} {
		if !strings.Contains(c.Text, want) {
			t.Fatalf("hold text missing %q:\n%s", want, c.Text)
		}
	}

	retry, err := retryDesignRun(t, f, l, answerRunID)
	if err != nil {
		t.Fatalf("retry of cycle-ceiling answer run: %v", err)
	}
	if retry.SupersedesRunID != answerRunID {
		t.Fatalf("retry supersedes %q, want %q", retry.SupersedesRunID, answerRunID)
	}
	next := decisionFor(t, l, "item-a").decision
	if next.Action != ActionDispatch || next.Workflow == nil || next.Workflow.Name != "conflict-answer" || next.NodeIndex != 0 {
		t.Fatalf("retry did not dispatch conflict answer: %+v", next)
	}
}
