package drain

import (
	"context"
	"encoding/json"
	"fmt"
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
type stagedBaseGateSteps struct {
	recordingSteps
	gated []Candidate
}

func (s *stagedBaseGateSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gated = append(s.gated, c)
	return GateOutcome{Outcome: GatePassed}, nil
}

func TestStagedBaseFencesConflictAnswerSettlementAfterResumeMerge(t *testing.T) {
	for _, tc := range []struct {
		name       string
		writePath  string
		writeBody  string
		wantEscape bool
	}{
		{name: "single authorized design edit", writePath: "briefs/item-a.md", writeBody: "# Clarify item-a\n\n- **c1:** clarified after trunk advanced\n"},
		{name: "real scope escape", writePath: "tools/escaped/bad.go", writeBody: "package escaped\n", wantEscape: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := conflictAnswerFixture(t, true)
			l.cfg.Lanes = []string{"lane-1"}
			oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
			lane := l.lanePath("lane-1")

			// The resumed node retains a stale continuation commit from base A. Trunk
			// independently advances to base B with enough unrelated paths to reproduce
			// the consumer's false scope-escape report.
			runGit(t, lane, "checkout", "-qb", "stale-node", oldBase)
			runGit(t, lane, "commit", "--allow-empty", "-qm", "stale resumed node base")
			staleNodeBase := runGit(t, lane, "rev-parse", "HEAD")
			for i := 0; i < 110; i++ {
				writeNestedFile(t, filepath.Join(f.root, "trunk-advance", fmt.Sprintf("unrelated-%03d.txt", i)), "unrelated trunk file\n")
			}
			runGit(t, f.root, "add", "trunk-advance")
			runGit(t, f.root, "commit", "-qm", "advance trunk by 110 unrelated files")
			stagedBase := runGit(t, f.root, "rev-parse", TrunkRef)

			// Resume on the staged trunk base while preserving the stale node commit in
			// the merged history, then let this answer make its one real edit.
			runGit(t, lane, "checkout", "-q", "--detach", stagedBase)
			runGit(t, lane, "merge", "--no-ff", "-m", "resume staged base", "stale-node")
			writeNestedFile(t, filepath.Join(lane, tc.writePath), tc.writeBody)
			runGit(t, lane, "add", tc.writePath)
			runGit(t, lane, "commit", "-qm", "conflict answer edit")
			head := runGit(t, lane, "rev-parse", "HEAD")

			wf := &Workflow{
				Name: "conflict-answer", Version: 1,
				Stages: []WorkflowStage{
					{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
					{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
				},
			}
			runID := "run-item-a-a2-n1-resumed"
			d := Decision{
				Action: ActionDispatch, ItemID: "item-a", LaneID: "lane-1", Workflow: wf,
				NodeIndex: 0, NodeBaseSHA: staleNodeBase, DesignContinuationHead: staleNodeBase,
				Attempt: 2, Reason: ReasonConflictDesign, ConflictID: "conflict-item-a",
				BlockConflict: &item.Conflict{
					ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a1",
					Text: "needs design clarification", Status: "raised", WaitingOn: "design",
					ObjectorHeadSHA: staleNodeBase, LastTakeInSHA: oldBase,
				},
				RunRequest: &run.Request{
					RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
					WorkingDir: WorktreeDir, Command: []string{"true"}, SessionTurn: true,
				},
			}
			if got := l.conflictAnswerDiffBase(ctx, lane, stagedBase, staleNodeBase, head); got != stagedBase {
				t.Fatalf("write-scope diff base = %s, want staged base %s", got, stagedBase)
			}
			if got := l.conflictAnswerSettlementBase(ctx, d, lane, stagedBase, head); got != stagedBase {
				t.Fatalf("conflict-answer settlement base = %s, want staged base %s", got, stagedBase)
			}

			laneDir := l.laneDirPath("lane-1")
			writeNestedFile(t, filepath.Join(laneDir, BaseSHAFile), stagedBase+"\n")
			writeNestedFile(t, filepath.Join(laneDir, ItemBaseSHAFile), stagedBase+"\n")
			writeNestedFile(t, filepath.Join(l.nodeMetaDir(d), FenceFile), "briefs/\n")
			seedRunRecordFiles(t, f.root, laneDir, runID, "", stagedBase)
			at := l.cfg.Now().UTC()
			reportPath := filepath.Join(t.TempDir(), "answer-report.md")
			writeForkFile(t, reportPath, "Answered after resumed merge.\nRESULT: done\n")
			rec := run.Record{
				RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
				State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit,
				StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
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

			steps := &stagedBaseGateSteps{}
			l.cfg.Steps = steps
			var result LoopResult
			handled, err := l.settleNode(ctx, d, rec, "Answered after resumed merge.\nRESULT: done\n", stagedBase, &result, false)
			if err != nil {
				t.Fatalf("settleNode: %v", err)
			}
			if !handled {
				t.Fatal("settleNode did not consume the answer")
			}
			detail := latestRefusalDetail(t, f.storePath)
			if !tc.wantEscape {
				if detail != "" {
					t.Fatalf("authorized answer refused after resume merge: %s", detail)
				}
				if len(steps.gated) != 1 || steps.gated[0].BaseSHA != stagedBase {
					t.Fatalf("gate candidates = %+v, want one candidate based at staged base %s", steps.gated, stagedBase)
				}
				return
			}
			if !strings.Contains(detail, ScopeEscape) || !strings.Contains(detail, tc.writePath) {
				t.Fatalf("refusal detail = %q, want %s naming %s", detail, ScopeEscape, tc.writePath)
			}
			if strings.Contains(detail, "trunk-advance/") {
				t.Fatalf("refusal detail falsely charged unrelated trunk advance: %q", detail)
			}
			if len(steps.gated) != 0 {
				t.Fatalf("out-of-scope answer reached gate with candidates %+v", steps.gated)
			}
		})
	}
}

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

func latestRefusalPayload(t *testing.T, storePath string) (refusalPayload, bool) {
	t.Helper()
	s := openFixture(t, storePath)
	defer s.Close()
	var payload refusalPayload
	var found bool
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
			if err := json.Unmarshal(raw, &payload); err == nil {
				found = true
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("read refusal payload: %v", err)
	}
	return payload, found
}

func latestRefusalDetail(t *testing.T, storePath string) string {
	t.Helper()
	p, ok := latestRefusalPayload(t, storePath)
	if !ok {
		return ""
	}
	return p.Detail
}

func TestConflictAnswerStageNodeBaseSHAWithTriageVersion(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	// Create a sibling objector commit off baseSHA touching an out-of-scope file, then
	// return lane-1 to baseSHA (as triage node 0 leaves it when TriageVersion != "").
	lane := l.lanePath("lane-1")
	runGit(t, lane, "checkout", "-qb", "sibling-obj", baseSHA)
	writeNestedFile(t, filepath.Join(lane, "tools", "other", "objector_only.go"), "package other\n")
	runGit(t, lane, "add", "tools/other/objector_only.go")
	runGit(t, lane, "commit", "-qm", "wip: sibling objector commit")
	objectorHead := runGit(t, lane, "rev-parse", "HEAD")
	runGit(t, lane, "checkout", "-q", "--detach", baseSHA)

	wf := &Workflow{
		Name: "conflict-answer", Version: 1,
		Stages: []WorkflowStage{
			{ID: "triage", Kind: "agent", Seat: "design", Access: "read_only"},
			{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
			{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
		},
	}
	// Simulate a decision carrying stale NodeBaseSHA=objectorHead while TriageVersion != ""
	// (so stageDispatches checks out baseSHA, not objectorHead).
	d := Decision{
		Action:      ActionDispatch,
		ItemID:      "item-a",
		LaneID:      "lane-1",
		Workflow:    wf,
		NodeIndex:   1,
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
			TriageVersion:   "v1",
			ObjectorHeadSHA: objectorHead,
			LastTakeInSHA:   baseSHA,
		},
		RunRequest: &run.Request{
			RunID: "run-item-a-a2-n2", ItemID: "item-a", LaneID: "lane-1",
			Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		return item.RecordConflict(tx, *d.BlockConflict, l.cfg.Now().UTC())
	})
	planned := decisionFor(t, l, "item-a")
	if planned.decision.NodeBaseSHA != "" {
		t.Fatalf("planned NodeBaseSHA = %s, want empty when TriageVersion != \"\" (not sibling objectorHead %s)", planned.decision.NodeBaseSHA, objectorHead)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: baseSHA}, l.cfg.Now())
	})

	staged, err := l.stageDispatches(ctx, []Decision{d}, baseSHA, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("staged %d decisions, want 1", len(staged))
	}
	if staged[0].NodeBaseSHA != baseSHA {
		t.Fatalf("staged[0].NodeBaseSHA = %s, want checked-out baseSHA %s (not sibling objectorHead %s)", staged[0].NodeBaseSHA, baseSHA, objectorHead)
	}
	if got := l.headOf(ctx, "lane-1"); got != baseSHA {
		t.Fatalf("l.headOf(lane-1) = %s, want baseSHA %s (objectorHead=%s)", got, baseSHA, objectorHead)
	}
}

func TestConflictAnswerSiblingObjectorWriteScopeAndSettlement(t *testing.T) {
	ctx := context.Background()

	t.Run("sibling objector_head_sha with in-scope answer does not trigger boundary-scope-escape", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		// Sibling objector commit branched off baseSHA touching an out-of-scope file.
		lane := l.lanePath("lane-1")
		runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
		writeNestedFile(t, filepath.Join(lane, "tools", "other", "objector_only.go"), "package other\n")
		runGit(t, lane, "add", "tools/other/objector_only.go")
		runGit(t, lane, "commit", "-qm", "wip: sibling objector commit")
		objectorHead := runGit(t, lane, "rev-parse", "HEAD")

		// Answer node starts on baseSHA and commits only inside briefs/.
		runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
		writeNestedFile(t, filepath.Join(lane, "briefs", "item-a.md"),
			"# Clarify item-a\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** clarified atop baseSHA\n")
		runGit(t, lane, "add", "briefs/item-a.md")
		runGit(t, lane, "commit", "-qm", "docs: conflict-answer atop baseSHA")
		answerHead := runGit(t, lane, "rev-parse", "HEAD")

		// fenceDiffBase must resolve sibling objectorHead to baseSHA, never objectorHead.
		cand := Candidate{
			ItemID:   "item-a",
			LaneID:   "lane-1",
			RunID:    "run-item-a-a2-n2",
			Worktree: lane,
			BaseSHA:  objectorHead,
			HeadSHA:  answerHead,
		}
		gotDiffBase, err := l.fenceDiffBase(ctx, cand)
		if err != nil {
			t.Fatalf("fenceDiffBase: %v", err)
		}
		if gotDiffBase != baseSHA {
			t.Fatalf("fenceDiffBase = %s, want baseSHA %s (not sibling objectorHead %s)", gotDiffBase, baseSHA, objectorHead)
		}

		// conflictAnswerSettlementBase must return baseSHA for sibling objectorHead or TriageVersion != "".
		wf := &Workflow{
			Name: "conflict-answer", Version: 1,
			Stages: []WorkflowStage{
				{ID: "answer", Kind: "agent", Seat: "design", Access: "write", WriteScope: WorkflowScope{Paths: []string{"briefs/item-a.md"}}},
				{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
			},
		}
		d := Decision{
			Action:      ActionDispatch,
			ItemID:      "item-a",
			LaneID:      "lane-1",
			Workflow:    wf,
			NodeIndex:   0,
			NodeBaseSHA: objectorHead,
			Attempt:     2,
			ConflictID:  "conflict-item-a",
			BlockConflict: &item.Conflict{
				ConflictID:      "conflict-item-a",
				ItemID:          "item-a",
				RunID:           "run-item-a-a1",
				Text:            "needs design clarification",
				Status:          "raised",
				WaitingOn:       "design",
				ObjectorHeadSHA: objectorHead,
				LastTakeInSHA:   baseSHA,
			},
			RunRequest: &run.Request{RunID: "run-item-a-a2-n2", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", WorkingDir: WorktreeDir},
		}
		if got := l.conflictAnswerSettlementBase(ctx, d, lane, baseSHA, answerHead); got != baseSHA {
			t.Fatalf("conflictAnswerSettlementBase(sibling) = %s, want %s", got, baseSHA)
		}

		laneDir := l.laneDirPath("lane-1")
		writeNestedFile(t, filepath.Join(l.nodeMetaDir(d), FenceFile), "briefs/item-a.md\n")
		writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
		writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), baseSHA+"\n")
		seedRunRecordFiles(t, f.root, laneDir, d.RunRequest.RunID, "", baseSHA)
		reportPath := filepath.Join(t.TempDir(), "answer-report.md")
		at := l.cfg.Now().UTC()
		writeForkFile(t, reportPath, "Clarified.\nRESULT: done\n")
		rec := run.Record{
			RunID: d.RunRequest.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
			State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
				return err
			}
			if err := item.RecordConflict(tx, *d.BlockConflict, l.cfg.Now().UTC()); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})

		var result LoopResult
		handled, err := l.settleNode(ctx, d, rec, "Clarified.\nRESULT: done\n", baseSHA, &result, false)
		if err != nil {
			t.Fatalf("settleNode: %v", err)
		}
		if !handled {
			t.Fatal("expected answer node settlement to advance to check node (handled=true)")
		}
		if detail := latestRefusalDetail(t, f.storePath); detail != "" {
			t.Fatalf("clean in-scope answer was refused: %q", detail)
		}
	})

	t.Run("real out-of-scope edit by answer node is still refused with ancestor nodeBase", func(t *testing.T) {
		f, l := conflictAnswerFixture(t, true)
		l.cfg.Lanes = []string{"lane-1"}
		baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		// Sibling objector commit off baseSHA touching tools/other/objector_only.go.
		lane := l.lanePath("lane-1")
		runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
		writeNestedFile(t, filepath.Join(lane, "tools", "other", "objector_only.go"), "package other\n")
		runGit(t, lane, "add", "tools/other/objector_only.go")
		runGit(t, lane, "commit", "-qm", "wip: sibling objector commit")
		objectorHead := runGit(t, lane, "rev-parse", "HEAD")

		// Answer node starts on baseSHA and commits an out-of-scope file tools/escaped/bad.go.
		runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
		writeNestedFile(t, filepath.Join(lane, "tools", "escaped", "bad.go"), "package bad\n")
		runGit(t, lane, "add", "tools/escaped/bad.go")
		runGit(t, lane, "commit", "-qm", "bad: out-of-scope edit")

		d := Decision{
			Action:      ActionDispatch,
			ItemID:      "item-a",
			LaneID:      "lane-1",
			Workflow:    &Workflow{Name: "conflict-answer", Version: 1, Stages: []WorkflowStage{{ID: "answer", Kind: "agent", Seat: "design", Access: "write", WriteScope: WorkflowScope{Paths: []string{"briefs/item-a.md"}}}}},
			NodeIndex:   0,
			NodeBaseSHA: objectorHead,
			Attempt:     2,
			ConflictID:  "conflict-item-a",
			BlockConflict: &item.Conflict{
				ConflictID:      "conflict-item-a",
				ItemID:          "item-a",
				RunID:           "run-item-a-a1",
				Text:            "needs design clarification",
				Status:          "raised",
				WaitingOn:       "design",
				TriageVersion:   "v1",
				ObjectorHeadSHA: objectorHead,
				LastTakeInSHA:   baseSHA,
			},
			RunRequest: &run.Request{RunID: "run-item-a-a2-n2", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", WorkingDir: WorktreeDir},
		}
		laneDir := l.laneDirPath("lane-1")
		writeNestedFile(t, filepath.Join(l.nodeMetaDir(d), FenceFile), "briefs/item-a.md\n")
		writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
		writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), baseSHA+"\n")
		seedRunRecordFiles(t, f.root, laneDir, d.RunRequest.RunID, "", baseSHA)
		reportPath := filepath.Join(t.TempDir(), "answer-report.md")
		at := l.cfg.Now().UTC()
		writeForkFile(t, reportPath, "Edited bad file.\nRESULT: done\n")
		rec := run.Record{
			RunID: d.RunRequest.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
			State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
				return err
			}
			if err := item.RecordConflict(tx, *d.BlockConflict, l.cfg.Now().UTC()); err != nil {
				return err
			}
			return applyTerminal(tx, rec)
		})

		var result LoopResult
		handled, err := l.settleNode(ctx, d, rec, "Edited bad file.\nRESULT: done\n", baseSHA, &result, false)
		if err != nil {
			t.Fatalf("settleNode: %v", err)
		}
		if !handled {
			t.Fatal("expected settleNode to refuse real out-of-scope edit")
		}
		p, ok := latestRefusalPayload(t, f.storePath)
		if !ok {
			t.Fatal("expected refusal payload in store")
		}
		if !strings.Contains(p.Detail, ScopeEscape) || !strings.Contains(p.Detail, "tools/escaped/bad.go") {
			t.Fatalf("refusal detail = %q, want %s naming tools/escaped/bad.go", p.Detail, ScopeEscape)
		}
		if strings.Contains(p.Detail, "tools/other/objector_only.go") {
			t.Fatalf("refusal detail falsely blamed sibling objector file: %q", p.Detail)
		}
		if p.WorkerSession == nil {
			t.Fatal("expected refusal payload to persist WorkerSession")
		}
		if p.WorkerSession.NodeBaseSHA != baseSHA || p.WorkerSession.HeadSHA != baseSHA {
			t.Fatalf("WorkerSession = (NodeBaseSHA=%s, HeadSHA=%s), want both %s", p.WorkerSession.NodeBaseSHA, p.WorkerSession.HeadSHA, baseSHA)
		}
	})
}

