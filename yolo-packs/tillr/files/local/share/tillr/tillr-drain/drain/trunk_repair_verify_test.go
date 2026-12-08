package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkRepairVerifyBriefAndStageJudge(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-ordinary")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	nowMS := l.cfg.Now().UnixMilli()
	fixerID := "fixer-main-" + shortSHA(base)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,trunk_repair,updated_at) VALUES('item-repair','in-queue','fix red tests',1,?)`, nowMS); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES('item-repair','c1','fix failing tests','unverified')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at) VALUES(?,'in-queue','fix red trunk',?)`, fixerID, nowMS); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green','checks: unit','unverified')`, fixerID)
		return err
	})

	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}

	stageJudgeAndRead := func(t *testing.T, lane, itemID, runID string) string {
		t.Helper()
		wt := filepath.Join(f.laneRoot, lane, WorktreeDir)
		runGit(t, f.root, "worktree", "add", "--detach", wt, base)
		t.Cleanup(func() { _ = os.RemoveAll(wt) })
		runGit(t, wt, "commit", "--allow-empty", "-qm", "candidate for "+itemID)
		head := runGit(t, wt, "rev-parse", "HEAD")
		tree := runGit(t, wt, "rev-parse", "HEAD^{tree}")
		c := Candidate{
			ItemID:   itemID,
			LaneID:   lane,
			RunID:    runID,
			Worktree: wt,
			BaseSHA:  base,
			HeadSHA:  head,
		}
		receipt := JudgeReceipt{
			Request: run.Request{RunID: runID + "-judge", ItemID: itemID, NodeID: "verify"},
			Options: item.JudgeOptions{ItemID: itemID, Head: head, Tree: tree},
		}
		if err := l.stageJudge(ctx, c, &receipt, "judge-session-"+itemID); err != nil {
			t.Fatalf("stageJudge(%s): %v", itemID, err)
		}
		raw, err := os.ReadFile(filepath.Join(run.DurableDir(l.laneDirPath(lane), receipt.Request.RunID), BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	wantTokens := []string{
		"## Trunk-repair partial-pass acceptance rule",
		"REMAINING-TESTS:",
		"still-failing",
		"already-passing",
		"moved",
		"other-cause",
	}

	t.Run("stageJudge_trunk_repair_item", func(t *testing.T) {
		brief := stageJudgeAndRead(t, "lane-tr", "item-repair", "run-tr-1")
		for _, tok := range wantTokens {
			if !strings.Contains(brief, tok) {
				t.Fatalf("stageJudge brief for trunk_repair item missing %q:\n%s", tok, brief)
			}
		}
	})

	t.Run("stageJudge_trunk_fixer_item", func(t *testing.T) {
		brief := stageJudgeAndRead(t, "lane-fx", fixerID, "run-fx-1")
		for _, tok := range wantTokens {
			if !strings.Contains(brief, tok) {
				t.Fatalf("stageJudge brief for fixer item missing %q:\n%s", tok, brief)
			}
		}
	})

	t.Run("stageJudge_ordinary_item_unchanged", func(t *testing.T) {
		brief := stageJudgeAndRead(t, "lane-ord", "item-ordinary", "run-ord-1")
		if strings.Contains(brief, "Trunk-repair partial-pass acceptance rule") {
			t.Fatalf("stageJudge brief for ordinary item unexpectedly contains trunk-repair verify rule:\n%s", brief)
		}
	})

	t.Run("workflowNodeBrief_verify_trunk_repair_vs_ordinary", func(t *testing.T) {
		stager := l.cfg.Stage.(*LaneStager)
		verifyNode := &WorkflowStage{ID: "verify", Seat: "verify", Access: "read_only"}

		trBrief, err := stager.workflowNodeBrief(StageSpec{
			ItemID:      "item-repair",
			RunID:       "run-nb-tr",
			TrunkRepair: true,
			Node:        verifyNode,
		}, "# Brief\n", true, "")
		if err != nil {
			t.Fatalf("workflowNodeBrief(trunk_repair): %v", err)
		}
		for _, tok := range wantTokens {
			if !strings.Contains(trBrief, tok) {
				t.Fatalf("workflowNodeBrief for trunk_repair verify missing %q:\n%s", tok, trBrief)
			}
		}

		ordBrief, err := stager.workflowNodeBrief(StageSpec{
			ItemID: "item-ordinary",
			RunID:  "run-nb-ord",
			Node:   verifyNode,
		}, "# Brief\n", true, "")
		if err != nil {
			t.Fatalf("workflowNodeBrief(ordinary): %v", err)
		}
		if strings.Contains(ordBrief, "Trunk-repair partial-pass acceptance rule") {
			t.Fatalf("workflowNodeBrief for ordinary verify unexpectedly contains trunk-repair verify rule:\n%s", ordBrief)
		}
	})
}

func TestRecordLandedRemainingTests(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-ordinary")
	var reportBuf bytes.Buffer
	l.cfg.Report = &reportBuf
	nowMS := l.cfg.Now().UnixMilli()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,trunk_repair,updated_at) VALUES('item-repair','in-queue','fix red tests',1,?)`, nowMS); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES('item-repair','c1','fix failing tests','unverified')`)
		return err
	})

	writerRun := "run-item-repair-a1-n1"
	writerDir := RunDir(f.root, writerRun)
	if err := os.MkdirAll(writerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reportText := `Fixed TestAlpha in pkg/alpha_test.go.

REMAINING-TESTS:
- TestBeta (still-failing): fails with exit 1 in pkg/beta_test.go:23
- TestGamma (already-passing): passed on base commit

RESULT: done
`
	if err := os.WriteFile(filepath.Join(writerDir, "node-report.md"), []byte(reportText), 0o644); err != nil {
		t.Fatal(err)
	}

	landedSHA := runGit(t, f.root, "rev-parse", TrunkRef)
	cand := Candidate{
		ItemID:  "item-repair",
		LaneID:  "lane-1",
		RunID:   "run-item-repair-a1-n2",
		Writers: []JudgeWriter{{NodeID: "work", RunID: writerRun}},
	}
	l.recordLandedRemainingTests(ctx, cand, landedSHA)

	// 1. Artifact recorded in RunDir for the landing run.
	artifactPath := filepath.Join(RunDir(f.root, cand.RunID), remainingTestsFile)
	raw, err := os.ReadFile(artifactPath)
	if err != nil {
		t.Fatalf("expected %s to be written: %v", artifactPath, err)
	}
	var rec remainingTestsRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("unmarshal %s: %v", artifactPath, err)
	}
	if rec.ItemID != "item-repair" || rec.LandedSHA != landedSHA || len(rec.RemainingTests) != 2 {
		t.Fatalf("unexpected remainingTestsRecord: %+v", rec)
	}
	if rec.RemainingTests[0].Test != "TestBeta" || rec.RemainingTests[0].Status != "still-failing" {
		t.Fatalf("unexpected first remaining test: %+v", rec.RemainingTests[0])
	}

	// 2. Registered event recorded in the store.
	var eventCount int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, trunkRepairRemainingTestsKind, cand.RunID).Scan(&eventCount)
	})
	if eventCount != 1 {
		t.Fatalf("expected 1 %s event, got %d", trunkRepairRemainingTestsKind, eventCount)
	}

	// 3. Loop report logged the remaining tests.
	if !strings.Contains(reportBuf.String(), "TestBeta (still-failing)") {
		t.Fatalf("loop report missing remaining test summary: %q", reportBuf.String())
	}

	// 4. Ordinary items do not record remaining tests.
	ordWriter := "run-ord-a1-n1"
	if err := os.MkdirAll(RunDir(f.root, ordWriter), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, ordWriter), "node-report.md"), []byte(reportText), 0o644); err != nil {
		t.Fatal(err)
	}
	ordCand := Candidate{
		ItemID:  "item-ordinary",
		LaneID:  "lane-2",
		RunID:   "run-ord-a1-n2",
		Writers: []JudgeWriter{{NodeID: "work", RunID: ordWriter}},
	}
	l.recordLandedRemainingTests(ctx, ordCand, landedSHA)
	if _, err := os.Stat(filepath.Join(RunDir(f.root, ordCand.RunID), remainingTestsFile)); !os.IsNotExist(err) {
		t.Fatalf("ordinary item should not write %s", remainingTestsFile)
	}
}
