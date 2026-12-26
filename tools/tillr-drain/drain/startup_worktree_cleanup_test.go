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
	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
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

func TestStartupWorktreeSelfCleanupStagesBeforeDeleteCompletes(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	wt, _ := stageStartupCleanupWorktree(t, f, "item-landed", "", StateLanded, "run-landed", run.StateExited, false)

	started := make(chan struct{})
	unblock := make(chan struct{})
	r := scratchclean.NewReaper(scratchclean.ReaperOptions{
		RemoveAll: func(ctx context.Context, path string) error {
			close(started)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-unblock:
			}
			return scratchclean.RemoveAllForceContext(ctx, path)
		},
	})
	l.endedLanes.reaper = r
	defer func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
		r.Close()
	}()

	done := make(chan error, 1)
	go func() {
		_, err := l.startupWorktreeSelfCleanup(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("startupWorktreeSelfCleanup: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("startup cleanup waited for recursive deletion")
	}
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Fatalf("startup cleanup left visible worktree: %v", err)
	}
	if listing := runGit(t, f.root, "worktree", "list", "--porcelain"); strings.Contains(listing, wt) {
		t.Fatalf("startup cleanup left git registration: %s", listing)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("background deletion did not start")
	}
	close(unblock)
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

func TestStartupWorktreeSelfCleanupProtectsNilRunRequestPendingLaneAndItem(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)

	const (
		itemID = "item-pending-without-request"
		laneID = "worker-pending-without-request"
	)
	wtItem, _ := stageStartupCleanupWorktree(t, f, itemID, "tillr/pending-item", StateInQueue, "", "", false)
	wtLane, _ := stageStartupCleanupWorktree(t, f, laneID, "tillr/pending-lane", StateInQueue, "", "", false)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, "pending-without-request", pendingWork{
			Decision: Decision{ItemID: itemID, LaneID: laneID},
		}, l.cfg.Now())
	})

	var stats startupWorktreeCleanupStats
	var err error
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				t.Fatalf("startupWorktreeSelfCleanup panicked with nil RunRequest: %v", recovered)
			}
		}()
		stats, err = l.startupWorktreeSelfCleanup(ctx)
	}()
	if err != nil {
		t.Fatalf("startupWorktreeSelfCleanup: %v", err)
	}
	if stats.KeptActive != 2 {
		t.Fatalf("stats = %+v, want both pending item and lane protected", stats)
	}
	for _, kept := range []string{wtItem, wtLane} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected nil-RunRequest pending worktree %s to remain protected: %v", kept, err)
		}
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

func TestStartupWorktreeSelfCleanupSweepsUnindexedOrphansAndTerminalScratch(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)

	// Run ReconcileLaneDirs once so the one-time lane_dirs_backfill marker is set.
	if err := lanepool.ReconcileLaneDirs(ctx, f.storePath, f.laneRoot); err != nil {
		t.Fatalf("ReconcileLaneDirs: %v", err)
	}

	// Create an unindexed NOT_IN_DB orphan directory after backfill with both worktree/ and scratch/.
	orphanDir := filepath.Join(f.laneRoot, "item-unindexed-orphan")
	orphanWT := filepath.Join(orphanDir, WorktreeDir)
	orphanScratch := filepath.Join(orphanDir, "scratch", "run-1")
	writeCollectFile(t, filepath.Join(orphanWT, "orphan.txt"), "orphan\n")
	writeCollectFile(t, filepath.Join(orphanScratch, "build.log"), "heavy scratch\n")

	// Create a landed item with scratch/ and an in-queue item with scratch/.
	wtLanded, _ := stageStartupCleanupWorktree(t, f, "item-landed-scratch", "", StateLanded, "run-ls", run.StateExited, false)
	landedScratch := filepath.Join(f.laneRoot, "item-landed-scratch", "scratch", "run-ls")
	writeCollectFile(t, filepath.Join(landedScratch, "temp.log"), "temp\n")

	wtQueued, _ := stageStartupCleanupWorktree(t, f, "item-queued-scratch", "tillr/qs", StateInQueue, "run-qs", run.StateExited, false)
	queuedScratch := filepath.Join(f.laneRoot, "item-queued-scratch", "scratch", "run-qs")
	writeCollectFile(t, filepath.Join(queuedScratch, "keep.log"), "keep\n")

	stats, err := l.startupWorktreeSelfCleanup(ctx)
	if err != nil {
		t.Fatalf("startupWorktreeSelfCleanup: %v", err)
	}
	if stats.RemovedTerminal != 2 || stats.RemovedCleanIdle != 1 {
		t.Fatalf("stats = %+v, want RemovedTerminal=2 RemovedCleanIdle=1", stats)
	}

	for _, gone := range []string{orphanWT, filepath.Join(orphanDir, "scratch"), wtLanded, filepath.Join(f.laneRoot, "item-landed-scratch", "scratch"), wtQueued} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s to be removed, stat err=%v", gone, err)
		}
	}
	if _, err := os.Stat(queuedScratch); err != nil {
		t.Errorf("expected in-queue scratch %s to be preserved: %v", queuedScratch, err)
	}
}
