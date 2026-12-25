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

	"github.com/mschulkind-oss/tillr-drain/internal/lanelock"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanic"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkGreenLoopExclusionsAndReset(t *testing.T) {
	ctx := context.Background()
	f, l, _, _, base, _ := ordinaryCandidateFixture(t)

	// Make base unproved by setting refs/tillr/green to an earlier commit (or removing it),
	// then mark lane-1 as staged unproved, and also seed excluded lanes.
	runGit(t, f.root, "update-ref", "-d", "refs/tillr/green")

	laneDir := l.laneDirPath("lane-1")
	if err := trunkgreen.MarkStagedUnproved(laneDir, base); err != nil {
		t.Fatal(err)
	}

	// Add a second commit on main and advance refs/tillr/green to it.
	writeForkFile(t, filepath.Join(f.root, "other.txt"), "other\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "other landing")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", "refs/tillr/green", tip)

	// Add leased lanes for fixer-main-*, remote-sync-*, and a fork lane.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, spec := range []struct {
			lane, item, runID string
		}{
			{"lane-fixer", "fixer-main-abc123", "run-fixer-1"},
			{"lane-sync", "remote-sync-1", "run-sync-1"},
			{"lane-fork", "item-fork-1", "run-fork-1"},
		} {
			if err := os.MkdirAll(filepath.Join(l.laneDirPath(spec.lane), WorktreeDir), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(l.laneDirPath(spec.lane), BaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(l.laneDirPath(spec.lane), ItemBaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
				return err
			}
			if spec.lane == "lane-fork" {
				if err := os.WriteFile(filepath.Join(l.laneDirPath(spec.lane), TargetFile), []byte("/tmp/fork\n"), 0o644); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?,?,?,?,?,?,?)`, spec.runID, spec.item, spec.lane, "fixture", "running", "2026-12-02T00:00:00Z", ""); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id) VALUES(?,?,'leased',?)`, spec.lane, LaneStateLeased, spec.runID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?,?,?,?,?,?,?)`, "run-ordinary-1", "item-spare", "lane-1", "fixture", "running", "2026-12-02T00:00:00Z", ""); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id) VALUES(?,?,'leased',?)`, "lane-1", LaneStateLeased, "run-ordinary-1")
		return err
	})

	if err := l.refreshLanesTrunkGreen(ctx, tip); err != nil {
		t.Fatalf("refreshLanesTrunkGreen: %v", err)
	}

	st, ok, err := trunkgreen.Read(laneDir)
	if err != nil || !ok {
		t.Fatalf("expected trunk-green.json on lane-1, got ok=%v err=%v", ok, err)
	}
	if st.State != trunkgreen.StateBaseProved || st.TargetSHA != base || st.GreenSHA != tip {
		t.Fatalf("unexpected lane-1 trunk-green.json: %+v", st)
	}
	if _, statErr := os.Stat(filepath.Join(l.laneTarget("lane-1"), trunkgreen.FileName)); !os.IsNotExist(statErr) {
		t.Fatalf("trunk-green.json must live outside worktree")
	}

	for _, excluded := range []string{"lane-fixer", "lane-sync", "lane-fork"} {
		if _, ok, _ := trunkgreen.Read(l.laneDirPath(excluded)); ok {
			t.Fatalf("excluded lane %s should not have trunk-green.json", excluded)
		}
	}

	// Fresh item staging resets trunk-green.json.
	if err := trunkgreen.Reset(laneDir); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := trunkgreen.Read(laneDir); ok {
		t.Fatalf("expected Reset to clear trunk-green.json")
	}
}

func TestPreRebaseRepairedTrunkFromTrunkGreenJSON(t *testing.T) {
	ctx := context.Background()
	f, l, steps, c, oldBase, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(f.root, "repair.txt"), "trunk repair\n")
	runGit(t, f.root, "add", "repair.txt")
	runGit(t, f.root, "commit", "-qm", "fix: repair trunk")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	// Advance main one commit past targetSHA so we verify preRebaseRepairedTrunk
	// targets trunk-green.json's target_sha rather than jumping past it.
	writeForkFile(t, filepath.Join(f.root, "later.txt"), "later sibling\n")
	runGit(t, f.root, "add", "later.txt")
	runGit(t, f.root, "commit", "-qm", "feat: later sibling")

	laneDir := l.laneDirPath(c.LaneID)
	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:          trunkgreen.StateGreenAdvanced,
		StagedBaseSHA:  oldBase,
		TargetSHA:      targetSHA,
		GreenSHA:       targetSHA,
		RepairedChecks: []string{"go-test-tillr-drain"},
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify: %v\n%s", err, report.String())
	}
	if !landed {
		t.Fatalf("expected candidate to land:\n%s", report.String())
	}
	if len(steps.gated) != 1 || steps.gated[0].BaseSHA != targetSHA {
		t.Fatalf("expected 1 gate on targetSHA %s, got %+v", shortSHA(targetSHA), steps.gated)
	}
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		raw, err := os.ReadFile(filepath.Join(laneDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(raw)) != targetSHA {
			t.Fatalf("%s = %s, want %s", name, strings.TrimSpace(string(raw)), targetSHA)
		}
	}
}

func TestPreRebaseRepairedTrunkTrunkGreenConflictRoutesUncounted(t *testing.T) {
	ctx := context.Background()
	f, l, steps, c, oldBase, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(c.Worktree, "base.txt"), "candidate edit\n")
	runGit(t, c.Worktree, "commit", "-qam", "candidate edits base")
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk repair edit\n")
	runGit(t, f.root, "commit", "-qam", "fix: conflicting repair")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	laneDir := l.laneDirPath(c.LaneID)
	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:          trunkgreen.StateCheckRepairedOnTip,
		StagedBaseSHA:  oldBase,
		TargetSHA:      targetSHA,
		RepairedChecks: []string{"go-test-tillr-drain"},
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify returned error on conflict: %v\n%s", err, report.String())
	}
	if landed {
		t.Fatal("conflicting candidate landed")
	}
	if len(steps.gated) != 0 {
		t.Fatalf("gate started %d time(s) despite pre-gate conflict: %+v", len(steps.gated), steps.gated)
	}
	var conflicts int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND payload LIKE '%"evidence":"conflict:paths=base.txt,hunks=%'`, RefusalKind, c.RunID).Scan(&conflicts)
	})
	if conflicts == 0 {
		t.Fatalf("no conflict refusal recorded for %s:\n%s", c.RunID, report.String())
	}
}

func TestPreRebaseRepairedTrunkTrunkGreenSupersessionSettlesAlreadyOnTrunk(t *testing.T) {
	ctx := context.Background()
	f, l, steps, c, oldBase, report := ordinaryCandidateFixture(t)

	// Commit the exact same feature.txt change onto trunk so rebasing drops all commits.
	writeForkFile(t, filepath.Join(f.root, "feature.txt"), "candidate change\n")
	runGit(t, f.root, "add", "feature.txt")
	runGit(t, f.root, "commit", "-qm", "feat: candidate change already landed")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	laneDir := l.laneDirPath(c.LaneID)
	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:         trunkgreen.StateGreenAdvanced,
		StagedBaseSHA: oldBase,
		TargetSHA:     targetSHA,
		GreenSHA:      targetSHA,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	var result LoopResult
	_, landed, err := l.Verify(ctx, c, &result, nil)
	if err != nil {
		t.Fatalf("Verify: %v\n%s", err, report.String())
	}
	if landed {
		t.Fatalf("expected supersession settlement, not landed:\n%s", report.String())
	}
	if len(steps.gated) != 0 {
		t.Fatalf("expected 0 gate calls on superseded candidate, got %d", len(steps.gated))
	}
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id=?`, c.ItemID).Scan(&state)
	})
	if state != StateResolvedElsewhere {
		t.Fatalf("item state = %q, want %q\n%s", state, StateResolvedElsewhere, report.String())
	}
}