func TestSettleNodeFormatNonAncestorNodeBase(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name  string
		amend bool
	}{
		{name: "read_only git reset --hard is still refused", amend: false},
		{name: "read_only git commit --amend is still refused", amend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := conflictAnswerFixture(t, false)
			l.cfg.Lanes = []string{"lane-1"}
			baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

			lane := l.lanePath("lane-1")
			runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
			writeNestedFile(t, filepath.Join(lane, "tools", "item-a", "a.go"), "package a\n")
			runGit(t, lane, "add", "tools/item-a/a.go")
			runGit(t, lane, "commit", "-qm", "wip: prior commit")
			nodeBase := runGit(t, lane, "rev-parse", "HEAD")

			if tc.amend {
				writeNestedFile(t, filepath.Join(lane, "tools", "item-a", "a.go"), "package a\n// amended\n")
				runGit(t, lane, "add", "tools/item-a/a.go")
				runGit(t, lane, "commit", "-qm", "amended", "--amend")
			} else {
				runGit(t, lane, "reset", "--hard", baseSHA)
			}

			d := Decision{
				Action:      ActionDispatch,
				ItemID:      "item-a",
				LaneID:      "lane-1",
				Workflow:    &Workflow{Name: "build-review", Version: 1, Stages: []WorkflowStage{{ID: "review", Kind: "agent", Seat: "review", Access: "read_only"}}},
				NodeIndex:   0,
				NodeBaseSHA: nodeBase,
				Attempt:     1,
				RunRequest:  &run.Request{RunID: "run-item-a-ro", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", WorkingDir: WorktreeDir},
			}
			laneDir := l.laneDirPath("lane-1")
			writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
			writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), baseSHA+"\n")
			seedRunRecordFiles(t, f.root, laneDir, d.RunRequest.RunID, "", baseSHA)
			reportPath := filepath.Join(t.TempDir(), "ro-report.md")
			at := l.cfg.Now().UTC()
			writeForkFile(t, reportPath, "Reviewed.\nRESULT: done\n")
			rec := run.Record{
				RunID: d.RunRequest.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
				State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
				StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
				ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return applyTerminal(tx, rec)
			})

			var result LoopResult
			handled, err := l.settleNode(ctx, d, rec, "Reviewed.\nRESULT: done\n", baseSHA, &result, false)
			if err != nil || !handled {
				t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
			}
			p, ok := latestRefusalPayload(t, f.storePath)
			if !ok || p.Step != RefusalFence {
				t.Fatalf("refusal = %+v (ok=%v), want Step=%s", p, ok, RefusalFence)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		rebase bool
	}{
		{name: "write rebase onto newer trunk with out-of-scope file is still fenced", rebase: true},
		{name: "write amend with out-of-scope file is still fenced", rebase: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := conflictAnswerFixture(t, false)
			l.cfg.Lanes = []string{"lane-1"}
			baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

			lane := l.lanePath("lane-1")
			runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
			writeNestedFile(t, filepath.Join(lane, "tools", "item-a", "a.go"), "package a\n")
			runGit(t, lane, "add", "tools/item-a/a.go")
			runGit(t, lane, "commit", "-qm", "wip: in-scope commit")
			nodeBase := runGit(t, lane, "rev-parse", "HEAD")

			if tc.rebase {
				// Advance trunk in f.root so baseSHA is no longer an ancestor of rebased head.
				writeNestedFile(t, filepath.Join(f.root, "README.md"), "trunk advance\n")
				runGit(t, f.root, "add", "README.md")
				runGit(t, f.root, "commit", "-qm", "chore: advance trunk")
				newTrunk := runGit(t, f.root, "rev-parse", TrunkRef)
				runGit(t, lane, "checkout", "-q", "--detach", newTrunk)
				writeNestedFile(t, filepath.Join(lane, "tools", "item-a", "a.go"), "package a\n")
				writeNestedFile(t, filepath.Join(lane, "tools", "escaped", "bad.go"), "package bad\n")
				runGit(t, lane, "add", "tools/item-a/a.go", "tools/escaped/bad.go")
				runGit(t, lane, "commit", "-qm", "rebased with out-of-scope file")
			} else {
				writeNestedFile(t, filepath.Join(lane, "tools", "escaped", "bad.go"), "package bad\n")
				runGit(t, lane, "add", "tools/escaped/bad.go")
				runGit(t, lane, "commit", "-qm", "amended with out-of-scope file", "--amend")
			}

			d := Decision{
				Action:      ActionDispatch,
				ItemID:      "item-a",
				LaneID:      "lane-1",
				Workflow:    &Workflow{Name: "build-review", Version: 1, Stages: []WorkflowStage{{ID: "build", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"tools/item-a/"}}}}},
				NodeIndex:   0,
				NodeBaseSHA: nodeBase,
				Attempt:     1,
				RunRequest:  &run.Request{RunID: "run-item-a-write", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", WorkingDir: WorktreeDir},
			}
			laneDir := l.laneDirPath("lane-1")
			writeNestedFile(t, filepath.Join(l.nodeMetaDir(d), FenceFile), "tools/item-a/\n")
			writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
			writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), baseSHA+"\n")
			seedRunRecordFiles(t, f.root, laneDir, d.RunRequest.RunID, "", baseSHA)
			reportPath := filepath.Join(t.TempDir(), "write-report.md")
			at := l.cfg.Now().UTC()
			writeForkFile(t, reportPath, "Done.\nRESULT: done\n")
			rec := run.Record{
				RunID: d.RunRequest.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
				State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
				StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
				ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return applyTerminal(tx, rec)
			})

			var result LoopResult
			handled, err := l.settleNode(ctx, d, rec, "Done.\nRESULT: done\n", baseSHA, &result, false)
			if err != nil || !handled {
				t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
			}
			detail := latestRefusalDetail(t, f.storePath)
			if !strings.Contains(detail, ScopeEscape) || !strings.Contains(detail, "tools/escaped/bad.go") {
				t.Fatalf("refusal detail = %q, want %s naming tools/escaped/bad.go", detail, ScopeEscape)
			}
		})
	}
}

