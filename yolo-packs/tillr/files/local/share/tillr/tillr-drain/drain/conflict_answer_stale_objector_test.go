package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TILLR-37: When an owner records a Vantage ruling directly on main and the operator
// retries a conflict-owner item, conflict-answer@v1 runs cleanly on main and passes
// review. If conflictFix (or checkTrunkSquashConflict) merges the passing candidate
// against the stale historical objector_head_sha, merge-tree fails with CONFLICT (content)
// and loops indefinitely. conflictFix must use the actual merge-base with trunk instead
// of the obsolete pre-ruling objector_head_sha and mechanically rebase/land cleanly.
func TestConflictFixIgnoresStaleObjectorHeadWhenAnswerRanOnMain(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}

	// Create an unlanded objector branch commit off oldBase (T0).
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	runGit(t, lane, "checkout", "-q", "--detach", oldBase)
	writeNestedFile(t, filepath.Join(lane, "tools", "item-a", "wip.txt"), "objector wip\n")
	runGit(t, lane, "add", "tools/item-a/wip.txt")
	runGit(t, lane, "commit", "-qm", "wip: objector build commit before owner ruling")
	objectorHead := runGit(t, lane, "rev-parse", "HEAD")

	// Owner records a Vantage ruling directly on main (T1), modifying the conflict doc.
	writeForkFile(t, filepath.Join(f.root, "briefs", "item-a.md"),
		"# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** owner ruling on main\n")
	runGit(t, f.root, "add", "briefs/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: owner vantage ruling on main")
	rulingTip := runGit(t, f.root, "rev-parse", TrunkRef)

	// conflict-answer@v1 runs cleanly on main (T1), updating briefs/item-a.md on top of T1.
	runGit(t, lane, "checkout", "-q", "--detach", rulingTip)
	writeForkFile(t, filepath.Join(lane, "briefs", "item-a.md"),
		"# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** owner ruling on main, folded by conflict-answer\n")
	runGit(t, lane, "add", "briefs/item-a.md")
	runGit(t, lane, "commit", "-qm", "docs: fold owner ruling into item-a")
	answerHead := runGit(t, lane, "rev-parse", "HEAD")

	// Another unrelated commit lands on main (T2).
	writeForkFile(t, filepath.Join(f.root, "unrelated.txt"), "unrelated trunk change\n")
	runGit(t, f.root, "add", "unrelated.txt")
	runGit(t, f.root, "commit", "-qm", "chore: unrelated trunk move")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	// Confirm raw merge-tree against the stale objectorHead WOULD report a false conflict.
	rawOut := mergeTreeOut(f.root, objectorHead, tip, answerHead)
	if !strings.Contains(rawOut, "CONFLICT") {
		t.Fatalf("expected raw merge-tree against stale objectorHead to conflict, got:\n%s", rawOut)
	}

	// Simulate lane metadata after conflict-answer@v1's check stage (BaseSHAFile == answerHead,
	// ItemBaseSHAFile == rulingTip), plus blocked item with the historical ObjectorHeadSHA.
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), answerHead+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), rulingTip+"\n")
	seedRunRecordFiles(t, f.root, laneDir, "run-item-a-a2-n2", "", rulingTip)
	bc := &item.Conflict{
		ConflictID:      "conflict-item-a",
		ItemID:          "item-a",
		RunID:           "run-item-a-a1",
		BodyRef:         "briefs/item-a.md#build-item-a",
		Text:            "needs design clarification",
		Status:          "raised",
		WaitingOn:       "design",
		ObjectorHeadSHA: objectorHead,
		LastTakeInSHA:   oldBase,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, *bc, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, "run-item-a-a2-n2", pendingWork{
			Decision: Decision{
				ItemID: "item-a", LaneID: "lane-1", ConflictID: bc.ConflictID, BlockConflict: bc,
				RunRequest: &run.Request{RunID: "run-item-a-a2-n2", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"},
			},
			BaseSHA: rulingTip,
		}, l.cfg.Now().UTC())
	})

	steps := &landingDesignSteps{root: f.root, storePath: f.storePath}
	l.cfg.Steps = steps
	l.cfg.QuestionsCmd = []string{"sh", "-c", `printf '%s' '{"index":{"documents":[{"path":"briefs/item-a.md","questions":[]}]}}'`}
	l.questions = &VantageQuestions{Root: f.root, Command: l.cfg.QuestionsCmd}

	cand := Candidate{
		ItemID:        "item-a",
		LaneID:        "lane-1",
		RunID:         "run-item-a-a2-n2",
		Worktree:      lane,
		BaseSHA:       objectorHead, // stale historical objector_head_sha
		HeadSHA:       answerHead,
		Seat:          "design",
		BlockConflict: bc,
	}

	// Pre-gate checkTrunkSquashConflict must NOT report a false conflict either.
	conflicts, err := l.checkTrunkSquashConflict(ctx, tip, cand)
	if err != nil {
		t.Fatalf("checkTrunkSquashConflict: %v", err)
	}
	if len(conflicts) > 0 {
		t.Fatalf("checkTrunkSquashConflict reported false conflicts against stale objectorHead: %v", conflicts)
	}

	// conflictFix must resolve mergeBase to rulingTip (actual merge-base), mechanically
	// rebase onto tip, and land cleanly without looping on RefusalConflict.
	var result LoopResult
	_, landed, err := l.conflictFix(ctx, cand, LandOutcome{
		Result:        LandSquashConflict,
		ConflictPaths: []string{"CONFLICT (content): Merge conflict in briefs/item-a.md"},
	}, &result, &PassTiming{})
	if err != nil || !landed {
		t.Fatalf("conflictFix = (landed=%v, err=%v), want (true, nil)", landed, err)
	}
	if steps.lands.Load() != 1 {
		t.Fatalf("land calls = %d, want 1", steps.lands.Load())
	}
	newTip := runGit(t, f.root, "rev-parse", TrunkRef)
	if newTip == tip {
		t.Fatal("trunk tip did not advance after landing conflict-answer")
	}
	if got := runGit(t, f.root, "show", newTip+":briefs/item-a.md"); !strings.Contains(got, "folded by conflict-answer") {
		t.Fatalf("landed briefs/item-a.md missing conflict-answer edit:\n%s", got)
	}
}