func TestStageDispatchesBetweenNodeRebaseTrunkGreen(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)

	wf := &Workflow{
		Name: "two-piece", Version: 1,
		Stages: []WorkflowStage{
			{ID: "piece1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece1.txt"}}},
			{ID: "piece2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
		},
	}
	laneDir := l.laneDirPath(c.LaneID)
	target := l.laneTarget(c.LaneID)

	// Node 0 commits piece1.txt on oldBase.
	writeForkFile(t, filepath.Join(target, "piece1.txt"), "piece 1\n")
	runGit(t, target, "add", "piece1.txt")
	runGit(t, target, "commit", "-qm", "feat: piece 1")
	p1Head := runGit(t, target, "rev-parse", "HEAD")

	// Trunk advances with a non-conflicting commit and trunk-green.json records green-advanced.
	writeForkFile(t, filepath.Join(f.root, "trunk.txt"), "trunk\n")
	runGit(t, f.root, "add", "trunk.txt")
	runGit(t, f.root, "commit", "-qm", "fix: trunk repair")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:         trunkgreen.StateGreenAdvanced,
		StagedBaseSHA: oldBase,
		TargetSHA:     targetSHA,
		GreenSHA:      targetSHA,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	// Stage sequential node 1 (piece2) on the primary item worktree.
	d := Decision{
		Action:         ActionDispatch,
		ItemID:         c.ItemID,
		LaneID:         c.LaneID,
		Workflow:       wf,
		NodeIndex:      1,
		NodeBaseSHA:    p1Head,
		NodeStartRunID: c.RunID,
		Attempt:        1,
		RunRequest: &run.Request{
			RunID:      c.RunID,
			ItemID:     c.ItemID,
			LaneID:     c.LaneID,
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
			Command:    []string{"true"},
		},
	}
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		Store:    l.cfg.Store,
		LaneRoot: l.cfg.LaneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}

	staged, err := l.stageDispatches(ctx, []Decision{d}, targetSHA, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v\n%s", err, report.String())
	}
	if len(staged) != 1 {
		t.Fatalf("staged = %d, want 1\n%s", len(staged), report.String())
	}
	newHead := runGit(t, target, "rev-parse", "HEAD")
	if staged[0].NodeBaseSHA != newHead || newHead == p1Head || newHead == targetSHA {
		t.Fatalf("staged NodeBaseSHA = %s (HEAD=%s), want rebased C1' distinct from %s and %s", staged[0].NodeBaseSHA, newHead, p1Head, targetSHA)
	}
	if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != targetSHA {
		t.Fatalf("ItemBaseSHAFile = %s, want %s", got, targetSHA)
	}
	if got := l.laneFile(c.LaneID, BaseSHAFile); got != newHead {
		t.Fatalf("BaseSHAFile = %s, want %s", got, newHead)
	}
	briefRaw, err := os.ReadFile(filepath.Join(laneDir, BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	brief := string(briefRaw)
	if !strings.Contains(brief, "- **Base sha:** "+newHead) {
		t.Fatalf("brief missing updated Base sha %s:\n%s", newHead, brief)
	}
	if !strings.Contains(brief, "Base advanced:") {
		t.Fatalf("brief missing Base advanced note:\n%s", brief)
	}
}

func TestStagePrepareConflictAnsweredPlannerRetriesOnTrunkOnce(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)

	wf := &Workflow{
		Name: "two-piece", Version: 1,
		Stages: []WorkflowStage{
			{ID: "piece1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"base.txt"}}},
			{ID: "piece2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
		},
	}
	laneDir := l.laneDirPath(c.LaneID)
	target := l.laneTarget(c.LaneID)

	// Node 0 modifies base.txt conflictingly with trunk.
	writeForkFile(t, filepath.Join(target, "base.txt"), "node 0 edit\n")
	runGit(t, target, "add", "base.txt")
	runGit(t, target, "commit", "-qm", "feat: conflicting node 0")
	p1Head := runGit(t, target, "rev-parse", "HEAD")

	// Ensure RunDir(c.RunID) has session_id and item_base_sha + dispatchStartedKind for conflictFix.
	runDir := RunDir(f.root, c.RunID)
	writeForkFile(t, filepath.Join(runDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), oldBase+"\n")
	writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")

	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk conflicting edit\n")
	runGit(t, f.root, "add", "base.txt")
	runGit(t, f.root, "commit", "-qm", "fix: trunk edit")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:          trunkgreen.StateCheckRepairedOnTip,
		StagedBaseSHA:  oldBase,
		TargetSHA:      targetSHA,
		RepairedChecks: []string{"go-test-tillr-drain"},
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	d := Decision{
		Action:         ActionDispatch,
		Reason:         ReasonConflictAnswered,
		ItemID:         c.ItemID,
		LaneID:         c.LaneID,
		ConflictID:     "conflict-" + c.ItemID,
		Workflow:       wf,
		NodeIndex:      1,
		NodeBaseSHA:    p1Head,
		NodeStartRunID: c.RunID,
		Attempt:        1,
		RunRequest: &run.Request{
			RunID:      "run-" + c.ItemID + "-a1-n2",
			ItemID:     c.ItemID,
			LaneID:     c.LaneID,
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
			Command:    []string{"true"},
		},
	}

	// Reproduce a claimed conflict-answered dispatch: answered, closed by the
	// drain.started claim, then a stage_prepare rebase conflict. Two earlier
	// verdicts make a false epoch reset visible in the mechanic reading.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().UTC()
		conflict := item.Conflict{
			ConflictID: "conflict-" + c.ItemID, ItemID: c.ItemID, RunID: c.RunID,
			Status: "answered", WaitingOn: "build", ObjectorHeadSHA: p1Head,
			LastTakeInSHA: oldBase, AnswerHead: targetSHA, DesignBranchHeadSHA: p1Head,
			Text: "resolve the trunk conflict",
		}
		if err := item.RecordConflict(tx, conflict, at); err != nil {
			return err
		}
		for _, runID := range []string{"prior-1", "prior-2"} {
			if err := appendEffect(tx, RefusalKind, runID, refusalPayload{Step: RefusalGate, ItemID: c.ItemID, Detail: "prior verdict"}, at); err != nil {
				return err
			}
		}
		conflict.Status = "closed"
		if err := item.RecordConflict(tx, conflict, at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d}, at)
	})

	staged, err := l.stageDispatches(ctx, []Decision{d}, targetSHA, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches conflict: %v\n%s", err, report.String())
	}
	if len(staged) != 0 {
		t.Fatalf("expected 0 staged decisions on conflict, got %d", len(staged))
	}
	// Rebase must be cleanly aborted (no rebase-merge).
	rebaseMergePath := runGit(t, target, "rev-parse", "--git-path", "rebase-merge")
	if !filepath.IsAbs(rebaseMergePath) {
		rebaseMergePath = filepath.Join(target, rebaseMergePath)
	}
	if _, statErr := os.Stat(rebaseMergePath); !os.IsNotExist(statErr) {
		t.Fatalf("expected no rebase-merge dir after abort at %s (err=%v)", rebaseMergePath, statErr)
	}
	var conflicts int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND payload LIKE '%"evidence":"conflict:paths=base.txt,hunks=%'`, RefusalKind, c.RunID).Scan(&conflicts)
	})
	if conflicts == 0 {
		t.Fatalf("no conflict refusal recorded for %s:\n%s", c.RunID, report.String())
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		// D-SCH2: the refused answer goes back to the queue without its spent head, so the
		// next build starts from trunk. It does not stay closed with the head.
		if got := conflicts[c.ItemID]; got.Status != "answered" || got.WaitingOn != "build" || got.ObjectorHeadSHA != "" || got.LastTakeInSHA != "" {
			t.Fatalf("stage conflict did not return the answer without its spent head: %+v", got)
		}
		return nil
	})
	if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != targetSHA {
		t.Fatalf("conflict return left ItemBaseSHAFile at %s, want %s", got, targetSHA)
	}
	if got := l.laneFile(c.LaneID, BaseSHAFile); got != targetSHA {
		t.Fatalf("conflict return left BaseSHAFile at %s, want %s", got, targetSHA)
	}

	// The planner still carries the answered conflict record after stage_prepare
	// preserves the old candidate and resets the lane. Its next dispatch must be a
	// new conflict return on trunk, not another restoration of p1Head.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().UTC()
		if err := applyTerminal(tx, run.Record{
			RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit,
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, c.RunID, struct{}{}, at); err != nil {
			return err
		}
		// Simulate a pre-fix store that already contains the stale closed->answered
		// rollback. Planner and mechanic recovery must still converge.
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-" + c.ItemID, ItemID: c.ItemID, RunID: c.RunID,
			Status: "answered", WaitingOn: "build", ObjectorHeadSHA: p1Head,
			LastTakeInSHA: oldBase, AnswerHead: targetSHA, DesignBranchHeadSHA: p1Head,
			Text: "resolve the trunk conflict",
		}, l.cfg.Now().UTC())
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		readings, err := mechanic.Compute(r, c.ItemID, settings.DefaultMechanicSettings(), mechanic.Trunk{})
		if err != nil {
			return err
		}
		if readings.NonConvergingRefusals.Reading != 3 {
			t.Fatalf("legacy reopened conflict reset the mechanic epoch: readings=%+v", readings)
		}
		return nil
	})
	runGit(t, f.root, "worktree", "remove", "--force", target)
	l.cfg.Stage = &LaneStager{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Template: filepath.Join(f.root, "brief-template.md"),
	}
	writeCollectFile(t, filepath.Join(f.root, "brief-template.md"), "# {{ITEM_ID}}\n{{TASK}}\n")
	returnedPlan := decisionFor(t, l, c.ItemID)
	if returnedPlan.decision.Action != ActionDispatch || returnedPlan.decision.Reason != ReasonConflictAnswered || returnedPlan.decision.Returned == nil || returnedPlan.decision.Returned.Cause != RefusalConflict {
		t.Fatalf("next planner pass = %+v, want dispatch %s carrying the conflict refusal", returnedPlan.decision, ReasonConflictAnswered)
	}
	if returnedPlan.decision.NodeBaseSHA != "" {
		t.Fatalf("next planner pass NodeBaseSHA = %s, want current trunk (empty) instead of conflicted %s", returnedPlan.decision.NodeBaseSHA, p1Head)
	}
	ok, returnedWork, err := l.applyPlan(ctx, returnedPlan, targetSHA, l.cfg.Now())
	if err != nil || !ok || returnedWork == nil {
		t.Fatalf("apply next planner pass: ok=%v work=%+v err=%v", ok, returnedWork, err)
	}
	staged, err = l.stageDispatches(ctx, []Decision{returnedWork.Decision}, targetSHA, &LoopResult{})
	if err != nil {
		t.Fatalf("stage returned producer: %v\n%s", err, report.String())
	}
	if len(staged) != 1 {
		t.Fatalf("returned producer staged %d decisions, want 1\n%s", len(staged), report.String())
	}
	if staged[0].NodeBaseSHA != targetSHA {
		t.Fatalf("staged NodeBaseSHA = %s, want latest trunk %s", staged[0].NodeBaseSHA, targetSHA)
	}
	if got := runGit(t, target, "rev-parse", "HEAD"); got != targetSHA {
		t.Fatalf("returned producer HEAD = %s, want latest trunk %s", got, targetSHA)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var after int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND payload LIKE '%"evidence":"conflict:paths=base.txt,hunks=%'`, RefusalKind, c.RunID).Scan(&after); err != nil {
			return err
		}
		if after != conflicts {
			t.Fatalf("returned producer retried the same between-node conflict: refusals %d -> %d", conflicts, after)
		}
		return nil
	})
}

// TestSpentHeadPlannedBeforeRefusalClaimsFromTrunk pins D-SCH2 for the claim: a dispatch
// planned on the answer's stored head, before staging refused that head, builds from current
// trunk when it is claimed. The refusal leaves the answer answered with no head, and the
// preserved candidate ref keeps pointing at the refused commit.
func TestSpentHeadPlannedBeforeRefusalClaimsFromTrunk(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, _ := ordinaryCandidateFixture(t)

	wf := &Workflow{
		Name: "two-piece", Version: 1,
		Stages: []WorkflowStage{
			{ID: "piece1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"base.txt"}}},
			{ID: "piece2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
		},
	}
	laneDir := l.laneDirPath(c.LaneID)
	target := l.laneTarget(c.LaneID)

	writeForkFile(t, filepath.Join(target, "base.txt"), "node 0 edit\n")
	runGit(t, target, "add", "base.txt")
	runGit(t, target, "commit", "-qm", "feat: conflicting node 0")
	p1Head := runGit(t, target, "rev-parse", "HEAD")

	runDir := RunDir(f.root, c.RunID)
	writeForkFile(t, filepath.Join(runDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), oldBase+"\n")
	writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")

	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk conflicting edit\n")
	runGit(t, f.root, "add", "base.txt")
	runGit(t, f.root, "commit", "-qm", "fix: trunk edit")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:          trunkgreen.StateCheckRepairedOnTip,
		StagedBaseSHA:  oldBase,
		TargetSHA:      targetSHA,
		RepairedChecks: []string{"go-test-tillr-drain"},
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	d := Decision{
		Action:         ActionDispatch,
		Reason:         ReasonConflictAnswered,
		ItemID:         c.ItemID,
		LaneID:         c.LaneID,
		ConflictID:     "conflict-" + c.ItemID,
		Workflow:       wf,
		NodeIndex:      1,
		NodeBaseSHA:    p1Head,
		NodeStartRunID: c.RunID,
		Attempt:        1,
		RunRequest: &run.Request{
			RunID:      "run-" + c.ItemID + "-a1-n2",
			ItemID:     c.ItemID,
			LaneID:     c.LaneID,
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
			Command:    []string{"true"},
		},
	}
	answered := item.Conflict{
		ConflictID: "conflict-" + c.ItemID, ItemID: c.ItemID, RunID: c.RunID,
		Status: "answered", WaitingOn: "build", ObjectorHeadSHA: p1Head,
		LastTakeInSHA: oldBase, AnswerHead: targetSHA, DesignBranchHeadSHA: p1Head,
		Text: "resolve the trunk conflict",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().UTC()
		if err := item.RecordConflict(tx, answered, at); err != nil {
			return err
		}
		closed := answered
		closed.Status = "closed"
		if err := item.RecordConflict(tx, closed, at); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d}, at)
	})

	// The stored head is refused after the answer was recorded, so it is spent (D-SCH1). The
	// refusal is written directly so the lane stays as planned.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, RefusalKind, c.RunID, refusalPayload{
			Step: RefusalConflict, ItemID: c.ItemID, LaneID: c.LaneID,
			RebaseNodeBaseSHA: p1Head, RebaseTrunkSHA: targetSHA,
			ConflictPaths: []string{"base.txt"},
		}, l.cfg.Now().UTC())
	})
	// A dispatch planned before that refusal still names the spent head. The claim checks
	// the stored events and moves it onto trunk; a head that was never refused stays.
	planned := d
	fixtureRead(t, f, func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		if err := buildFromTrunkIfSpent(r, &planned, conflicts[c.ItemID]); err != nil {
			return err
		}
		if planned.NodeBaseSHA != "" || !planned.ConflictAnswerOnTrunk {
			t.Fatalf("claim left the spent head %s as base: NodeBaseSHA=%q ConflictAnswerOnTrunk=%v", p1Head, planned.NodeBaseSHA, planned.ConflictAnswerOnTrunk)
		}
		return nil
	})
	keep := d
	keep.NodeBaseSHA = oldBase
	fixtureRead(t, f, func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		if err := buildFromTrunkIfSpent(r, &keep, conflicts[c.ItemID]); err != nil {
			return err
		}
		if keep.NodeBaseSHA != oldBase || keep.ConflictAnswerOnTrunk {
			t.Fatalf("an unrefused base was moved: NodeBaseSHA=%q ConflictAnswerOnTrunk=%v", keep.NodeBaseSHA, keep.ConflictAnswerOnTrunk)
		}
		return nil
	})
}

