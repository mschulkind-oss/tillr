package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func stageStartupCleanupWorktree(t *testing.T, f refusalLoopFixture, itemID, branch, itemState, runID, runState string, leased bool) (worktree, head string) {
	t.Helper()
	itemDir := filepath.Join(f.laneRoot, itemID)
	worktree = filepath.Join(itemDir, WorktreeDir)
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", "HEAD")
	if branch != "" {
		runGit(t, f.root, "worktree", "add", "-b", branch, worktree, base)
	} else {
		runGit(t, f.root, "worktree", "add", "--detach", worktree, base)
	}
	writeCollectFile(t, filepath.Join(worktree, itemID+".txt"), "committed work for "+itemID+"\n")
	runGit(t, worktree, "add", itemID+".txt")
	runGit(t, worktree, "commit", "-qm", "work for "+itemID)
	head = runGit(t, worktree, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", itemPinPrefix+itemID, head)

	now := time.Now().UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if itemState != "" {
			if _, err := tx.Exec(
				`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
				itemID, itemID, StateInQueue, now, "",
			); err != nil {
				return err
			}
			if itemState != StateInQueue {
				if _, err := tx.Exec(
					`UPDATE items SET state = ? WHERE item_id = ?`,
					itemState, itemID,
				); err != nil {
					return err
				}
			}
		}
		laneState := run.LaneStateIdle
		var leaseRunID any
		if leased {
			laneState = run.LaneStateLeased
			leaseRunID = runID
		}
		if _, err := tx.Exec(
			`INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES(?,?,?,NULL)
			 ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state, run_id=excluded.run_id, leased_until=NULL`,
			itemID, laneState, leaseRunID,
		); err != nil {
			return err
		}
		if runID != "" {
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
				runID, itemID, itemID, "fixture", runState, now-1000, now, 1,
			); err != nil {
				return err
			}
		}
		return nil
	})
	return worktree, head
}

func TestStartupWorktreeSelfCleanupRemovesTerminalItems(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)

	wtLanded, _ := stageStartupCleanupWorktree(t, f, "item-landed", "", StateLanded, "run-landed", run.StateExited, false)
	wtClosed, _ := stageStartupCleanupWorktree(t, f, "item-closed", "", "closed", "run-closed", run.StateExited, false)
	wtResolved, _ := stageStartupCleanupWorktree(t, f, "item-resolved", "", "resolved-elsewhere", "run-resolved", run.StateExited, false)
	wtMissing, _ := stageStartupCleanupWorktree(t, f, "item-missing", "", "", "", "", false)

	// Already-unregistered terminal worktree directory exercises the os.RemoveAll fallback.
	wtUnreg := filepath.Join(f.laneRoot, "item-unregistered", WorktreeDir)
	writeCollectFile(t, filepath.Join(wtUnreg, "stale.txt"), "stale unregistered worktree\n")

	// Special dot-prefixed directories and pool lanes must be skipped.
	var protected []string
	for _, name := range []string{".rolling", ".replay", ".revert", ".disable", ".live", "lane-1"} {
		wt := filepath.Join(f.laneRoot, name, WorktreeDir)
		writeCollectFile(t, filepath.Join(wt, "keep.txt"), "keep\n")
		protected = append(protected, wt)
	}

	stats, err := l.startupWorktreeSelfCleanup(ctx)
	if err != nil {
		t.Fatalf("startupWorktreeSelfCleanup: %v", err)
	}
	if stats.RemovedTerminal != 5 || stats.RemovedCleanIdle != 0 || stats.KeptActive != 0 || stats.KeptDirty != 0 {
		t.Fatalf("stats = %+v, want RemovedTerminal=5 RemovedCleanIdle=0 KeptActive=0 KeptDirty=0", stats)
	}

	for _, gone := range []string{wtLanded, wtClosed, wtResolved, wtMissing, wtUnreg} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected terminal worktree %s to be removed, stat err=%v", gone, err)
		}
	}
	for _, kept := range protected {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected protected worktree %s to remain: %v", kept, err)
		}
	}

	wtList := runGit(t, f.root, "worktree", "list", "--porcelain")
	for _, gone := range []string{wtLanded, wtClosed, wtResolved, wtMissing} {
		if strings.Contains(wtList, gone) {
			t.Errorf("worktree %s still registered in git worktree list:\n%s", gone, wtList)
		}
	}

	wantLog := "loop: startup worktree self-cleanup: removed 5 terminal, 0 clean idle (kept 0 active, 0 dirty)"
	if !strings.Contains(reports.String(), wantLog) {
		t.Errorf("reports = %q, want substring %q", reports.String(), wantLog)
	}

	// Second sweep is idempotent.
	reports.Reset()
	stats2, err := l.startupWorktreeSelfCleanup(ctx)
	if err != nil {
		t.Fatalf("second startupWorktreeSelfCleanup: %v", err)
	}
	if stats2 != (startupWorktreeCleanupStats{}) {
		t.Fatalf("second sweep stats = %+v, want zero", stats2)
	}
}

func TestStartupWorktreeSelfCleanupRemovesCleanIdlePreservesBranchRef(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)

	wtQueue, headQueue := stageStartupCleanupWorktree(t, f, "item-clean-queue", "tillr/idle-queue", StateInQueue, "run-clean-queue", run.StateExited, false)
	wtBlocked, headBlocked := stageStartupCleanupWorktree(t, f, "item-clean-blocked", "tillr/idle-blocked", "blocked", "run-clean-blocked", run.StateExited, false)

	stats, err := l.startupWorktreeSelfCleanup(ctx)
	if err != nil {
		t.Fatalf("startupWorktreeSelfCleanup: %v", err)
	}
	if stats.RemovedTerminal != 0 || stats.RemovedCleanIdle != 2 || stats.KeptActive != 0 || stats.KeptDirty != 0 {
		t.Fatalf("stats = %+v, want RemovedCleanIdle=2", stats)
	}

	for _, gone := range []string{wtQueue, wtBlocked} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected clean idle worktree %s to be removed, stat err=%v", gone, err)
		}
	}

	// Branch refs and item pin refs must remain intact in .git.
	if got := runGit(t, f.root, "rev-parse", "refs/heads/tillr/idle-queue"); got != headQueue {
		t.Errorf("branch tillr/idle-queue = %s, want %s", got, headQueue)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/heads/tillr/idle-blocked"); got != headBlocked {
		t.Errorf("branch tillr/idle-blocked = %s, want %s", got, headBlocked)
	}
	if got := runGit(t, f.root, "rev-parse", itemPinPrefix+"item-clean-queue"); got != headQueue {
		t.Errorf("item pin item-clean-queue = %s, want %s", got, headQueue)
	}
	if got := runGit(t, f.root, "rev-parse", itemPinPrefix+"item-clean-blocked"); got != headBlocked {
		t.Errorf("item pin item-clean-blocked = %s, want %s", got, headBlocked)
	}

	wtList := runGit(t, f.root, "worktree", "list", "--porcelain")
	for _, gone := range []string{wtQueue, wtBlocked} {
		if strings.Contains(wtList, gone) {
			t.Errorf("clean idle worktree %s still registered in git worktree list:\n%s", gone, wtList)
		}
	}

	wantLog := "loop: startup worktree self-cleanup: removed 0 terminal, 2 clean idle (kept 0 active, 0 dirty)"
	if !strings.Contains(reports.String(), wantLog) {
		t.Errorf("reports = %q, want substring %q", reports.String(), wantLog)
	}
}

func TestStartupWorktreeSelfCleanupKeepsDirtyAndActiveWorktrees(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)

	wtDirtyUntracked, _ := stageStartupCleanupWorktree(t, f, "item-dirty-untracked", "tillr/dirty-untracked", StateInQueue, "run-dirty-1", run.StateExited, false)
	writeCollectFile(t, filepath.Join(wtDirtyUntracked, "wip.txt"), "uncommitted wip\n")

	wtDirtyModified, _ := stageStartupCleanupWorktree(t, f, "item-dirty-modified", "tillr/dirty-modified", "blocked", "run-dirty-2", run.StateExited, false)
	writeCollectFile(t, filepath.Join(wtDirtyModified, "item-dirty-modified.txt"), "modified tracked file\n")

	wtActiveLeased, _ := stageStartupCleanupWorktree(t, f, "item-active-leased", "tillr/active-leased", StateInQueue, "run-active-1", run.StateRunning, true)

	wtActiveInMem, _ := stageStartupCleanupWorktree(t, f, "item-active-inmem", "tillr/active-inmem", StateInQueue, "run-active-2", run.StateExited, false)
	l.activeItems = map[string]string{"item-active-inmem": "run-active-inmem"}

	stats, err := l.startupWorktreeSelfCleanup(ctx)
	if err != nil {
		t.Fatalf("startupWorktreeSelfCleanup: %v", err)
	}
	if stats.RemovedTerminal != 0 || stats.RemovedCleanIdle != 0 || stats.KeptActive != 2 || stats.KeptDirty != 2 {
		t.Fatalf("stats = %+v, want KeptActive=2 KeptDirty=2", stats)
	}

	for _, kept := range []string{wtDirtyUntracked, wtDirtyModified, wtActiveLeased, wtActiveInMem} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected worktree %s to be preserved: %v", kept, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(wtDirtyUntracked, "wip.txt")); err != nil || !bytes.Equal(data, []byte("uncommitted wip\n")) {
		t.Errorf("dirty untracked file lost or changed: data=%q err=%v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(wtDirtyModified, "item-dirty-modified.txt")); err != nil || !bytes.Equal(data, []byte("modified tracked file\n")) {
		t.Errorf("dirty modified file lost or changed: data=%q err=%v", data, err)
	}

	wantLog := "loop: startup worktree self-cleanup: removed 0 terminal, 0 clean idle (kept 2 active, 2 dirty)"
	if !strings.Contains(reports.String(), wantLog) {
		t.Errorf("reports = %q, want substring %q", reports.String(), wantLog)
	}
}

func TestStartupWorktreeSelfCleanupAndCollectPreserveLeasedWarmPoolSlot(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)

	writeCollectFile(t, filepath.Join(f.root, ".tillr.toml"), "[pool]\nenabled = true\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-qm", "enable warm pool")
	base := runGit(t, f.root, "rev-parse", "HEAD")

	pool := lanepool.NewWarmPool(lanepool.WarmPoolConfig{
		RepoRoot: f.root,
		LaneRoot: f.laneRoot,
		MaxSlots: 1,
		Getenv:   func(string) string { return "" },
	})
	defer func() {
		pool.DestroyIdle(ctx)
	}()
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		WarmPool: pool,
	}

	// Acquire a warm pool slot under <laneRoot>/.pool-lanes/slot-0 for an active live item.
	slot0, _, err := pool.Acquire(ctx, LaneBranch(f.laneRoot, "item-live"), base)
	if err != nil {
		t.Fatalf("pool.Acquire: %v", err)
	}
	liveDir := filepath.Join(f.laneRoot, "item-live")
	liveWT := filepath.Join(liveDir, WorktreeDir)
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, liveWT); err != nil {
		t.Fatal(err)
	}

	// Plant a terminal item whose stale symlink points at the same slot0.
	endedDir := filepath.Join(f.laneRoot, "item-ended")
	endedWT := filepath.Join(endedDir, WorktreeDir)
	if err := os.MkdirAll(endedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(slot0, endedWT); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, rec := range []struct {
			id, state, laneState, runID, runState string
		}{
			{"item-live", StateInQueue, run.LaneStateLeased, "run-live-1", run.StateRunning},
			{"item-ended", "closed", run.LaneStateIdle, "run-ended-1", run.StateExited},
		} {
			if _, err := tx.Exec(
				`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
				rec.id, rec.id, StateInQueue, now, "",
			); err != nil {
				return err
			}
			if rec.state != StateInQueue {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, rec.state, rec.id); err != nil {
					return err
				}
			}
			var leaseRun any
			if rec.laneState == run.LaneStateLeased {
				leaseRun = rec.runID
			}
			if _, err := tx.Exec(
				`INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES(?,?,?,NULL)
				 ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state, run_id=excluded.run_id, leased_until=NULL`,
				rec.id, rec.laneState, leaseRun,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
				rec.runID, rec.id, rec.id, "fixture", rec.runState, now-1000, now, 1,
			); err != nil {
				return err
			}
		}
		return nil
	})
	l.activeItems = map[string]string{"item-live": "run-live-1"}

	// 1. startupWorktreeSelfCleanup removes item-ended's symlink without touching slot0.
	stats, err := l.startupWorktreeSelfCleanup(ctx)
	if err != nil {
		t.Fatalf("startupWorktreeSelfCleanup: %v", err)
	}
	if stats.RemovedTerminal != 1 || stats.KeptActive != 1 {
		t.Fatalf("stats = %+v, want RemovedTerminal=1 KeptActive=1", stats)
	}
	if _, err := os.Lstat(endedWT); !os.IsNotExist(err) {
		t.Fatalf("expected ended symlink %s to be removed, err=%v", endedWT, err)
	}
	if _, err := os.Stat(filepath.Join(slot0, ".git")); err != nil {
		t.Fatalf("startupWorktreeSelfCleanup deleted leased slot %s: %v", slot0, err)
	}

	// 2. collectIdleWorktrees under a tiny disk budget must also never delete slot0.
	l.cfg.WorktreeDiskBudgetOverride = 1
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(filepath.Join(slot0, ".git")); err != nil {
		t.Fatalf("collectIdleWorktrees deleted leased slot %s: %v", slot0, err)
	}

	// 3. Post-run boundary snapshot sees the leased slot intact before release.
	resolved, err := filepath.EvalSymlinks(liveWT)
	if err != nil {
		t.Fatalf("EvalSymlinks(%s) before post-run boundary: %v", liveWT, err)
	}
	if resolved != slot0 {
		t.Fatalf("EvalSymlinks(%s) = %q, want %q", liveWT, resolved, slot0)
	}
	if _, err := l.snapshot(ctx, []string{liveWT}, nil); err != nil {
		t.Fatalf("post-run boundary snapshot failed on leased warm slot: %v", err)
	}

	// 4. After settle completes and item-live's symlink is removed, release returns slot0 cleanly.
	if err := l.deleteWorktreeAtPath(ctx, liveWT); err != nil {
		t.Fatalf("deleteWorktreeAtPath(liveWT): %v", err)
	}
	if pool.IsLeased(slot0) {
		t.Fatalf("expected slot0 to be unleased after post-settle deleteWorktreeAtPath")
	}
}