// TILLR-37: When ObjectorHeadSHA is already an ancestor of main (e.g. trunk moved past
// an older objector_head_sha even when LastTakeInSHA differs), stageDispatches must mark
// ConflictAnswerOnTrunk and stage on main rather than pinning to the stale pre-ruling SHA.
func TestStageDispatchesSkipsObjectorHeadAlreadyOnTrunk(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}

	// T0 -> T1 (objectorHead on trunk) -> T2 (owner ruling on main).
	t0 := runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(f.root, "step1.txt"), "step 1\n")
	runGit(t, f.root, "add", "step1.txt")
	runGit(t, f.root, "commit", "-qm", "chore: step 1")
	objectorOnTrunk := runGit(t, f.root, "rev-parse", TrunkRef)

	writeForkFile(t, filepath.Join(f.root, "briefs", "item-a.md"),
		"# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** owner ruling on main\n")
	runGit(t, f.root, "add", "briefs/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: owner ruling on main")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	wf := &Workflow{
		Name: "conflict-answer", Version: 1,
		Stages: []WorkflowStage{
			{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
			{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
		},
	}
	d := Decision{
		Action:      ActionDispatch,
		ItemID:      "item-a",
		LaneID:      "lane-1",
		Workflow:    wf,
		NodeIndex:   0,
		NodeBaseSHA: objectorOnTrunk,
		Attempt:     2,
		Reason:      ReasonConflictDesign,
		ConflictID:  "conflict-item-a",
		BlockConflict: &item.Conflict{
			ConflictID:      "conflict-item-a",
			ItemID:          "item-a",
			RunID:           "run-item-a-a1",
			Text:            "needs design clarification",
			Status:          "raised",
			WaitingOn:       "design",
			ObjectorHeadSHA: objectorOnTrunk,
			LastTakeInSHA:   t0, // differs from ObjectorHeadSHA so objectorHeadStale is false
		},
		RunRequest: &run.Request{
			RunID: "run-item-a-a2-n1", ItemID: "item-a", LaneID: "lane-1",
			Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, *d.BlockConflict, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: tip}, l.cfg.Now())
	})

	staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("staged %d decisions, want 1", len(staged))
	}
	if !staged[0].ConflictAnswerOnTrunk {
		t.Fatal("expected staged decision to set ConflictAnswerOnTrunk when ObjectorHeadSHA is an ancestor of main")
	}
	if got := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD"); got != tip {
		t.Fatalf("lane HEAD = %s, want trunk tip %s (stale objectorOnTrunk %s)", got, tip, objectorOnTrunk)
	}
}