func TestRepeatedPreGateRebaseConflictPairHoldsSettleFailed(t *testing.T) {
	ctx := context.Background()
	f, l, _, candidate, _, _ := ordinaryCandidateFixture(t)
	landed := LandOutcome{
		Result:          LandSquashConflict,
		ConflictPaths:   []string{"CONFLICT (content): Merge conflict in shared.txt"},
		RebaseTargetSHA: runGit(t, f.root, "rev-parse", TrunkRef),
	}

	if err := l.recordConflict(ctx, candidate, landed, "", "rebase conflict", false); err != nil {
		t.Fatal(err)
	}
	if _, held := faultOf(t, f, candidate.ItemID); held {
		t.Fatal("first pre-gate rebase conflict raised a fault")
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var payload refusalPayload
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, candidate.RunID).Scan(&raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return err
		}
		if payload.RebaseNodeBaseSHA != candidate.HeadSHA || payload.RebaseTrunkSHA != landed.RebaseTargetSHA {
			t.Fatalf("recorded pair = (%s, %s), want (%s, %s)", payload.RebaseNodeBaseSHA, payload.RebaseTrunkSHA, candidate.HeadSHA, landed.RebaseTargetSHA)
		}
		return nil
	})

	if _, _, err := l.routeConflict(ctx, candidate, landed, &LoopResult{}, &PassTiming{}, nil); err != nil {
		t.Fatal(err)
	}
	fault, held := faultOf(t, f, candidate.ItemID)
	if !held || fault.Reason != ReasonSettleFailed {
		t.Fatalf("repeated pair fault = %+v, held=%v, want %s", fault, held, ReasonSettleFailed)
	}
	for _, want := range []string{candidate.HeadSHA, landed.RebaseTargetSHA, candidate.RunID} {
		if !strings.Contains(fault.Detail, want) {
			t.Fatalf("fault detail %q does not name %q", fault.Detail, want)
		}
	}
	if got := runGit(t, f.root, "rev-parse", pinRef(candidate.RunID)); got != candidate.HeadSHA {
		t.Fatalf("conflict pin = %s, want %s", got, candidate.HeadSHA)
	}
	if d := decisionFor(t, l, candidate.ItemID).decision; d.Action != ActionHold || d.Reason != ReasonSettleFailed {
		t.Fatalf("plan after repeated pre-gate pair = %+v, want hold/%s", d, ReasonSettleFailed)
	}
}

func TestRepeatedBetweenNodeRebaseConflictPairHoldsAndRetiresSuccessor(t *testing.T) {
	ctx := context.Background()
	f, l, _, candidate, _, _ := ordinaryCandidateFixture(t)
	landed := LandOutcome{
		Result:          LandSquashConflict,
		ConflictPaths:   []string{"CONFLICT (content): Merge conflict in shared.txt"},
		RebaseTargetSHA: runGit(t, f.root, "rev-parse", TrunkRef),
	}
	if err := l.recordConflict(ctx, candidate, landed, "", "rebase conflict", false); err != nil {
		t.Fatal(err)
	}
	if _, held := faultOf(t, f, candidate.ItemID); held {
		t.Fatal("first between-node rebase conflict raised a fault")
	}

	successorRun := "run-ordinary-successor"
	successor := Decision{
		Action: ActionDispatch, Reason: "workflow-next-node", ItemID: candidate.ItemID, LaneID: candidate.LaneID,
		NodeIndex: 1, NodeStartRunID: candidate.RunID,
		RunRequest: &run.Request{RunID: successorRun, ItemID: candidate.ItemID, LaneID: candidate.LaneID, Backend: "fixture"},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now()
		if err := appendEffect(tx, dispatchStartedKind, successorRun, pendingWork{Decision: successor}, at); err != nil {
			return err
		}
		_, err := run.LeaseLane(tx, candidate.LaneID, successorRun, nil, at)
		return err
	})

	if _, _, err := l.routeConflict(ctx, candidate, landed, &LoopResult{}, &PassTiming{}, &successor); err != nil {
		t.Fatal(err)
	}
	fault, held := faultOf(t, f, candidate.ItemID)
	if !held || fault.Reason != ReasonStageFailed || fault.RunID != successorRun {
		t.Fatalf("repeated pair fault = %+v, held=%v, want stage-failed for %s", fault, held, successorRun)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		_, retired, err := unlaunchedClaimDisposition(r, successorRun)
		if err == nil && !retired {
			t.Fatal("repeated pair did not retire the replayed successor")
		}
		return err
	})
	if state, runID, _ := laneRow(t, f, candidate.LaneID); state != run.LaneStateIdle || runID != "" {
		t.Fatalf("lane after repeated pair = %s/%s, want idle", state, runID)
	}
	if d := decisionFor(t, l, candidate.ItemID).decision; d.Action != ActionHold || d.Reason != ReasonStageFailed {
		t.Fatalf("plan after repeated between-node pair = %+v, want hold/%s", d, ReasonStageFailed)
	}
}