func TestSettleWorkflowOwnerQuestionSiblingObjector(t *testing.T) {
	ctx := context.Background()
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	lane := l.lanePath("lane-1")
	runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
	writeNestedFile(t, filepath.Join(lane, "tools", "other", "objector_only.go"), "package other\n")
	runGit(t, lane, "add", "tools/other/objector_only.go")
	runGit(t, lane, "commit", "-qm", "wip: sibling objector commit")
	objectorHead := runGit(t, lane, "rev-parse", "HEAD")

	// Answer node starts on baseSHA and commits an owner question inside docs/ (a document_path).
	runGit(t, lane, "checkout", "-q", "--detach", baseSHA)
	writeNestedFile(t, filepath.Join(lane, "docs", "design", "item-a.md"),
		"# Clarify item-a\n\n<!-- vantage:question id=\"q-owner-1\" status=\"open\" -->\nShould item-a proceed?\n")
	runGit(t, lane, "add", "docs/design/item-a.md")
	runGit(t, lane, "commit", "-qm", "docs: add owner question")

	d := Decision{
		Action:      ActionDispatch,
		ItemID:      "item-a",
		LaneID:      "lane-1",
		Workflow:    &Workflow{Name: "conflict-answer", Version: 1, Stages: []WorkflowStage{{ID: "answer", Kind: "agent", Seat: "design", Access: "write", WriteScope: WorkflowScope{Paths: []string{"docs/design/item-a.md"}}}}},
		NodeIndex:   0,
		NodeBaseSHA: baseSHA,
		Attempt:     2,
		ConflictID:  "conflict-item-a",
		BlockConflict: &item.Conflict{
			ConflictID:      "conflict-item-a",
			ItemID:          "item-a",
			RunID:           "run-item-a-a1",
			Text:            "needs owner ruling",
			Status:          "raised",
			WaitingOn:       "design",
			ObjectorHeadSHA: objectorHead,
			LastTakeInSHA:   baseSHA,
		},
		RunRequest: &run.Request{RunID: "run-item-a-owner-q", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", WorkingDir: WorktreeDir},
	}
	laneDir := l.laneDirPath("lane-1")
	writeNestedFile(t, filepath.Join(l.nodeMetaDir(d), FenceFile), "docs/design/item-a.md\n")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), baseSHA+"\n")
	seedRunRecordFiles(t, f.root, laneDir, d.RunRequest.RunID, "", baseSHA)
	report := "Asking owner.\nNEXT-ACTOR: owner\nRESULT: blocked\n"
	reportPath := filepath.Join(t.TempDir(), "owner-q-report.md")
	at := l.cfg.Now().UTC()
	writeForkFile(t, reportPath, report)
	rec := run.Record{
		RunID: d.RunRequest.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture",
		State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
		StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, *d.BlockConflict, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return applyTerminal(tx, rec)
	})

	var result LoopResult
	handled, err := l.settleNode(ctx, d, rec, report, baseSHA, &result, false)
	if err != nil || !handled {
		t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
	}
	if detail := latestRefusalDetail(t, f.storePath); detail != "" {
		t.Fatalf("sibling ObjectorHeadSHA caused false refusal: %q", detail)
	}
}