// TILLR-21: When a conflict-answer@v1 worktree starts on base_sha (trunk), post-node
// write_scope checking must diff base_sha..head_sha rather than stale
// objector_head_sha..head_sha. Diffing objector_head_sha..head_sha sweeps in every
// unrelated trunk commit between objector_head_sha and base_sha and falsely refuses
// the clean doc-only answer as boundary-scope-escape.
func TestConflictAnswerWriteScopeDiffsBaseSHANotStaleObjectorHead(t *testing.T) {
	ctx := context.Background()

	t.Run("side-branch objector_head_sha while worktree started on trunk base_sha", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

		// Create a side-branch objectorHead off oldBase touching code outside write_scope.
		lane := l.lanePath("lane-1")
		runGit(t, lane, "checkout", "-q", "--detach", oldBase)
		writeNestedFile(t, filepath.Join(lane, "tools", "item-a", "wip.go"), "package wip\n")
		runGit(t, lane, "add", "tools/item-a/wip.go")
		runGit(t, lane, "commit", "-qm", "wip: objector build commit")
		objectorHead := runGit(t, lane, "rev-parse", "HEAD")

		// Advance trunk with an unrelated code file outside conflict-answer's write_scope.
		writeNestedFile(t, filepath.Join(f.root, "tools", "other", "unrelated.go"), "package other\n")
		runGit(t, f.root, "add", "tools/other/unrelated.go")
		runGit(t, f.root, "commit", "-qm", "feat: unrelated trunk commit")
		baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		// Worktree starts on baseSHA; answer node commits ONLY inside briefs/ (write_scope).
		runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
		writeNestedFile(t, filepath.Join(lane, "briefs", "item-a.md"),
			"# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified by answer\n")
		runGit(t, lane, "add", "briefs/item-a.md")
		runGit(t, lane, "commit", "-qm", "docs: conflict-answer edit on base_sha")

		wf := &Workflow{
			Name: "conflict-answer", Version: 1,
			Stages: []WorkflowStage{
				{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
				{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
			},
		}
		runID := "run-item-a-a2-n1"
		d := Decision{
			Action:      ActionDispatch,
			ItemID:      "item-a",
			LaneID:      "lane-1",
			Workflow:    wf,
			NodeIndex:   0,
			NodeBaseSHA: objectorHead, // stale objector_head_sha
			Attempt:     2,
			Reason:      ReasonConflictDesign,
			ConflictID:  "conflict-item-a",
			BlockConflict: &item.Conflict{
				ConflictID:      "conflict-item-a",
				ItemID:          "item-a",
				RunID:           "run-item-a-a1",
				Text:            "needs design clarification",
				Status:          "raised",
				WaitingOn:       "design",
				ObjectorHeadSHA: objectorHead,
				LastTakeInSHA:   oldBase,
			},
			RunRequest: &run.Request{
				RunID: runID, ItemID: "item-a", LaneID: "lane-1",
				Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"},
			},
		}
		laneDir := l.laneDirPath("lane-1")
		writeNestedFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
		writeNestedFile(t, filepath.Join(laneDir, ItemBaseSHAFile), baseSHA+"\n")
		writeNestedFile(t, filepath.Join(l.nodeMetaDir(d), FenceFile), "briefs/\n")
		seedRunRecordFiles(t, f.root, laneDir, runID, "", baseSHA)

		at := l.cfg.Now().UTC()
		reportPath := filepath.Join(t.TempDir(), "answer-report.md")
		writeForkFile(t, reportPath, "Clarified item-a.\nRESULT: done\n")
		rec := run.Record{
			RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
			EndCause:     run.EndNormalExit,
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
				return err
			}
			if err := item.RecordConflict(tx, *d.BlockConflict, at); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})

		var result LoopResult
		handled, err := l.settleNode(ctx, d, rec, "Clarified item-a.\nRESULT: done\n", baseSHA, &result, false)
		if err != nil {
			t.Fatalf("settleNode: %v", err)
		}
		if !handled {
			t.Fatal("expected answer node settlement to advance to check node (handled=true)")
		}
		if detail := latestRefusalDetail(t, f.storePath); strings.Contains(detail, ScopeEscape) {
			t.Fatalf("clean conflict-answer on base_sha was falsely refused as %s: %s", ScopeEscape, detail)
		}
	})

	t.Run("real scope escape on base_sha is still refused", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

		lane := l.lanePath("lane-1")
		runGit(t, lane, "checkout", "-q", "--detach", oldBase)
		writeNestedFile(t, filepath.Join(lane, "tools", "item-a", "wip.go"), "package wip\n")
		runGit(t, lane, "add", "tools/item-a/wip.go")
		runGit(t, lane, "commit", "-qm", "wip: objector build commit")
		objectorHead := runGit(t, lane, "rev-parse", "HEAD")

		writeNestedFile(t, filepath.Join(f.root, "tools", "other", "unrelated.go"), "package other\n")
		runGit(t, f.root, "add", "tools/other/unrelated.go")
		runGit(t, f.root, "commit", "-qm", "feat: unrelated trunk commit")
		baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		// Worktree starts on baseSHA, and answer node illegally touches tools/escaped/bad.go.
		runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
		writeNestedFile(t, filepath.Join(lane, "tools", "escaped", "bad.go"), "package escaped\n")
		runGit(t, lane, "add", "tools/escaped/bad.go")
		runGit(t, lane, "commit", "-qm", "bad: out-of-scope edit")

		wf := &Workflow{
			Name: "conflict-answer", Version: 1,
			Stages: []WorkflowStage{
				{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
				{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
			},
		}
		runID := "run-item-a-a2-n1"
		d := Decision{
			Action:      ActionDispatch,
			ItemID:      "item-a",
			LaneID:      "lane-1",
			Workflow:    wf,
			NodeIndex:   0,
			NodeBaseSHA: objectorHead,
			Attempt:     2,
			Reason:      ReasonConflictDesign,
			ConflictID:  "conflict-item-a",
			BlockConflict: &item.Conflict{
				ConflictID:      "conflict-item-a",
				ItemID:          "item-a",
				RunID:           "run-item-a-a1",
				Text:            "needs design clarification",
				Status:          "raised",
				WaitingOn:       "design",
				ObjectorHeadSHA: objectorHead,
				LastTakeInSHA:   oldBase,
			},
			RunRequest: &run.Request{
				RunID: runID, ItemID: "item-a", LaneID: "lane-1",
				Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"},
			},
		}
		laneDir := l.laneDirPath("lane-1")
		writeNestedFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
		writeNestedFile(t, filepath.Join(laneDir, ItemBaseSHAFile), baseSHA+"\n")
		writeNestedFile(t, filepath.Join(l.nodeMetaDir(d), FenceFile), "briefs/\n")
		seedRunRecordFiles(t, f.root, laneDir, runID, "", baseSHA)

		at := l.cfg.Now().UTC()
		reportPath := filepath.Join(t.TempDir(), "answer-report.md")
		writeForkFile(t, reportPath, "Edited bad file.\nRESULT: done\n")
		rec := run.Record{
			RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
			EndCause:     run.EndNormalExit,
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
				return err
			}
			if err := item.RecordConflict(tx, *d.BlockConflict, at); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})

		var result LoopResult
		if _, err := l.settleNode(ctx, d, rec, "Edited bad file.\nRESULT: done\n", baseSHA, &result, false); err != nil {
			t.Fatalf("settleNode: %v", err)
		}
		detail := latestRefusalDetail(t, f.storePath)
		if !strings.Contains(detail, ScopeEscape) || !strings.Contains(detail, "tools/escaped/bad.go") {
			t.Fatalf("refusal detail = %q, want %s naming tools/escaped/bad.go", detail, ScopeEscape)
		}
		if strings.Contains(detail, "tools/other/unrelated.go") {
			t.Fatalf("refusal detail falsely blamed unrelated trunk file: %q", detail)
		}
	})

	t.Run("preserved objector branch still diffs objector_head_sha..head_sha", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

		// Worktree genuinely starts on objectorHead (which has build commits over oldBase).
		lane := l.lanePath("lane-1")
		runGit(t, lane, "checkout", "-q", "--detach", oldBase)
		writeNestedFile(t, filepath.Join(lane, "tools", "item-a", "wip.go"), "package wip\n")
		runGit(t, lane, "add", "tools/item-a/wip.go")
		runGit(t, lane, "commit", "-qm", "wip: objector build commit")
		objectorHead := runGit(t, lane, "rev-parse", "HEAD")

		// Answer commits only inside briefs/ on top of objectorHead.
		writeNestedFile(t, filepath.Join(lane, "briefs", "item-a.md"),
			"# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified atop objector\n")
		runGit(t, lane, "add", "briefs/item-a.md")
		runGit(t, lane, "commit", "-qm", "docs: conflict-answer atop objectorHead")
		answerHead := runGit(t, lane, "rev-parse", "HEAD")

		if got := l.conflictAnswerDiffBase(ctx, lane, oldBase, objectorHead, answerHead); got != objectorHead {
			t.Fatalf("conflictAnswerDiffBase = %s, want preserved objectorHead %s (not oldBase %s)", got, objectorHead, oldBase)
		}
	})
}

func writeNestedFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	writeForkFile(t, path, content)
}

func latestRefusalDetail(t *testing.T, storePath string) string {
	t.Helper()
	s := openFixture(t, storePath)
	defer s.Close()
	var detail string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, RefusalKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p refusalPayload
			if err := json.Unmarshal(raw, &p); err == nil {
				detail = p.Detail
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read refusal detail: %v", err)
	}
	return detail
}