func TestConflictRefusalRecordsNewRebaseTargetForSameRun(t *testing.T) {
	f, l := passFixture(t, "pair-target-item")
	ctx := context.Background()
	runID := "run-pair-target-item"
	basePayload := refusalPayload{Step: RefusalConflict, ItemID: "pair-target-item", RebaseNodeBaseSHA: "head-1", RebaseTrunkSHA: "tip-1"}
	if err := l.writeConflictRefusal(ctx, runID, basePayload, nil, l.cfg.Now(), func(*store.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	movedPayload := basePayload
	movedPayload.RebaseTrunkSHA = "tip-2"
	if err := l.writeConflictRefusal(ctx, runID, movedPayload, nil, l.cfg.Now().Add(time.Second), func(*store.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, itemFaultClearedKind, "item", "pair-target-item", ItemFault{ItemID: "pair-target-item", Reason: ReasonSettleFailed}, l.cfg.Now().Add(2*time.Second))
	})
	if err := l.writeConflictRefusal(ctx, runID, movedPayload, nil, l.cfg.Now().Add(3*time.Second), func(*store.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_type='run' AND object_id=?`, RefusalKind, runID).Scan(&count); err != nil {
			return err
		}
		if count != 3 {
			t.Fatalf("refusal count = %d, want one event per rebase pair and retry cycle", count)
		}
		var trunkSHA string
		if err := r.QueryRow(`SELECT json_extract(payload,'$.rebase_trunk_sha') FROM events WHERE kind=? AND object_type='run' AND object_id=? ORDER BY seq DESC LIMIT 1`, RefusalKind, runID).Scan(&trunkSHA); err != nil {
			return err
		}
		if trunkSHA != "tip-2" {
			t.Fatalf("latest rebase target = %q, want tip-2", trunkSHA)
		}
		return nil
	})
}

func TestRebaseConflictPairSeenInCycleControls(t *testing.T) {
	for _, tc := range []struct {
		name        string
		payload     refusalPayload
		nodeBaseSHA string
		trunkSHA    string
		clear       bool
		retry       bool
		regate      bool
		wantSeen    bool
	}{
		{"identical pair", refusalPayload{RebaseNodeBaseSHA: "head-1", RebaseTrunkSHA: "tip-1"}, "head-1", "tip-1", false, false, false, true},
		{"moved head", refusalPayload{RebaseNodeBaseSHA: "head-1", RebaseTrunkSHA: "tip-1"}, "head-2", "tip-1", false, false, false, false},
		{"moved trunk", refusalPayload{RebaseNodeBaseSHA: "head-1", RebaseTrunkSHA: "tip-1"}, "head-1", "tip-2", false, false, false, false},
		{"legacy refusal", refusalPayload{HeadSHA: "head-1", TrunkBefore: "tip-1"}, "head-1", "tip-1", false, false, false, false},
		{"after fault clearance", refusalPayload{RebaseNodeBaseSHA: "head-1", RebaseTrunkSHA: "tip-1"}, "head-1", "tip-1", true, false, false, false},
		{"after explicit retry", refusalPayload{RebaseNodeBaseSHA: "head-1", RebaseTrunkSHA: "tip-1"}, "head-1", "tip-1", false, true, false, false},
		{"after candidate regate", refusalPayload{RebaseNodeBaseSHA: "head-1", RebaseTrunkSHA: "tip-1"}, "head-1", "tip-1", false, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "pair-item")
			runID := "run-pair-item"
			payload := tc.payload
			payload.ItemID, payload.Step = "pair-item", RefusalConflict
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := appendEffect(tx, RefusalKind, runID, payload, l.cfg.Now()); err != nil {
					return err
				}
				if tc.clear {
					if err := appendEffectOn(tx, itemFaultClearedKind, "item", "pair-item", ItemFault{ItemID: "pair-item", Reason: ReasonSettleFailed}, l.cfg.Now().Add(time.Second)); err != nil {
						return err
					}
				}
				if tc.retry {
					if _, err := tx.Exec(`INSERT INTO retries(retry_id,item_id,supersedes_run_id,requested_by,reason,requested_at) VALUES(?,?,?,?,?,?)`,
						"retry-pair-item", "pair-item", runID, "operator", "fresh attempt", l.cfg.Now().UnixMilli()); err != nil {
						return err
					}
				}
				if tc.regate {
					if err := appendEffect(tx, CandidateRegateKind, runID, map[string]string{"reason": "test"}, l.cfg.Now().Add(time.Second)); err != nil {
						return err
					}
				}
				return nil
			})
			_, seen, err := l.rebaseConflictPairSeenInCycle(context.Background(), "pair-item", tc.nodeBaseSHA, tc.trunkSHA)
			if err != nil {
				t.Fatal(err)
			}
			if seen != tc.wantSeen {
				t.Fatalf("seen = %v, want %v", seen, tc.wantSeen)
			}
		})
	}
}

func TestBetweenNodeConflictRetiresSuccessorBeforeCollectionAndRedispatch(t *testing.T) {
	ctx := context.Background()
	const itemID = "item-custom-flows-live-e2e-bench-cfb0"
	const priorRun = "run-" + itemID + "-a23-n1"
	const successorRun = "run-" + itemID + "-a23-n2"
	const returnedRun = "run-" + itemID + "-a30-n1"
	f, l := passFixture(t, itemID)
	l.cfg.ItemWorktrees = true
	l.currentPolicy().Seats = map[string]string{"build": "fixture"}
	var report strings.Builder
	l.cfg.Report = &report
	l.cfg.Stage = &LaneStager{
		Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}
	wfJSON := `{"name":"two-piece","version":1,"stages":[
		{"id":"piece1","kind":"agent","seat":"build","access":"write"},
		{"id":"piece2","kind":"agent","seat":"build","access":"write"}],
		"edges":[{"from_node":"piece1","to_node":"piece2"}]}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/two-piece@v1.json"), wfJSON)
	runGit(t, f.root, "add", "config/tillr/workflows/two-piece@v1.json")
	runGit(t, f.root, "commit", "-qm", "two-piece workflow")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	var wf Workflow
	if err := json.Unmarshal([]byte(wfJSON), &wf); err != nil {
		t.Fatal(err)
	}
	if err := l.cfg.Stage.Stage(ctx, StageSpec{
		ItemID: itemID, LaneID: itemID, RunID: priorRun, BaseSHA: base, WorkingDir: WorktreeDir,
	}); err != nil {
		t.Fatal(err)
	}
	laneDir := l.laneDirPath(itemID)
	worktree := l.laneTarget(itemID)
	writeForkFile(t, filepath.Join(worktree, "base.txt"), "candidate piece\n")
	runGit(t, worktree, "add", "base.txt")
	runGit(t, worktree, "commit", "-qm", "first piece")
	conflicting := runGit(t, worktree, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", itemPinRef(itemID), conflicting)
	runGit(t, f.root, "worktree", "remove", "--force", worktree)
	writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk piece\n")
	runGit(t, f.root, "add", "base.txt")
	runGit(t, f.root, "commit", "-qm", "trunk moved")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State: trunkgreen.StateCheckRepairedOnTip, StagedBaseSHA: base, TargetSHA: tip,
		UpdatedAt: l.cfg.Now().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("recording rebase target: wrote=%v, err=%v", wrote, err)
	}

	node := Decision{Action: ActionDispatch, Reason: "workflow-next-node", ItemID: itemID, LaneID: itemID,
		Attempt: 23, Workflow: &wf, NodeIndex: 1, NodeStartRunID: priorRun, NodeBaseSHA: conflicting,
		RunRequest: &run.Request{RunID: successorRun, ItemID: itemID, LaneID: itemID, Backend: "fixture", WorkingDir: WorktreeDir},
	}
	claimSuccessor := func(tx *store.Tx, parentRun string) error {
		at := l.cfg.Now()
		if err := appendEffect(tx, nodeAdvancedKind, successorRun, pendingWork{Decision: node, BaseSHA: base, Ready: true, ParentRunID: parentRun}, at); err != nil {
			return err
		}
		if err := appendEffect(tx, dispatchStartedKind, successorRun, pendingWork{Decision: node, BaseSHA: base, Ready: true}, at); err != nil {
			return err
		}
		_, err := run.LeaseLane(tx, itemID, successorRun, nil, at)
		return err
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now()
		if _, err := tx.Exec(`UPDATE items SET workflow='two-piece@v1' WHERE item_id=?`, itemID); err != nil {
			return err
		}
		// A previously completed run (not the latest ending) owns attempt 29.
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,'fixture','exited',1,2,1)`, "run-"+itemID+"-a29-n1", itemID, itemID); err != nil {
			return err
		}
		producer := node
		producer.NodeIndex, producer.NodeStartRunID, producer.NodeBaseSHA = 0, "", base
		producer.RunRequest = &run.Request{RunID: priorRun, ItemID: itemID, LaneID: itemID, Backend: "fixture"}
		if err := appendEffect(tx, dispatchStartedKind, priorRun, pendingWork{Decision: producer, BaseSHA: base}, at); err != nil {
			return err
		}
		ts := at.Format(time.RFC3339)
		if err := applyTerminal(tx, run.Record{RunID: priorRun, ItemID: itemID, LaneID: itemID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: ts, FinishedAt: ts, EndCause: run.EndNormalExit}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,23,'piece1',?,'passed'),(?,23,'piece2',?,'running')`, itemID, priorRun, itemID, successorRun); err != nil {
			return err
		}
		return claimSuccessor(tx, priorRun)
	})

	if staged, cancelled, err := l.stageAssignedRun(ctx, node, tip, l.cfg.Now(), &LoopResult{}); err != nil || staged != nil || !cancelled {
		t.Fatalf("stage conflicting successor: staged=%+v cancelled=%v err=%v\n%s", staged, cancelled, err, report.String())
	}
	for _, line := range []string{"restored missing worktree for " + itemID + " at " + shortSHA(conflicting), "git rebase -q --autostash", "returned it to its producer"} {
		if !strings.Contains(report.String(), line) {
			t.Fatalf("missing production trace %q:\n%s", line, report.String())
		}
	}
	if got := runGit(t, f.root, "rev-parse", pinRef(priorRun)); got != conflicting {
		t.Fatalf("conflict evidence pin = %s, want %s", got, conflicting)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		works, _, err := readPendingHistory(r)
		if err == nil && (works[itemID] == nil || !works[itemID].Done) {
			t.Fatalf("conflicted successor was put back in pending work: %+v", works[itemID])
		}
		return err
	})

	// Even if a different successor already caused a refusal for this run, the
	// deduplicated refusal must still retract this new claim before cancellation.
	fixtureWrite(t, f, func(tx *store.Tx) error { return claimSuccessor(tx, priorRun) })
	if err := l.recordConflict(ctx, Candidate{RunID: priorRun, ItemID: itemID, LaneID: itemID, HeadSHA: conflicting},
		LandOutcome{ConflictPaths: []string{"base.txt"}}, "", "same candidate", false, &node); err != nil {
		t.Fatal(err)
	}
	if err := l.cancelStaging(ctx, node); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		_, retired, err := unlaunchedClaimDisposition(r, successorRun)
		if err == nil && !retired {
			t.Fatal("deduplicating the refusal left the successor's claim restorable")
		}
		return err
	})

	// Exercise applyPlanRecorded's real collection interlock. The decline cannot
	// start a run or make its scratch proof of a finished attempt.
	declinedPlan := mustPlanItem(t, l, itemID)
	if got := declinedPlan.decision.RunRequest.RunID; got != returnedRun {
		t.Fatalf("attempt to decline = %s, want %s", got, returnedRun)
	}
	unlock, locked, err := lanelock.TryCollect(f.laneRoot, itemID)
	if err != nil || !locked {
		t.Fatalf("hold collection stripe: acquired=%v err=%v", locked, err)
	}
	generation, observed := "", tip
	ok, claim, err := l.applyPlanTrunk(ctx, declinedPlan, &observed, l.cfg.Now(), &generation)
	unlock()
	if err != nil || ok || claim != nil {
		t.Fatalf("collection interlock: ok=%v claim=%+v err=%v", ok, claim, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var reason string
		if err := r.QueryRow(`SELECT json_extract(payload,'$.reason') FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.run_id')=?`, dispatchDeclinedKind, itemID, returnedRun).Scan(&reason); err != nil {
			return err
		}
		if reason != "lane collection in progress" {
			t.Fatalf("decline for %s = %q", returnedRun, reason)
		}
		return nil
	})

	// Before the next planning read, the background GC sees an idle returned lane
	// under pressure next to terminal defect worktrees.
	_, closed, _, _, _ := stageFixtureItemDir(t, f, "defect-3c2697c97dc4", "run-defect-3c2697c97dc4-a1-n1")
	_, resolved, _, _, _ := stageFixtureItemDir(t, f, "defect-00b9f5b6b872", "run-defect-00b9f5b6b872-a1-n1")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=CASE item_id WHEN 'defect-3c2697c97dc4' THEN 'closed' ELSE 'resolved-elsewhere' END WHERE item_id IN ('defect-3c2697c97dc4','defect-00b9f5b6b872')`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE node_runs SET outcome='running' WHERE item_id IN ('defect-3c2697c97dc4','defect-00b9f5b6b872')`)
		return err
	})
	returnedScratch := filepath.Join(laneDir, "scratch", returnedRun, "stage-output.txt")
	writeCollectFile(t, returnedScratch, strings.Repeat("a", 5400))
	l.cfg.WorktreeDiskBudgetOverride = 1
	l.runWorktreeCollection(ctx)
	for _, gone := range []string{closed, resolved} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("terminal worktree %s remained: %v", gone, err)
		}
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("returned worktree was collected: %v\n%s", err, report.String())
	}

	if _, err := os.Stat(returnedScratch); err != nil {
		t.Fatalf("scratch for the unlaunched return was collected: %v\n%s", err, report.String())
	}

	// A drain upgraded mid-livelock can still have the pre-fix cancellation's
	// replayed node-advanced event. Even cold, that claim must not restore the pin.
	runGit(t, f.root, "worktree", "remove", "--force", worktree)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// An intervening read-only node can own the handoff without owning its
		// checkout. The recorded input SHA, not the handoff's run ID, was refused.
		node.NodeStartRunID = ""
		return claimSuccessor(tx, "run-"+itemID+"-a23-reader")
	})
	if staged, cancelled, err := l.stageAssignedRun(ctx, node, tip, l.cfg.Now(), &LoopResult{}); err != nil || staged != nil || !cancelled {
		t.Fatalf("stage pre-fix replay: staged=%+v cancelled=%v err=%v\n%s", staged, cancelled, err, report.String())
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Fatalf("pre-fix replay restored the refused checkout: %v", err)
	}
	// Latest trunk differs from the proved base. A conflict return must not
	// be offered on green or carry the predecessor's NodeBaseSHA into staging.
	l.gatePolicy.LaneBase = "green"
	runGit(t, f.root, "update-ref", "refs/tillr/green", base)
	plan := mustPlanItem(t, l, itemID)
	if plan.start == nil || plan.start.base != tip {
		t.Fatalf("return did not get a new trunk-tip start: %+v", plan.start)
	}
	d := plan.decision
	if d.RunRequest.RunID != returnedRun || d.NodeIndex != 0 || d.Returned == nil || d.Returned.RunID != priorRun || d.Returned.Cause != RefusalConflict {
		t.Fatalf("next plan did not return to the producer: %+v", d)
	}
	ok, claim, err = l.applyPlanTrunk(ctx, plan, &tip, l.cfg.Now(), &generation)
	if err != nil || !ok || claim == nil {
		t.Fatalf("claim returned producer: ok=%v err=%v\n%s", ok, err, report.String())
	}
	if claim.BaseSHA != tip || claim.Decision.NodeBaseSHA != tip {
		t.Fatalf("return claimed from stale base: base=%q node=%q want=%q", claim.BaseSHA, claim.Decision.NodeBaseSHA, tip)
	}
	staged, cancelled, err := l.stageAssignedRun(ctx, claim.Decision, claim.BaseSHA, l.cfg.Now(), &LoopResult{})
	if err != nil || staged == nil || cancelled {
		t.Fatalf("stage returned producer: staged=%+v cancelled=%v err=%v\n%s", staged, cancelled, err, report.String())
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("returned producer HEAD = %s, want %s", got, tip)
	}
	if strings.Count(report.String(), "lane collection in progress") != 1 || strings.Count(report.String(), "before between-node rebase") != 1 {
		t.Fatalf("production trace repeated or blocked dispatch:\n%s", report.String())
	}
}