// staleObjectorDecision is a fresh eligible conflict-answer decision for item-a whose
// objector head is objector and whose last take-in is last, staged against trunk tip.
func staleObjectorDecision(f refusalLoopFixture, objector, last string) Decision {
	wf := &Workflow{
		Name: "conflict-answer", Version: 1,
		Stages: []WorkflowStage{
			{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
			{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
		},
	}
	return Decision{
		Action: ActionDispatch, ItemID: "item-a", LaneID: "lane-1", Workflow: wf, NodeIndex: 0,
		Attempt: 2, Reason: ReasonConflictDesign, ConflictID: "conflict-item-a",
		BlockConflict: &item.Conflict{
			ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a1",
			Text: "needs design clarification", Status: "raised", WaitingOn: "design",
			ObjectorHeadSHA: objector, LastTakeInSHA: last,
		},
		RunRequest: &run.Request{
			RunID: "run-item-a-a2-n1", ItemID: "item-a", LaneID: "lane-1",
			Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"},
		},
	}
}

// staleObjectorStage records the raised conflict and the dispatch claim, then stages d.
func staleObjectorStage(t *testing.T, f refusalLoopFixture, l *Loop, d Decision, tip string) ([]Decision, error) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, *d.BlockConflict, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: tip}, l.cfg.Now())
	})
	return l.stageDispatches(context.Background(), []Decision{d}, tip, &LoopResult{})
}

