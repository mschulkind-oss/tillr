package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func assertWarmSlotFlockUnlocked(t *testing.T, tier2Root, slotPath string) {
	t.Helper()
	lockPath := filepath.Join(tier2Root, ".slot-locks", filepath.Base(slotPath)+".lock")
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open slot lock %s: %v", lockPath, err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("expected %s to be unlocked, got flock error: %v", lockPath, err)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

func assertWarmSlotFlockLocked(t *testing.T, tier2Root, slotPath string) {
	t.Helper()
	lockPath := filepath.Join(tier2Root, ".slot-locks", filepath.Base(slotPath)+".lock")
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open slot lock %s: %v", lockPath, err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		t.Fatalf("expected %s to be locked, but LOCK_EX|LOCK_NB succeeded", lockPath)
	}
}

func TestWarmPoolSlotReleasedOnStageFailure(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	writeCollectFile(t, filepath.Join(f.root, ".tillr.toml"), "[pool]\nenabled = true\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-qm", "enable warm pool")
	base := runGit(t, f.root, "rev-parse", "HEAD")

	now := time.Now().UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{"item-fail", "item-ok"} {
			if _, err := tx.Exec(
				`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
				id, id, StateInQueue, now, "",
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT OR IGNORE INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,?,?,?)`,
				id, "c1", "criterion 1", "open",
			); err != nil {
				return err
			}
		}
		return nil
	})

	pool := lanepool.NewWarmPool(lanepool.WarmPoolConfig{
		RepoRoot: f.root,
		LaneRoot: f.laneRoot,
		MaxSlots: 1,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(ctx)

	briefTmpl := filepath.Join(t.TempDir(), "brief.md")
	writeCollectFile(t, briefTmpl, "# Brief\n")
	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: briefTmpl,
		WarmPool: pool,
	}

	// Trigger a failure AFTER ensureWorktree acquires slot-0 by passing an invalid
	// DesignContinuationHead that fails `git reset --hard`.
	err := stager.Stage(ctx, StageSpec{
		ItemID:                 "item-fail",
		LaneID:                 "item-fail",
		RunID:                  "run-item-fail-1",
		Backend:                "fixture",
		WorkingDir:             WorktreeDir,
		BaseSHA:                base,
		DesignContinuationHead: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
	})
	if err == nil {
		t.Fatal("expected Stage to fail on invalid DesignContinuationHead")
	}

	failWT := filepath.Join(f.laneRoot, "item-fail", WorktreeDir)
	if _, lerr := os.Lstat(failWT); !os.IsNotExist(lerr) {
		t.Fatalf("expected failed stage symlink %s to be cleaned up, lstat err=%v", failWT, lerr)
	}
	if pool.HeldCount() != 0 {
		t.Fatalf("pool.HeldCount() after failed Stage = %d, want 0", pool.HeldCount())
	}
	slot0 := filepath.Join(pool.Tier2Root(), "slot-0")
	assertWarmSlotFlockUnlocked(t, pool.Tier2Root(), slot0)

	// With MaxSlots=1, a subsequent Stage must succeed immediately instead of deadlocking.
	stageCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := stager.Stage(stageCtx, StageSpec{
		ItemID:     "item-ok",
		LaneID:     "item-ok",
		RunID:      "run-item-ok-1",
		Backend:    "fixture",
		WorkingDir: WorktreeDir,
		BaseSHA:    base,
	}); err != nil {
		t.Fatalf("subsequent Stage after failed Stage deadlocked/failed: %v", err)
	}
}