func TestStageDispatchesSkipsMidFanOutUntilJoinFinishes(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, _ := ordinaryCandidateFixture(t)

	wf := &Workflow{
		Name: "fanout", Version: 1,
		Stages: []WorkflowStage{
			{ID: "p1", Kind: "agent", Seat: "build", Access: "write"},
			{ID: "join", Kind: "join", Access: "write"},
		},
	}
	laneDir := l.laneDirPath(c.LaneID)
	writeForkFile(t, filepath.Join(f.root, "trunk.txt"), "trunk\n")
	runGit(t, f.root, "add", "trunk.txt")
	runGit(t, f.root, "commit", "-qm", "fix: trunk")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:         trunkgreen.StateGreenAdvanced,
		StagedBaseSHA: oldBase,
		TargetSHA:     targetSHA,
		GreenSHA:      targetSHA,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	// Parallel per-node checkout decision must be skipped.
	dNode := Decision{
		ItemID: c.ItemID, LaneID: c.LaneID, Workflow: wf, NodeIndex: 1,
		RunRequest: &run.Request{RunID: "run-n1", ItemID: c.ItemID, LaneID: c.LaneID, WorkingDir: "nodes/p1/worktree"},
	}
	if handled, err := l.betweenNodeRebaseTrunkGreen(ctx, &dNode, nil, targetSHA, &LoopResult{}); err != nil || handled {
		t.Fatalf("node checkout: handled=%v err=%v", handled, err)
	}
	if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != oldBase {
		t.Fatalf("ItemBaseSHAFile changed during fan-out: %s, want %s", got, oldBase)
	}

	// Join stage itself must be skipped until join finishes.
	dJoin := Decision{
		ItemID: c.ItemID, LaneID: c.LaneID, Workflow: wf, NodeIndex: 1,
		RunRequest: &run.Request{RunID: "run-join", ItemID: c.ItemID, LaneID: c.LaneID, WorkingDir: WorktreeDir},
	}
	if handled, err := l.betweenNodeRebaseTrunkGreen(ctx, &dJoin, nil, targetSHA, &LoopResult{}); err != nil || handled {
		t.Fatalf("join stage: handled=%v err=%v", handled, err)
	}
	if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != oldBase {
		t.Fatalf("ItemBaseSHAFile changed before join: %s, want %s", got, oldBase)
	}
}

func TestMidNodeLaneRebasePreservesExactNodeWriteScope(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, _ := ordinaryCandidateFixture(t)

	laneDir := l.laneDirPath(c.LaneID)
	target := l.laneTarget(c.LaneID)

	// Advance trunk and record trunk-green.json.
	writeForkFile(t, filepath.Join(f.root, "trunk.txt"), "trunk\n")
	runGit(t, f.root, "add", "trunk.txt")
	runGit(t, f.root, "commit", "-qm", "fix: trunk")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:         trunkgreen.StateGreenAdvanced,
		StagedBaseSHA: oldBase,
		TargetSHA:     targetSHA,
		GreenSHA:      targetSHA,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	// Simulate rebased lane where node 1 committed node1.txt (Ck') and node 2 committed node2.txt (HEAD).
	runGit(t, target, "reset", "--hard", targetSHA)
	writeForkFile(t, filepath.Join(target, "node1.txt"), "node 1\n")
	runGit(t, target, "add", "node1.txt")
	runGit(t, target, "commit", "-qm", "feat: node 1")
	ckPrime := runGit(t, target, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(target, "node2.txt"), "node 2\n")
	runGit(t, target, "add", "node2.txt")
	runGit(t, target, "commit", "-qm", "feat: node 2")
	headPrime := runGit(t, target, "rev-parse", "HEAD")

	durableDir := run.DurableDir(laneDir, c.RunID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rbRaw, _ := json.Marshal(trunkgreen.RebasedBase{
		StagedBaseSHA:        oldBase,
		PreviousBaseSHA:      oldBase,
		EffectiveBaseSHA:     targetSHA,
		EffectiveNodeBaseSHA: ckPrime,
		RebasedFromHead:      headPrime,
		RebasedToHead:        headPrime,
		TrunkGreenSeq:        1,
	})
	writeForkFile(t, filepath.Join(durableDir, trunkgreen.RebasedBaseFile), string(rbRaw)+"\n")

	if _, err := l.settleRebasedBase(ctx, c.LaneID, c.ItemID, c.RunID, targetSHA, time.Now().UTC()); err != nil {
		t.Fatalf("settleRebasedBase: %v", err)
	}
	settledNodeBase := l.laneFile(c.LaneID, BaseSHAFile)
	if settledNodeBase != ckPrime {
		t.Fatalf("BaseSHAFile = %s, want Ck' %s", settledNodeBase, ckPrime)
	}
	if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != targetSHA {
		t.Fatalf("ItemBaseSHAFile = %s, want %s", got, targetSHA)
	}

	fencePath := filepath.Join(laneDir, FenceFile)
	writeForkFile(t, fencePath, "node2.txt\n")
	escape, _, err := l.changeFenceEscapeAt(ctx, Candidate{
		ItemID: c.ItemID, LaneID: c.LaneID, RunID: c.RunID, Worktree: target,
		BaseSHA: settledNodeBase, HeadSHA: headPrime,
	}, fencePath, false)
	if err != nil || escape != "" {
		t.Fatalf("expected clean node write_scope check on Ck'..HEAD, got escape=%q err=%v", escape, err)
	}
}

func TestStageDispatchesBetweenNodeRebaseRecoversMissingWorktree(t *testing.T) {
	t.Run("deleted-worktree-after-cleared-stage-failed", func(t *testing.T) {
		ctx := context.Background()
		f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)
		l.cfg.ItemWorktrees = true

		wf := &Workflow{
			Name: "two-piece", Version: 1,
			Stages: []WorkflowStage{
				{ID: "piece1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece1.txt"}}},
				{ID: "piece2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
			},
		}
		laneDir := l.laneDirPath(c.LaneID)
		target := l.laneTarget(c.LaneID)

		// Leave the mutable item pin on an earlier candidate. Recover the
		// newer checkout bound to the successor instead.
		writeForkFile(t, filepath.Join(target, "piece1.txt"), "piece 1\n")
		runGit(t, target, "add", "piece1.txt")
		runGit(t, target, "commit", "-qm", "feat: piece 1")
		p1Head := runGit(t, target, "rev-parse", "HEAD")
		runGit(t, f.root, "update-ref", itemPinRef(c.ItemID), c.HeadSHA)

		// Trunk advances and trunk-green.json records green-advanced.
		writeForkFile(t, filepath.Join(f.root, "trunk.txt"), "trunk\n")
		runGit(t, f.root, "add", "trunk.txt")
		runGit(t, f.root, "commit", "-qm", "fix: trunk repair")
		targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
			State:         trunkgreen.StateGreenAdvanced,
			StagedBaseSHA: oldBase,
			TargetSHA:     targetSHA,
			GreenSHA:      targetSHA,
			UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
		}); err != nil || !wrote {
			t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
		}

		// Record a stage-failed fault on between-node rebase, then clear it.
		d := Decision{
			Action:         ActionDispatch,
			ItemID:         c.ItemID,
			LaneID:         c.LaneID,
			Workflow:       wf,
			NodeIndex:      1,
			NodeBaseSHA:    p1Head,
			NodeStartRunID: c.RunID,
			Attempt:        2,
			RunRequest: &run.Request{
				RunID:      c.RunID,
				ItemID:     c.ItemID,
				LaneID:     c.LaneID,
				Backend:    "fixture",
				WorkingDir: WorktreeDir,
				Command:    []string{"true"},
			},
		}
		if err := l.holdStageFailed(ctx, d, "between-node rebase", Externalf("prior between-node rebase failure")); err != nil {
			t.Fatalf("holdStageFailed: %v", err)
		}
		var faultSeq int64
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, ok := faults[c.ItemID]
			if !ok || fault.Reason != ReasonStageFailed {
				t.Fatalf("expected active stage-failed fault, got (%v, %+v)", ok, fault)
			}
			faultSeq = fault.Seq
			return nil
		})
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return ClearItemFault(tx, c.ItemID, faultSeq, time.Now().UTC())
		})
		// The stage-failed hold retracts the unlaunched claim, so the planner's
		// re-dispatch after the fault clears is a fresh claim.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, dispatchStartedKind, c.RunID, pendingWork{Decision: d, BaseSHA: oldBase}, l.cfg.Now())
		})

		// Simulate LRU worktree GC deleting the worktree directory while held.
		if err := os.RemoveAll(target); err != nil {
			t.Fatalf("RemoveAll(%s): %v", target, err)
		}
		if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
			t.Fatalf("expected worktree %s deleted, stat err=%v", target, statErr)
		}

		l.cfg.Stage = &LaneStager{
			Root:     f.root,
			Store:    l.cfg.Store,
			LaneRoot: l.cfg.LaneRoot,
			Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
			Now:      l.cfg.Now,
		}

		staged, err := l.stageDispatches(ctx, []Decision{d}, targetSHA, &LoopResult{})
		if err != nil {
			t.Fatalf("stageDispatches: %v\n%s", err, report.String())
		}
		if len(staged) != 1 {
			t.Fatalf("staged = %d, want 1\n%s", len(staged), report.String())
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if fault, ok := faults[c.ItemID]; ok {
				t.Fatalf("unexpected item fault after recovery: %+v", fault)
			}
			return nil
		})
		if _, statErr := os.Stat(filepath.Join(target, ".git")); statErr != nil {
			t.Fatalf("expected restored worktree .git at %s: %v", target, statErr)
		}
		if _, statErr := os.Stat(filepath.Join(target, "piece1.txt")); statErr != nil {
			t.Fatalf("expected piece1.txt in restored rebased worktree: %v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(target, "trunk.txt")); statErr != nil {
			t.Fatalf("expected trunk.txt in restored rebased worktree: %v", statErr)
		}
		newHead := runGit(t, target, "rev-parse", "HEAD")
		if staged[0].NodeBaseSHA != newHead || newHead == p1Head || newHead == targetSHA {
			t.Fatalf("staged NodeBaseSHA = %s (HEAD=%s), want rebased C1' distinct from %s and %s", staged[0].NodeBaseSHA, newHead, p1Head, targetSHA)
		}
		if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != targetSHA {
			t.Fatalf("ItemBaseSHAFile = %s, want %s", got, targetSHA)
		}
		if got := l.laneFile(c.LaneID, BaseSHAFile); got != newHead {
			t.Fatalf("BaseSHAFile = %s, want %s", got, newHead)
		}
		briefRaw, err := os.ReadFile(filepath.Join(laneDir, BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		brief := string(briefRaw)
		if !strings.Contains(brief, "- **Base sha:** "+newHead) {
			t.Fatalf("brief missing updated Base sha %s:\n%s", newHead, brief)
		}
		if !strings.Contains(brief, "Base advanced:") {
			t.Fatalf("brief missing Base advanced note:\n%s", brief)
		}
	})

	t.Run("missing-git-fresh-worktree-fallback-for-evaluator", func(t *testing.T) {
		ctx := context.Background()
		f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)

		wf := &Workflow{
			Name: "two-piece-eval", Version: 1,
			Stages: []WorkflowStage{
				{ID: "piece1", Kind: "agent", Seat: "build", Access: "write"},
				{ID: "verify", Kind: "agent", Seat: "verify", Access: "write"},
			},
		}
		laneDir := l.laneDirPath(c.LaneID)
		target := l.laneTarget(c.LaneID)

		writeForkFile(t, filepath.Join(f.root, "trunk.txt"), "trunk\n")
		runGit(t, f.root, "add", "trunk.txt")
		runGit(t, f.root, "commit", "-qm", "fix: trunk repair")
		targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
			State:         trunkgreen.StateGreenAdvanced,
			StagedBaseSHA: oldBase,
			TargetSHA:     targetSHA,
			GreenSHA:      targetSHA,
			UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
		}); err != nil || !wrote {
			t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
		}

		// Replace worktree with an empty directory lacking .git and no prior unlanded commits.
		runGit(t, f.root, "update-ref", "refs/heads/"+LaneBranch(l.cfg.LaneRoot, c.LaneID), oldBase)
		if err := os.RemoveAll(target); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}

		d := Decision{
			Action:    ActionDispatch,
			ItemID:    c.ItemID,
			LaneID:    c.LaneID,
			Workflow:  wf,
			NodeIndex: 1,
			Attempt:   2,
			RunRequest: &run.Request{
				RunID:      c.RunID,
				ItemID:     c.ItemID,
				LaneID:     c.LaneID,
				Backend:    "fixture",
				WorkingDir: WorktreeDir,
				Command:    []string{"true"},
			},
		}
		staged, err := l.stageDispatches(ctx, []Decision{d}, targetSHA, &LoopResult{})
		if err != nil {
			t.Fatalf("stageDispatches: %v\n%s", err, report.String())
		}
		if len(staged) != 1 {
			t.Fatalf("staged = %d, want 1\n%s", len(staged), report.String())
		}
		if _, statErr := os.Stat(filepath.Join(target, ".git")); statErr != nil {
			t.Fatalf("expected fresh worktree .git at %s: %v", target, statErr)
		}
		if got := runGit(t, target, "rev-parse", "HEAD"); got != targetSHA {
			t.Fatalf("fresh worktree HEAD = %s, want %s", got, targetSHA)
		}
		if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != targetSHA {
			t.Fatalf("ItemBaseSHAFile = %s, want %s", got, targetSHA)
		}
		if got := l.laneFile(c.LaneID, BaseSHAFile); got != targetSHA {
			t.Fatalf("BaseSHAFile = %s, want %s", got, targetSHA)
		}
	})
}

