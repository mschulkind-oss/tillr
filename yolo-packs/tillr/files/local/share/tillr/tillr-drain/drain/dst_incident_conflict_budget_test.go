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

// TestDSTIncident_ConflictAnswerBudgetSurvivesRestartAndTrunkAdvance is the regression for
// the conflict-answer loop that ran eight design launches against unchanged evidence. The
// allowance is cumulative per conflict: reraised endings of any cause count, whatever run
// ID or base SHA they carry. It must hold after the trunk advances and after the loop
// restarts, because all of its state is read back from the store.
func TestDSTIncident_ConflictAnswerBudgetSurvivesRestartAndTrunkAdvance(t *testing.T) {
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

	// Three earlier reraised endings of mixed causes, on distinct run IDs and base SHAs. A
	// gate or conflict ending between contradictions breaks a consecutive count, so only a
	// cumulative allowance can see that the conflict has already launched the design seat
	// contradictionCycleCeiling-1 times.
	seedConflict, ok := conflictOf(t, f, "item-a")
	if !ok {
		t.Fatal("missing conflict")
	}
	earlier := []designUnanswered{
		{RunID: "run-earlier-gate", Outcome: "refused at gate", Cause: RefusalGate, Key: "gate:documents=aaaa", BaseSHA: "1111111111111111111111111111111111111111"},
		{RunID: "run-earlier-conflict", Outcome: "refused at conflict", Cause: "", Key: "", BaseSHA: "2222222222222222222222222222222222222222"},
		{RunID: "run-earlier-contradiction", Outcome: "check found contradictions", Cause: designCauseAnswerContradiction, Key: "answer-contradiction\x00earlier", BaseSHA: "3333333333333333333333333333333333333333"},
	}
	for _, m := range earlier {
		m.ConflictID, m.ItemID, m.Changes, m.Reraised = seedConflict.ConflictID, "item-a", []string{}, true
		if err := l.saveDesignEnding(context.Background(), seedConflict, m); err != nil {
			t.Fatal(err)
		}
	}

	// The trunk advances between the earlier launches and this ending: the new ending
	// carries a new base SHA, which must not reset the allowance.
	runGit(t, f.root, "commit", "-q", "--allow-empty", "-m", "trunk advance")
	writeForkFile(t, filepath.Join(l.laneDirPath(checkDec.LaneID), FenceFile), "")
	if handled, err := l.settleNode(context.Background(), checkDec, checkRec, "RESULT: done\n", base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("check contradiction settleNode = (%v, %v)", handled, err)
	}

	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "whale" || c.WaitingOn != "whale" {
		t.Fatalf("conflict after the cumulative allowance was spent = %+v (ok=%v), want a whale hold", c, ok)
	}

	// The loop restarts: a fresh pass reads the allowance back from the store, launches
	// nothing, and writes no new design ending.
	before := eventCount(t, f.storePath)
	if err := l.settleUnansweredDesignRuns(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := eventCount(t, f.storePath); got != before {
		t.Fatalf("restarted pass wrote %d event(s) after the allowance was spent, want none", got-before)
	}
	c, ok = conflictOf(t, f, "item-a")
	if !ok || c.Status != "whale" || c.WaitingOn != "whale" {
		t.Fatalf("restarted pass bypassed the allowance: conflict = %+v (ok=%v)", c, ok)
	}
	for _, want := range []string{"Circuit breaker tripped", fmt.Sprintf("%d", contradictionCycleCeiling)} {
		if !strings.Contains(c.Text, want) {
			t.Fatalf("hold text missing %q:\n%s", want, c.Text)
		}
	}
}