// offTrunkCommit commits file on a detached side head of base and returns that head; the
// trunk branch stays where it was, so the head is not contained in trunk.
func offTrunkCommit(t *testing.T, root, base, file, content string) string {
	t.Helper()
	cur := runGit(t, root, "rev-parse", "--abbrev-ref", "HEAD")
	runGit(t, root, "checkout", "-q", "--detach", base)
	writeForkFile(t, filepath.Join(root, file), content)
	runGit(t, root, "add", file)
	runGit(t, root, "commit", "-qm", "side: "+file)
	sha := runGit(t, root, "rev-parse", "HEAD")
	runGit(t, root, "checkout", "-q", cur)
	return sha
}

func TestStageDispatchesConflictAnswerAtOrContainedInTrunk(t *testing.T) {
	for _, tc := range []string{"equal", "contained"} {
		t.Run(tc, func(t *testing.T) {
			f, l := conflictAnswerFixture(t, true)
			l.cfg.Lanes = []string{"lane-1"}
			t0 := runGit(t, f.root, "rev-parse", TrunkRef)
			writeForkFile(t, filepath.Join(f.root, "step1.txt"), "step 1\n")
			runGit(t, f.root, "add", "step1.txt")
			runGit(t, f.root, "commit", "-qm", "chore: step 1")
			objector := runGit(t, f.root, "rev-parse", TrunkRef)
			writeForkFile(t, filepath.Join(f.root, "step2.txt"), "step 2\n")
			runGit(t, f.root, "add", "step2.txt")
			runGit(t, f.root, "commit", "-qm", "chore: step 2")
			tip := runGit(t, f.root, "rev-parse", TrunkRef)
			if tc == "equal" {
				objector = tip
			}
			staged, err := staleObjectorStage(t, f, l, staleObjectorDecision(f, objector, t0), tip)
			if err != nil || len(staged) != 1 {
				t.Fatalf("stageDispatches = (%d, %v), want one staged decision", len(staged), err)
			}
			if !staged[0].ConflictAnswerOnTrunk {
				t.Fatal("want ConflictAnswerOnTrunk for a trunk-contained objector head")
			}
			if got := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD"); got != tip {
				t.Fatalf("lane HEAD = %s, want trunk tip %s", got, tip)
			}
		})
	}
}