func TestRestageMissingWorktreeForBetweenNodeRebasePrefersNodeHead(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, base, _ := ordinaryCandidateFixture(t)
	laneDir := l.laneDirPath(c.LaneID)
	worktree := l.laneTarget(c.LaneID)
	runGit(t, f.root, "update-ref", itemPinRef(c.ItemID), c.HeadSHA)
	runGit(t, worktree, "commit", "--allow-empty", "-qm", "advance the handoff without moving the item pin")
	nodeHead := runGit(t, worktree, "rev-parse", "HEAD")
	runGit(t, f.root, "worktree", "remove", "--force", worktree)

	// The evaluator can prepare a continuation without a StageSpec. Its
	// recorded checkout still takes precedence over the mutable item pin.
	d := Decision{ItemID: c.ItemID, LaneID: c.LaneID, NodeBaseSHA: nodeHead}
	fresh, err := l.restageMissingWorktreeForBetweenNodeRebase(ctx, &d, nil, laneDir, worktree, c.RunID, base, "fixture", base)
	if err != nil || fresh {
		t.Fatalf("restore the node checkout: fresh=%v err=%v", fresh, err)
	}
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != nodeHead {
		t.Fatalf("restored head = %s, want node head %s, not the item pin %s", got, nodeHead, c.HeadSHA)
	}
}

func TestStageDispatchesBetweenNodeRebaseConflictFromReturnedEvaluator(t *testing.T) {
	t.Run("returned-worker-session", func(t *testing.T) {
		ctx := context.Background()
		f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)

		wf := &Workflow{
			Name: "scout-then-build", Version: 1,
			Stages: []WorkflowStage{
				{ID: "scout", Kind: "agent", Seat: "scout", Access: "read_only"},
				{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
				{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only"},
			},
		}
		laneDir := l.laneDirPath(c.LaneID)
		target := l.laneTarget(c.LaneID)

		// Writer node (a4-n2) commits a change to base.txt on oldBase.
		writeForkFile(t, filepath.Join(target, "base.txt"), "node 1 edit\n")
		runGit(t, target, "add", "base.txt")
		runGit(t, target, "commit", "-qm", "feat: conflicting work")
		workHead := runGit(t, target, "rev-parse", "HEAD")

		// Evaluator node (a4-n3) has no session-id in its RunDir, just like real evaluator runs.
		verifyRunID := "run-" + c.ItemID + "-a4-n3"
		verifyDir := RunDir(f.root, verifyRunID)
		if err := os.MkdirAll(verifyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(verifyDir, ItemBaseSHAFile), oldBase+"\n")

		// Trunk advances with a conflicting edit to base.txt.
		writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk conflicting edit\n")
		runGit(t, f.root, "add", "base.txt")
		runGit(t, f.root, "commit", "-qm", "fix: trunk edit")
		targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
			State:          trunkgreen.StateCheckRepairedOnTip,
			StagedBaseSHA:  oldBase,
			TargetSHA:      targetSHA,
			RepairedChecks: []string{"go-test-tillr-drain"},
			UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
		}); err != nil || !wrote {
			t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
		}

		ws := &WorkerSession{
			RunID:     c.RunID,
			SessionID: "11111111-1111-4111-8111-111111111111",
			LaneDir:   laneDir,
			LaneID:    c.LaneID,
			BaseSHA:   oldBase,
			HeadSHA:   workHead,
			Backend:   "fixture",
			Workflow:  wf,
			NodeIndex: 1,
			Attempt:   4,
		}
		d := Decision{
			Action:      ActionDispatch,
			ItemID:      c.ItemID,
			LaneID:      c.LaneID,
			Workflow:    wf,
			NodeIndex:   1,
			NodeBaseSHA: workHead,
			Attempt:     5,
			Reason:      ReasonReturned,
			Returned: &ReturnedEnding{
				RunID:         verifyRunID,
				Cause:         RefusalVerifyNotDone,
				Detail:        "criterion not done",
				WorkerSession: ws,
			},
			RunRequest: &run.Request{
				RunID:       "run-" + c.ItemID + "-a5-n2",
				ItemID:      c.ItemID,
				LaneID:      c.LaneID,
				Backend:     "fixture",
				SessionTurn: true,
				WorkingDir:  WorktreeDir,
				Command:     []string{"true"},
			},
		}

		staged, err := l.stageDispatches(ctx, []Decision{d}, targetSHA, &LoopResult{})
		if err != nil {
			t.Fatalf("stageDispatches: %v\n%s", err, report.String())
		}
		if len(staged) != 0 {
			t.Fatalf("expected 0 staged decisions on conflict, got %d", len(staged))
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if fault, ok := faults[c.ItemID]; ok {
				t.Fatalf("unexpected item fault on %s: %+v", c.ItemID, fault)
			}
			var conflicts int
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.step')=?`, RefusalKind, verifyRunID, RefusalConflict).Scan(&conflicts); err != nil {
				return err
			}
			if conflicts == 0 {
				t.Fatalf("expected conflict refusal recorded for %s", verifyRunID)
			}
			return nil
		})
	})

	t.Run("non-writer-predecessor-fallback", func(t *testing.T) {
		ctx := context.Background()
		f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)

		wf := &Workflow{
			Name: "edit-check-repair", Version: 1,
			Stages: []WorkflowStage{
				{ID: "edit", Kind: "agent", Seat: "build", Access: "write"},
				{ID: "check", Kind: "command", Access: "read_only"},
				{ID: "repair", Kind: "agent", Seat: "build", Access: "write"},
			},
		}
		laneDir := l.laneDirPath(c.LaneID)
		target := l.laneTarget(c.LaneID)

		// Writer node (c.RunID) commits a conflicting change and has a session-id.
		writeForkFile(t, filepath.Join(target, "base.txt"), "edit node change\n")
		runGit(t, target, "add", "base.txt")
		runGit(t, target, "commit", "-qm", "feat: edit")
		editHead := runGit(t, target, "rev-parse", "HEAD")

		writeForkFile(t, filepath.Join(RunDir(f.root, c.RunID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
		writeForkFile(t, filepath.Join(RunDir(f.root, c.RunID), ItemBaseSHAFile), oldBase+"\n")
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")

		// Command check node (a1-n2) has no session-id in its RunDir.
		checkRunID := "run-" + c.ItemID + "-a1-n2"
		checkDir := RunDir(f.root, checkRunID)
		if err := os.MkdirAll(checkDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(checkDir, ItemBaseSHAFile), oldBase+"\n")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES (?, 1, 'edit', ?, 'passed')`, c.ItemID, c.RunID); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT OR IGNORE INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES (?, 1, 'check', ?, 'failed')`, c.ItemID, checkRunID)
			return err
		})

		writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk conflicting edit\n")
		runGit(t, f.root, "add", "base.txt")
		runGit(t, f.root, "commit", "-qm", "fix: trunk edit")
		targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
			State:          trunkgreen.StateCheckRepairedOnTip,
			StagedBaseSHA:  oldBase,
			TargetSHA:      targetSHA,
			RepairedChecks: []string{"go-test-tillr-drain"},
			UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
		}); err != nil || !wrote {
			t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
		}

		d := Decision{
			Action:      ActionDispatch,
			ItemID:      c.ItemID,
			LaneID:      c.LaneID,
			Workflow:    wf,
			NodeIndex:   2,
			NodeBaseSHA: editHead,
			Attempt:     1,
			RunRequest: &run.Request{
				RunID:      "run-" + c.ItemID + "-a1-n3",
				ItemID:     c.ItemID,
				LaneID:     c.LaneID,
				Backend:    "fixture",
				WorkingDir: WorktreeDir,
				Command:    []string{"true"},
			},
		}

		staged, err := l.stageDispatches(ctx, []Decision{d}, targetSHA, &LoopResult{})
		if err != nil {
			t.Fatalf("stageDispatches: %v\n%s", err, report.String())
		}
		if len(staged) != 0 {
			t.Fatalf("expected 0 staged decisions on conflict, got %d", len(staged))
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if fault, ok := faults[c.ItemID]; ok {
				t.Fatalf("unexpected item fault on %s: %+v", c.ItemID, fault)
			}
			return nil
		})
	})

	t.Run("missing-writer-session-keeps-candidate-record-incomplete", func(t *testing.T) {
		ctx := context.Background()
		f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)

		wf := &Workflow{
			Name: "two-piece", Version: 1,
			Stages: []WorkflowStage{
				{ID: "piece1", Kind: "agent", Seat: "build", Access: "write"},
				{ID: "piece2", Kind: "agent", Seat: "build", Access: "write"},
			},
		}
		laneDir := l.laneDirPath(c.LaneID)
		target := l.laneTarget(c.LaneID)

		writeForkFile(t, filepath.Join(target, "base.txt"), "node 0 edit\n")
		runGit(t, target, "add", "base.txt")
		runGit(t, target, "commit", "-qm", "feat: conflicting node 0")
		p1Head := runGit(t, target, "rev-parse", "HEAD")

		// Writer run's session-id is missing from RunDir.
		if err := os.Remove(filepath.Join(RunDir(f.root, c.RunID), SessionIDFile)); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(RunDir(f.root, c.RunID), ItemBaseSHAFile), oldBase+"\n")

		writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk conflicting edit\n")
		runGit(t, f.root, "add", "base.txt")
		runGit(t, f.root, "commit", "-qm", "fix: trunk edit")
		targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
			State:          trunkgreen.StateCheckRepairedOnTip,
			StagedBaseSHA:  oldBase,
			TargetSHA:      targetSHA,
			RepairedChecks: []string{"go-test-tillr-drain"},
			UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
		}); err != nil || !wrote {
			t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
		}

		d := Decision{
			Action:         ActionDispatch,
			ItemID:         c.ItemID,
			LaneID:         c.LaneID,
			Workflow:       wf,
			NodeIndex:      1,
			NodeBaseSHA:    p1Head,
			NodeStartRunID: c.RunID,
			Attempt:        1,
			RunRequest: &run.Request{
				RunID:      "run-" + c.ItemID + "-a1-n2",
				ItemID:     c.ItemID,
				LaneID:     c.LaneID,
				Backend:    "fixture",
				WorkingDir: WorktreeDir,
				Command:    []string{"true"},
			},
		}

		if _, err := l.stageDispatches(ctx, []Decision{d}, targetSHA, &LoopResult{}); err != nil {
			t.Fatalf("stageDispatches: %v\n%s", err, report.String())
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, ok := faults[c.ItemID]
			if !ok || fault.Reason != ReasonCandidateRecordIncomplete {
				t.Fatalf("fault = (%v, %+v), want %s (not overwritten by stage-failed)", ok, fault, ReasonCandidateRecordIncomplete)
			}
			return nil
		})
	})
}