func TestWarmPoolSlotReleasedOnMarkExaminedLandedHeldContinueAndReconcile(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)

	writeCollectFile(t, filepath.Join(f.root, ".tillr.toml"), "[pool]\nenabled = true\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-qm", "enable warm pool")
	base := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", GreenRef, base)

	// MaxSlots=1 guarantees that ANY leaked slot lock immediately deadlocks the next item.
	pool := lanepool.NewWarmPool(lanepool.WarmPoolConfig{
		RepoRoot: f.root,
		LaneRoot: f.laneRoot,
		MaxSlots: 1,
		Getenv:   func(string) string { return "" },
	})
	defer pool.DestroyIdle(ctx)

	briefTmpl := filepath.Join(t.TempDir(), "brief.md")
	writeCollectFile(t, briefTmpl, "# Brief\n")
	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: briefTmpl,
		WarmPool: pool,
	}
	l.cfg.Stage = stager

	now := time.Now().UTC()
	insertItemAndRun := func(itemID, state, runID string, leased bool) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(
				`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
				itemID, itemID, StateInQueue, now.UnixMilli(), "",
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT OR IGNORE INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,?,?,?)`,
				itemID, "c1", "criterion 1", "open",
			); err != nil {
				return err
			}
			if state != StateInQueue {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, itemID); err != nil {
					return err
				}
			}
			laneState := run.LaneStateIdle
			retState := run.LaneRetentionFree
			var leaseRun any
			if leased {
				laneState = run.LaneStateLeased
				retState = run.LaneRetentionLeased
				leaseRun = runID
			}
			if _, err := tx.Exec(
				`INSERT INTO lanes(lane_id,state,retention_state,run_id,leased_until) VALUES(?,?,?,?,NULL)
				 ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state, retention_state=excluded.retention_state, run_id=excluded.run_id, leased_until=NULL`,
				itemID, laneState, retState, leaseRun,
			); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT OR REPLACE INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
				runID, itemID, itemID, "fixture", run.StateExited, now.Add(-time.Second).UnixMilli(), now.UnixMilli(), 1,
			)
			return err
		})
	}

	// 1. Landed item (BEFORE refs/tillr/green advances): markExamined must release warm slot.
	insertItemAndRun("item-landed", StateLanded, "run-landed-1", true)
	if err := stager.Stage(ctx, StageSpec{
		ItemID:     "item-landed",
		LaneID:     "item-landed",
		RunID:      "run-landed-1",
		Backend:    "fixture",
		WorkingDir: WorktreeDir,
		BaseSHA:    base,
	}); err != nil {
		t.Fatalf("Stage item-landed: %v", err)
	}
	slot0, err := filepath.EvalSymlinks(filepath.Join(f.laneRoot, "item-landed", WorktreeDir))
	if err != nil {
		t.Fatalf("EvalSymlinks item-landed: %v", err)
	}
	assertWarmSlotFlockLocked(t, pool.Tier2Root(), slot0)

	// Simulate caller holding examiningRuns/examiningItems while markExamined runs.
	l.mu.Lock()
	l.examiningRuns = map[string]bool{"run-landed-1": true}
	l.examiningItems = map[string]int{"item-landed": 1}
	l.mu.Unlock()
	if err := l.markExamined(ctx, Decision{
		ItemID:     "item-landed",
		LaneID:     "item-landed",
		RunRequest: &run.Request{RunID: "run-landed-1"},
	}); err != nil {
		t.Fatalf("markExamined item-landed: %v", err)
	}
	l.mu.Lock()
	delete(l.examiningRuns, "run-landed-1")
	delete(l.examiningItems, "item-landed")
	l.mu.Unlock()

	if _, lerr := os.Lstat(filepath.Join(f.laneRoot, "item-landed", WorktreeDir)); !os.IsNotExist(lerr) {
		t.Fatalf("expected item-landed worktree symlink to be removed after markExamined, err=%v", lerr)
	}
	assertWarmSlotFlockUnlocked(t, pool.Tier2Root(), slot0)
	if pool.HeldCount() != 0 {
		t.Fatalf("pool.HeldCount() after item-landed = %d, want 0", pool.HeldCount())
	}

	// 2. Non-terminal item with a commit: markExamined pins HEAD and releases warm slot;
	// continuing the item restores onto a warm slot with the committed work intact.
	insertItemAndRun("item-held", StateInQueue, "run-held-1", true)
	if err := stager.Stage(ctx, StageSpec{
		ItemID:     "item-held",
		LaneID:     "item-held",
		RunID:      "run-held-1",
		Backend:    "fixture",
		WorkingDir: WorktreeDir,
		BaseSHA:    base,
	}); err != nil {
		t.Fatalf("Stage item-held: %v", err)
	}
	heldWT := filepath.Join(f.laneRoot, "item-held", WorktreeDir)
	writeCollectFile(t, filepath.Join(heldWT, "work.txt"), "progress\n")
	runGit(t, heldWT, "add", "work.txt")
	runGit(t, heldWT, "commit", "-qm", "wip commit")
	wipHead := strings.TrimSpace(runGit(t, heldWT, "rev-parse", "HEAD"))

	if err := l.markExamined(ctx, Decision{
		ItemID:     "item-held",
		LaneID:     "item-held",
		RunRequest: &run.Request{RunID: "run-held-1"},
	}); err != nil {
		t.Fatalf("markExamined item-held: %v", err)
	}
	assertWarmSlotFlockUnlocked(t, pool.Tier2Root(), slot0)
	if pool.HeldCount() != 0 {
		t.Fatalf("pool.HeldCount() after item-held = %d, want 0", pool.HeldCount())
	}
	pinned := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-held")+"^{commit}"))
	if pinned != wipHead {
		t.Fatalf("item pin = %q, want %q", pinned, wipHead)
	}

	// Re-stage item-held with Continue=true: must restore onto warm slot0 with work.txt intact.
	if err := stager.Stage(ctx, StageSpec{
		ItemID:     "item-held",
		LaneID:     "item-held",
		RunID:      "run-held-2",
		Backend:    "fixture",
		WorkingDir: WorktreeDir,
		BaseSHA:    base,
		Continue:   true,
	}); err != nil {
		t.Fatalf("Stage item-held Continue=true: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(heldWT, "work.txt")); err != nil || string(got) != "progress\n" {
		t.Fatalf("restored continued worktree work.txt = (%q, %v), want progress", string(got), err)
	}
	// Release via reconcileWarmLaneSlots (simulating orphan reap that cleared lane lease without markExamined).
	l.reconcileWarmLaneSlots(ctx)
	assertWarmSlotFlockUnlocked(t, pool.Tier2Root(), slot0)
	if pool.HeldCount() != 0 {
		t.Fatalf("pool.HeldCount() after reconcileWarmLaneSlots = %d, want 0", pool.HeldCount())
	}

	// 3. Active leased lane OR unpreserved dirty worktree must NOT be released by reconcileWarmLaneSlots.
	insertItemAndRun("item-dirty", StateInQueue, "run-dirty-1", true)
	if err := stager.Stage(ctx, StageSpec{
		ItemID:     "item-dirty",
		LaneID:     "item-dirty",
		RunID:      "run-dirty-1",
		Backend:    "fixture",
		WorkingDir: WorktreeDir,
		BaseSHA:    base,
	}); err != nil {
		t.Fatalf("Stage item-dirty: %v", err)
	}
	dirtyWT := filepath.Join(f.laneRoot, "item-dirty", WorktreeDir)
	writeCollectFile(t, filepath.Join(dirtyWT, "unpreserved.txt"), "keep me\n")

	// Still leased: must stay locked.
	l.reconcileWarmLaneSlots(ctx)
	assertWarmSlotFlockLocked(t, pool.Tier2Root(), slot0)

	// Make lane idle in store, but keep unpreserved dirty file: must STILL stay locked!
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state = ?, retention_state = ?, run_id = NULL WHERE lane_id = ?`, run.LaneStateIdle, run.LaneRetentionFree, "item-dirty")
		return err
	})
	l.reconcileWarmLaneSlots(ctx)
	assertWarmSlotFlockLocked(t, pool.Tier2Root(), slot0)

	// Remove unpreserved dirty file: now reconcileWarmLaneSlots must release slot0 and unlock flock!
	if err := os.Remove(filepath.Join(dirtyWT, "unpreserved.txt")); err != nil {
		t.Fatal(err)
	}
	l.reconcileWarmLaneSlots(ctx)
	assertWarmSlotFlockUnlocked(t, pool.Tier2Root(), slot0)
	if pool.HeldCount() != 0 {
		t.Fatalf("pool.HeldCount() after clean reconcile = %d, want 0", pool.HeldCount())
	}
}