func TestStageDispatchesConflictAnswerDonorPredatesLandedTrunkUpdate(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	objector := offTrunkCommit(t, f.root, base, "side.txt", "side work\n")
	writeForkFile(t, filepath.Join(f.root, "plan.md"), "<!-- tillr: item id=\"item-a\" paths=\"tools/\" -->\n\nDefinition of item-a.\n")
	runGit(t, f.root, "add", "plan.md")
	runGit(t, f.root, "commit", "-qm", "docs: trunk adds the body source")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'plan.md' WHERE item_id = 'item-a'`)
		return err
	})
	staged, err := staleObjectorStage(t, f, l, staleObjectorDecision(f, objector, base), tip)
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches = (%d, %v), want one staged decision", len(staged), err)
	}
	if !staged[0].ConflictAnswerOnTrunk {
		t.Fatal("want ConflictAnswerOnTrunk for a donor predating a landed trunk update")
	}
	if got := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD"); got != tip {
		t.Fatalf("lane HEAD = %s, want trunk tip %s", got, tip)
	}
}

func TestStageDispatchesConflictAnswerKeepsCurrentObjectorHead(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	objector := offTrunkCommit(t, f.root, base, "side.txt", "side work\n")
	writeForkFile(t, filepath.Join(f.root, "other.txt"), "unrelated\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "chore: unrelated trunk commit")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	kept := staleObjectorDecision(f, objector, base)
	kept.NodeBaseSHA = objector
	staged, err := staleObjectorStage(t, f, l, kept, tip)
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches = (%d, %v), want one staged decision", len(staged), err)
	}
	if staged[0].ConflictAnswerOnTrunk {
		t.Fatal("a current donor must not be sent to trunk")
	}
}

func TestStageDispatchesConflictAnswerNoBuildCommitUsesSkipPath(t *testing.T) {
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(f.root, "other.txt"), "unrelated\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "chore: unrelated trunk commit")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	staged, err := staleObjectorStage(t, f, l, staleObjectorDecision(f, base, base), tip)
	if err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches = (%d, %v), want one staged decision", len(staged), err)
	}
	if got := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD"); got != tip {
		t.Fatalf("lane HEAD = %s, want trunk tip %s", got, tip)
	}
}

// onePlannerPass runs one planner pass and answers its result.
func onePlannerPass(ctx context.Context, l *Loop) (LoopResult, error) {
	var res LoopResult
	_, err := l.pass(ctx, &res)
	return res, err
}

// staleLookupFixture builds item-a with a trunk that has moved past base, and returns the
// fixture, the loop, base, and the trunk tip.
func staleLookupFixture(t *testing.T) (refusalLoopFixture, *Loop, string, string) {
	t.Helper()
	f, l := conflictAnswerFixture(t, true)
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(f.root, "other.txt"), "unrelated\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "chore: unrelated trunk commit")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	return f, l, base, tip
}

const staleLookupBogus = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

// recordStaleLookupConflict records item-a's raised design conflict with the given heads.
func recordStaleLookupConflict(t *testing.T, f refusalLoopFixture, l *Loop, objector, last string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		c := item.Conflict{ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a1", Text: "needs design clarification", Status: "raised", WaitingOn: "design", ObjectorHeadSHA: objector, LastTakeInSHA: last}
		return item.RecordConflict(tx, c, l.cfg.Now().UTC())
	})
}

// TestStageDispatchesConflictAnswerLookupErrorHoldsUntilExplicitRecovery is the three-pass
// regression. Pass 1 faults on a Check 1 or Check 2 lookup error and stages nothing. Pass 2 is
// a real planner pass that dispatches nothing while the fault is active. Recovery is the
// unstarted stage-failed run's retry or clear-fault; the cause is repaired in the conflict
// record. Pass 3 is again a real planner pass and must dispatch design.
func TestStageDispatchesConflictAnswerLookupErrorHoldsUntilExplicitRecovery(t *testing.T) {
	for _, lookup := range []string{"check1", "check2"} {
		for _, recovery := range []string{"retry", "clear-fault"} {
			t.Run(lookup+"/"+recovery, func(t *testing.T) {
				ctx := context.Background()
				f, l, base, tip := staleLookupFixture(t)
				const wantRun = "run-item-a-a2-n1"
				objector, last := staleLookupBogus, base
				if lookup == "check2" {
					// Check 1 passes (a real off-trunk head); Check 2 fails on the unresolvable donor base.
					objector = offTrunkCommit(t, f.root, base, "side.txt", "side work\n")
					last = staleLookupBogus
				}

				// Pass 1: nothing stages; the claim is retracted and a classified fault is durable.
				staged, err := staleObjectorStage(t, f, l, staleObjectorDecision(f, objector, last), tip)
				if err != nil {
					t.Fatalf("pass 1 stageDispatches: %v", err)
				}
				if len(staged) != 0 {
					t.Fatalf("pass 1 staged %d decisions, want none", len(staged))
				}
				var fault ItemFault
				fixtureRead(t, f, func(r *store.Reader) error {
					faults, err := ReadItemFaults(r)
					fault = faults["item-a"]
					return err
				})
				if fault.Reason != ReasonStageFailed || fault.ItemID != "item-a" || fault.RunID != wantRun || fault.LaneID != "lane-1" {
					t.Fatalf("fault = %+v, want stage-failed on item-a / %s / lane-1", fault, wantRun)
				}
				if !strings.Contains(fault.Detail, objector) || !strings.Contains(fault.Detail, "item-a") {
					t.Fatalf("fault detail = %q, want the item, the objector head and the underlying error", fault.Detail)
				}
				if lookup == "check2" && (!strings.Contains(fault.Detail, "donor base") || !strings.Contains(fault.Detail, staleLookupBogus)) {
					t.Fatalf("check2 fault detail = %q, want the invalid donor base %s and its lookup failure", fault.Detail, staleLookupBogus)
				}
				if c, ok, err := l.conflictForItem(ctx, "item-a"); err != nil || !ok || c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" {
					t.Fatalf("pass 1 conflict = (%+v, %v, %v), want raised on design with no design run", c, ok, err)
				}

				// Pass 2: a real planner pass withholds dispatch while the fault is active.
				res, err := onePlannerPass(ctx, l)
				if err != nil || res.Dispatched != 0 || !strings.Contains(res.Detail, "item-a (stage-failed)") {
					t.Fatalf("pass 2 = (dispatched %d, %v, detail %q), want nothing dispatched and item-a held stage-failed", res.Dispatched, err, res.Detail)
				}
				if !itemFaultActive(t, f, "item-a") {
					t.Fatal("pass 2 cleared the fault without recovery")
				}

				// Recovery: the stage-failed run is retried, or the fault is cleared.
				if recovery == "retry" {
					fixtureWrite(t, f, func(tx *store.Tx) error {
						_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: "item-a", RunID: wantRun, By: "operator", Why: "repaired donor base", At: l.cfg.Now().Add(time.Minute)})
						return err
					})
				} else {
					fixtureWrite(t, f, func(tx *store.Tx) error {
						return ClearItemFault(tx, "item-a", fault.Seq, l.cfg.Now().Add(time.Minute).UTC())
					})
				}
				if itemFaultActive(t, f, "item-a") {
					t.Fatalf("%s left the item fault active", recovery)
				}

				// Repair the cause: check1 names a trunk-equal head, which stages on trunk; check2
				// names a valid donor base, a current donor, which must not be staged on trunk.
				if lookup == "check1" {
					recordStaleLookupConflict(t, f, l, tip, base)
				} else {
					recordStaleLookupConflict(t, f, l, objector, base)
				}
				res, err = onePlannerPass(ctx, l)
				if err != nil || res.Dispatched != 1 {
					t.Fatalf("pass 3 = (dispatched %d, %v), want the planner to dispatch design once", res.Dispatched, err)
				}
				got := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD")
				if lookup == "check1" && got != tip {
					t.Fatalf("pass 3 lane HEAD = %s, want trunk tip %s", got, tip)
				}
				if lookup == "check2" && got == tip {
					t.Fatalf("pass 3 lane HEAD = trunk tip %s, want the current donor kept off trunk", got)
				}
			})
		}
	}
}

// TestConflictAnswerTypedFaultKeepsExistingClearCommand holds a typed preserve fault on the
// conflict-answer item. The planner withholds dispatch while it is active, the presented
// recovery is the fault's existing clear-fault command, and clearing it dispatches design.
func TestConflictAnswerTypedFaultKeepsExistingClearCommand(t *testing.T) {
	ctx := context.Background()
	f, l, base, tip := staleLookupFixture(t)
	recordStaleLookupConflict(t, f, l, tip, base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`)
		return err
	})
	cand := Candidate{ItemID: "item-a", RunID: "run-item-a-a2-n1", LaneID: "lane-1"}
	if err := l.holdItemFault(ctx, cand, ReasonPreserveFailed, "preserve failed before design staging"); err != nil {
		t.Fatal(err)
	}
	var fault ItemFault
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		fault = faults["item-a"]
		return err
	})
	if fault.Reason != ReasonPreserveFailed {
		t.Fatalf("fault = %+v, want a preserve-failed fault", fault)
	}
	if detail := faultClearDetail(fault, f.storePath); !strings.Contains(detail, "clear-fault") {
		t.Fatalf("presented recovery %q, want the fault's clear-fault command", detail)
	}
	res, err := onePlannerPass(ctx, l)
	if err != nil || res.Dispatched != 0 {
		t.Fatalf("pass with typed fault = (dispatched %d, %v), want nothing dispatched", res.Dispatched, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return ClearItemFault(tx, "item-a", fault.Seq, l.cfg.Now().Add(time.Minute).UTC())
	})
	res, err = onePlannerPass(ctx, l)
	if err != nil || res.Dispatched != 1 {
		t.Fatalf("pass after clear-fault = (dispatched %d, %v), want design dispatched once", res.Dispatched, err)
	}
}