func TestBetweenNodeRebaseUpdatesBaseForPreVerifyS1AndFence(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)

	wf := &Workflow{
		Name: "plan-build-verify", Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "build", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"allowed.txt"}}},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only"},
		},
	}
	laneDir := l.laneDirPath(c.LaneID)
	target := l.laneTarget(c.LaneID)
	// Reset lane to oldBase as left by read-only plan node.
	runGit(t, target, "reset", "-q", "--hard", oldBase)

	// Advance trunk with >27 unrelated files (exceeding S1's file limit) outside build's write_scope.
	if err := os.MkdirAll(filepath.Join(f.root, "outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 30 {
		name := fmt.Sprintf("outside/unrelated-%02d.txt", i)
		writeForkFile(t, filepath.Join(f.root, name), "unrelated trunk change\n")
	}
	runGit(t, f.root, "add", "outside")
	runGit(t, f.root, "commit", "-qm", "chore: 30 unrelated trunk files")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:          trunkgreen.StateCheckRepairedOnTip,
		StagedBaseSHA:  oldBase,
		TargetSHA:      targetSHA,
		RepairedChecks: []string{"go-test-tillr-drain"},
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
	}); err != nil || !wrote {
		t.Fatalf("WriteMonotonic: wrote=%v err=%v", wrote, err)
	}

	buildRunID := "run-" + c.ItemID + "-a1-n2"
	d := Decision{
		Action:         ActionDispatch,
		ItemID:         c.ItemID,
		LaneID:         c.LaneID,
		Workflow:       wf,
		NodeIndex:      1,
		NodeBaseSHA:    oldBase,
		NodeStartRunID: c.RunID,
		Attempt:        1,
		RunRequest: &run.Request{
			RunID:      buildRunID,
			ItemID:     c.ItemID,
			LaneID:     c.LaneID,
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
			Command:    []string{"true"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES(?, 1, 'plan', ?, 'passed')`, c.ItemID, c.RunID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES(?, 1, 'build', ?, 'running')`, c.ItemID, buildRunID); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, buildRunID, pendingWork{Decision: d, BaseSHA: oldBase, Ready: true}, l.cfg.Now().UTC())
	})
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		Store:    l.cfg.Store,
		LaneRoot: l.cfg.LaneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}

	staged, err := l.stageDispatches(ctx, []Decision{d}, targetSHA, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v\n%s", err, report.String())
	}
	if len(staged) != 1 {
		t.Fatalf("staged = %d, want 1\n%s", len(staged), report.String())
	}
	if staged[0].NodeBaseSHA != targetSHA {
		t.Fatalf("staged NodeBaseSHA = %s, want %s", staged[0].NodeBaseSHA, targetSHA)
	}
	if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != targetSHA {
		t.Fatalf("ItemBaseSHAFile = %s, want %s", got, targetSHA)
	}
	if got, err := l.pendingItemBase(ctx, c.ItemID); err != nil || got != targetSHA {
		t.Fatalf("pendingItemBase = %q (%v), want %s", got, err, targetSHA)
	}

	// Build node commits only the 1 allowed file on top of targetSHA.
	writeForkFile(t, filepath.Join(target, "allowed.txt"), "candidate change\n")
	runGit(t, target, "add", "allowed.txt")
	runGit(t, target, "commit", "-qm", "feat: allowed change")
	buildHead := runGit(t, target, "rev-parse", "HEAD")

	rec := run.Record{
		RunID:    buildRunID,
		ItemID:   c.ItemID,
		State:    run.StateExited,
		EndCause: run.EndNormalExit,
	}
	if handled, err := l.settleNode(ctx, staged[0], rec, "Built.\nRESULT: done\n", oldBase, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("settleNode: handled=%v err=%v\n%s", handled, err, report.String())
	}

	// Verify neither S1 split call nor boundary-scope-escape refusal fired.
	fixtureRead(t, f, func(r *store.Reader) error {
		var splitCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM split_calls WHERE item_id=?`, c.ItemID).Scan(&splitCount); err != nil {
			return err
		}
		if splitCount != 0 {
			t.Fatalf("split_calls count = %d, want 0 (S1 must not fire on unrelated trunk commits)", splitCount)
		}
		var refusalCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_type='run' AND object_id=?`, RefusalKind, buildRunID).Scan(&refusalCount); err != nil {
			return err
		}
		if refusalCount != 0 {
			t.Fatalf("refusal count = %d, want 0 (fence must not fire on unrelated trunk commits)", refusalCount)
		}
		var nextPayload []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, nodeAdvancedKind).Scan(&nextPayload); err != nil {
			return err
		}
		var pw pendingWork
		if err := json.Unmarshal(nextPayload, &pw); err != nil {
			return err
		}
		if pw.Decision.NodeIndex != 2 || pw.Decision.Workflow.Stages[pw.Decision.NodeIndex].ID != "verify" {
			t.Fatalf("advanced to node %d, want 2 (verify)", pw.Decision.NodeIndex)
		}
		return nil
	})

	// Also verify changeFenceEscapeAt with a stale BaseSHA does not falsely report boundary-scope-escape.
	fenceFile := filepath.Join(laneDir, FenceFile)
	escape, escaped, err := l.changeFenceEscapeAt(ctx, Candidate{
		ItemID:   c.ItemID,
		LaneID:   c.LaneID,
		RunID:    buildRunID,
		Worktree: target,
		BaseSHA:  oldBase,
		HeadSHA:  buildHead,
	}, fenceFile, false)
	if err != nil {
		t.Fatalf("changeFenceEscapeAt: %v", err)
	}
	if escape != "" || len(escaped) != 0 {
		t.Fatalf("changeFenceEscapeAt = (%q, %v), want empty", escape, escaped)
	}
}