func TestStartupWorktreeSelfCleanupScansBothLanesAndItems(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)

	// Point LaneRoot at .tillr/items; startup cleanup must still scan BOTH
	// .tillr/lanes and .tillr/items.
	itemsRoot := filepath.Join(f.root, ".tillr", "items")
	lanesRoot := filepath.Join(f.root, ".tillr", "lanes")
	l.cfg.LaneRoot = itemsRoot

	stageAt := func(baseRoot, itemID, itemState, runID, runState string, leased, dirty, held bool) string {
		t.Helper()
		itemDir := filepath.Join(baseRoot, itemID)
		wt := filepath.Join(itemDir, WorktreeDir)
		if err := os.MkdirAll(itemDir, 0o755); err != nil {
			t.Fatal(err)
		}
		base := runGit(t, f.root, "rev-parse", "HEAD")
		runGit(t, f.root, "worktree", "add", "--detach", wt, base)
		if dirty {
			writeCollectFile(t, filepath.Join(wt, "wip.txt"), "uncommitted\n")
		}
		now := time.Now().UnixMilli()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
				itemID, itemID, StateInQueue, now, ""); err != nil {
				return err
			}
			if itemState != StateInQueue {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, itemState, itemID); err != nil {
					return err
				}
			}
			laneState := run.LaneStateIdle
			retention := "free"
			var leaseRun any
			if leased {
				laneState = run.LaneStateLeased
				retention = "leased"
				leaseRun = runID
			}
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id,leased_until) VALUES(?,?,?,?,NULL)
				ON CONFLICT(lane_id) DO UPDATE SET state=excluded.state, retention_state=excluded.retention_state, run_id=excluded.run_id`,
				itemID, laneState, retention, leaseRun); err != nil {
				return err
			}
			if runID != "" {
				if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,1)`,
					runID, itemID, itemID, "fixture", runState, now-1000, now); err != nil {
					return err
				}
			}
			if held {
				if _, err := tx.Exec(`INSERT INTO holds(hold_id,item_id,state,cause,authorized_mover,created_at,updated_at) VALUES(?,?,'active','owner-question','owner',?,?)`,
					"hold-"+itemID, itemID, now, now); err != nil {
					return err
				}
			}
			return nil
		})
		return wt
	}

	wtLanesTerminal := stageAt(lanesRoot, "item-lanes-landed", StateLanded, "run-1", run.StateExited, false, false, false)
	wtLanesCleanIdle := stageAt(lanesRoot, "item-lanes-idle", StateInQueue, "run-2", run.StateExited, false, false, false)
	wtLanesHeld := stageAt(lanesRoot, "item-lanes-held", StateInQueue, "run-3", run.StateExited, false, false, true)
	wtItemsCleanIdle := stageAt(itemsRoot, "item-items-idle", StateInQueue, "run-4", run.StateExited, false, false, false)
	wtItemsDirty := stageAt(itemsRoot, "item-items-dirty", StateInQueue, "run-5", run.StateExited, false, true, false)
	wtItemsLeased := stageAt(itemsRoot, "item-items-leased", StateInQueue, "run-6", run.StateRunning, true, false, false)

	stats, err := l.startupWorktreeSelfCleanup(ctx)
	if err != nil {
		t.Fatalf("startupWorktreeSelfCleanup: %v", err)
	}
	if stats.RemovedTerminal != 1 || stats.RemovedCleanIdle != 2 || stats.KeptActive != 2 || stats.KeptDirty != 1 {
		t.Fatalf("stats = %+v, want RemovedTerminal=1 RemovedCleanIdle=2 KeptActive=2 KeptDirty=1", stats)
	}

	for _, gone := range []string{wtLanesTerminal, wtLanesCleanIdle, wtItemsCleanIdle} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s to be reclaimed, stat err=%v", gone, err)
		}
	}
	for _, kept := range []string{wtLanesHeld, wtItemsDirty, wtItemsLeased} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected protected worktree %s to remain: %v", kept, err)
		}
	}
}