func TestBetweenNodeConflictReturnsRetainedCheckoutToProducer(t *testing.T) {
	for _, state := range []string{"fresh", "previously-logged-return", "previously-recorded-return"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			const itemID = "item-custom-flows-live-e2e-bench-cfb0"
			const priorRun = "run-" + itemID + "-a23-n1"
			const successorRun = "run-" + itemID + "-a23-n2"
			f, l := passFixture(t, itemID, "item-blocker")
			var report strings.Builder
			configure := func(l *Loop) {
				l.cfg.ItemWorktrees = true
				l.currentPolicy().Seats = map[string]string{"build": "fixture"}
				l.cfg.Report = &report
				l.cfg.Stage = &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
					Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
			}
			configure(l)
			wfJSON := `{"name":"two-piece","version":1,"stages":[
				{"id":"piece1","kind":"agent","seat":"build","access":"write"},
				{"id":"piece2","kind":"agent","seat":"build","access":"write"}],
				"edges":[{"from_node":"piece1","to_node":"piece2"}]}`
			var wf Workflow
			if err := json.Unmarshal([]byte(wfJSON), &wf); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/two-piece@v1.json"), wfJSON)
			runGit(t, f.root, "add", "config/tillr/workflows/two-piece@v1.json")
			runGit(t, f.root, "commit", "-qm", "two-piece workflow")
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			if err := l.cfg.Stage.Stage(ctx, StageSpec{ItemID: itemID, LaneID: itemID, RunID: priorRun,
				Backend: "fixture", BaseSHA: base, WorkingDir: WorktreeDir}); err != nil {
				t.Fatal(err)
			}
			worktree := l.laneTarget(itemID)
			writeForkFile(t, filepath.Join(worktree, "base.txt"), "candidate piece\n")
			runGit(t, worktree, "commit", "-qam", "first piece")
			conflicting := runGit(t, worktree, "rev-parse", "HEAD")
			writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk piece\n")
			runGit(t, f.root, "commit", "-qam", "blocker landed")
			tip := runGit(t, f.root, "rev-parse", TrunkRef)
			if _, wrote, err := trunkgreen.WriteMonotonic(ctx, f.root, l.laneDirPath(itemID), trunkgreen.Status{
				State: trunkgreen.StateCheckRepairedOnTip, StagedBaseSHA: base, TargetSHA: tip,
				UpdatedAt: l.cfg.Now().Format(time.RFC3339),
			}); err != nil || !wrote {
				t.Fatalf("recording rebase target: wrote=%v, err=%v", wrote, err)
			}
			producer := Decision{Action: ActionDispatch, ItemID: itemID, LaneID: itemID, Attempt: 23, Workflow: &wf,
				NodeBaseSHA: base, RunRequest: &run.Request{RunID: priorRun, ItemID: itemID, LaneID: itemID, Backend: "fixture"}}
			node := producer
			node.NodeIndex, node.NodeBaseSHA, node.Seat = 1, conflicting, "build"
			node.RunRequest = &run.Request{RunID: successorRun, ItemID: itemID, LaneID: itemID, Backend: "fixture", WorkingDir: WorktreeDir}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				at := l.cfg.Now()
				if _, err := tx.Exec(`UPDATE items SET workflow='two-piece@v1' WHERE item_id=?`, itemID); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES(?,'item-blocker','blocked_by')`, itemID); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq)
					VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`, base, tip, base, tip); err != nil {
					return err
				}
				if err := appendEffect(tx, dispatchStartedKind, priorRun, pendingWork{Decision: producer, BaseSHA: base}, at); err != nil {
					return err
				}
				ts := at.Format(time.RFC3339)
				if err := applyTerminal(tx, run.Record{RunID: priorRun, ItemID: itemID, LaneID: itemID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: ts, FinishedAt: ts, EndCause: run.EndNormalExit}); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,23,'piece1',?,'passed')`, itemID, priorRun); err != nil {
					return err
				}
				if state == "previously-logged-return" {
					// A retained candidate's earlier verdict is not a judgment of its later
					// conflict against the landed blocker.
					ws := &WorkerSession{RunID: priorRun, LaneID: itemID, BaseSHA: base, HeadSHA: conflicting, Workflow: &wf, Attempt: 23}
					if err := appendEffect(tx, RefusalKind, priorRun, refusalPayload{ItemID: itemID, Step: RefusalVerifyNotDone, WorkerSession: ws}, at); err != nil {
						return err
					}
					return appendEffect(tx, examinationDoneKind, priorRun, struct{}{}, at)
				}
				return appendEffect(tx, nodeAdvancedKind, successorRun, pendingWork{Decision: node, BaseSHA: tip, Ready: true, ParentRunID: priorRun}, at)
			})

			if state != "fresh" {
				// Old drains pinned the recovered head and advanced the lane boundary,
				// but left the existing checkout at the refused commit.
				runGit(t, f.root, "update-ref", pinRef(priorRun), conflicting)
				if err := l.recordBetweenNodeBaseFiles(l.laneDirPath(itemID), itemID, "", tip, tip); err != nil {
					t.Fatal(err)
				}
				if state == "previously-recorded-return" {
					// The older cancellation could restore the handoff despite the recorded return.
					if err := l.recordConflict(ctx, Candidate{RunID: priorRun, ItemID: itemID, LaneID: itemID, BaseSHA: base, HeadSHA: conflicting},
						LandOutcome{TrunkBefore: tip, ConflictPaths: []string{"base.txt"}}, "", "conflict", false); err != nil {
						t.Fatal(err)
					}
				}
				_, l = passFixtureForExisting(t, f)
				configure(l)
			}
			stageTick := func() *Decision {
				t.Helper()
				p := mustPlanItem(t, l, itemID)
				ok, claim, err := l.applyPlan(ctx, p, tip, l.cfg.Now())
				if err != nil || !ok || claim == nil {
					t.Fatalf("claim: ok=%v err=%v\n%s", ok, err, report.String())
				}
				staged, cancelled, err := l.stageAssignedRun(ctx, claim.Decision, claim.BaseSHA, l.cfg.Now(), &LoopResult{})
				if err != nil || (staged == nil && !cancelled) {
					t.Fatalf("stage: staged=%+v cancelled=%v err=%v\n%s", staged, cancelled, err, report.String())
				}
				return staged
			}
			if got := stageTick(); got != nil {
				t.Fatalf("conflicting candidate staged: reason=%s base=%s head=%s (candidate %s, old base %s, trunk %s)\n%s", got.Reason, got.NodeBaseSHA, l.headOf(ctx, itemID), conflicting, base, tip, report.String())
			}
			wantHead := tip
			if state == "previously-recorded-return" {
				// Do not repeat a return already recorded by an older drain.
				wantHead = conflicting
			} else if got := runGit(t, f.root, "rev-parse", preservedPrefix+priorRun+"^1"); got != conflicting {
				t.Fatalf("preserved conflict parent = %s, want %s", got, conflicting)
			}
			if got := runGit(t, worktree, "rev-parse", "HEAD"); got != wantHead {
				t.Fatalf("checkout after conflict return = %s, want %s", got, wantHead)
			}
			// The next process sees only the persisted refusal, handoff and checkout.
			_, l = passFixtureForExisting(t, f)
			configure(l)
			staged := stageTick()
			if staged == nil || staged.NodeIndex != 0 || staged.Returned == nil || staged.Returned.Cause != RefusalConflict || staged.Returned.RunID != priorRun {
				t.Fatalf("next tick did not dispatch the producer: %+v\n%s", staged, report.String())
			}
			if got := runGit(t, worktree, "rev-parse", "HEAD"); got != tip {
				t.Fatalf("returned checkout HEAD = %s, want trunk %s", got, tip)
			}
			wantConflicts := 1
			if state == "previously-recorded-return" {
				wantConflicts = 0
			}
			if strings.Count(report.String(), "could not be rebased onto") != wantConflicts || strings.Count(report.String(), "returned it to its producer") != wantConflicts ||
				strings.Contains(report.String(), "restored missing worktree") || strings.Contains(report.String(), "collected idle worktree") {
				t.Fatalf("want %d conflict return(s) without worktree churn:\n%s", wantConflicts, report.String())
			}
			if got := runGit(t, f.root, "rev-parse", pinRef(priorRun)); got != conflicting {
				t.Fatalf("conflict evidence pin = %s, want %s", got, conflicting)
			}
			result := &LoopResult{Ticks: 2}
			if err := l.launchStagedRun(ctx, *staged, l.cfg.Now(), nil, result); err != nil {
				t.Fatal(err)
			}
			completion, ok := l.waitCompletion(hangGuard)
			if !ok || completion.id != staged.RunRequest.RunID || completion.outcome.err != nil || result.Dispatched != 1 || !l.cfg.Steps.(*recordingSteps).ran(itemID) {
				t.Fatalf("producer did not launch on tick 2: %+v", completion)
			}
		})
	}
}

// A between-node rebase replays only the lane's own commits. When the lane's commit was
// cut from a trunk commit newer than the recorded item base, the older trunk commit is
// already on the target; replaying it would conflict with a later trunk edit. The
// exclusion base must move up to that commit, so the rebase is clean and records no
// conflict refusal.
func TestBetweenNodeRebaseSkipsTrunkCommitsTargetAlreadyContains(t *testing.T) {
	ctx := context.Background()
	f, l, _, _, itemBase, _ := ordinaryCandidateFixture(t)
	laneDir := l.laneDirPath("lane-1")
	lane := l.laneTarget("lane-1")

	// X: trunk commit newer than the recorded item base, adding shared.txt.
	runGit(t, f.root, "reset", "-q", "--hard", itemBase)
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "x\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "feat: x")
	x := runGit(t, f.root, "rev-parse", "HEAD")

	// H: the lane's own commit, cut from X.
	runGit(t, lane, "reset", "-q", "--hard", x)
	writeForkFile(t, filepath.Join(lane, "lane.txt"), "lane\n")
	runGit(t, lane, "add", "lane.txt")
	runGit(t, lane, "commit", "-qm", "feat: lane")
	head := runGit(t, lane, "rev-parse", "HEAD")

	// T: the target, which already contains X and changes shared.txt again, so replaying
	// X onto T would add/add conflict.
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "t\n")
	runGit(t, f.root, "commit", "-qam", "feat: t")
	target := runGit(t, f.root, "rev-parse", "HEAD")

	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(itemBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	decision := &Decision{ItemID: "item-spare", LaneID: "lane-1", NodeBaseSHA: head}
	result := &LoopResult{}
	newHead, handled, err := l.rebaseWorkflowLaneOntoTarget(ctx, decision, nil, laneDir, lane, itemBase, target, "test trunk", "", result)
	if err != nil {
		t.Fatalf("rebaseWorkflowLaneOntoTarget: %v", err)
	}
	if handled {
		t.Fatalf("rebase reported a conflict for trunk commits the target already contains")
	}
	if parent := runGit(t, lane, "rev-parse", "HEAD~1"); parent != target {
		t.Fatalf("rebased parent = %s, want target %s (head %s, lane head %s)", parent, target, newHead, head)
	}
	if got := runGit(t, lane, "show", "HEAD:shared.txt"); got != "t" {
		t.Fatalf("shared.txt = %q, want target content %q", got, "t")
	}
	if got := runGit(t, lane, "show", "HEAD:lane.txt"); got != "lane" {
		t.Fatalf("lane.txt = %q, want lane content", got)
	}
}
