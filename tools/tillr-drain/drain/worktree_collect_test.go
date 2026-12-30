package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/stagelaunch"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPeriodicDirGCReclaimsAbandonedDetachedSlot(t *testing.T) {
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)
	ephemeral := t.TempDir()
	l.cfg.GetEnv = func(key string) string {
		if key == detachedpool.EphemeralDirEnv {
			return ephemeral
		}
		return ""
	}

	parent := detachedpool.EphemeralDetachedRoot(f.root, ephemeral)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	slot := filepath.Join(parent, "slot-abandoned")
	if out, err := exec.Command("git", "-C", f.root, "worktree", "add", "--detach", "--force", slot, "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}
	lock := filepath.Join(parent, ".slot-abandoned.owner.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	l.runPeriodicDirGC(context.Background())

	if _, err := os.Stat(slot); !os.IsNotExist(err) {
		t.Fatalf("abandoned detached slot survived periodic GC: %v", err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("abandoned owner lease survived periodic GC: %v", err)
	}
	listed, err := exec.Command("git", "-C", f.root, "worktree", "list", "--porcelain").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(listed), slot) {
		t.Fatalf("abandoned slot registration survived periodic GC:\n%s", listed)
	}
	if got := reports.String(); !strings.Contains(got, "detached-slot recovery (periodic): reclaimed 1") {
		t.Fatalf("periodic recovery was not reported: %q", got)
	}

	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var raw []byte
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, detachedSlotRecoveryKind).Scan(&raw)
	}); err != nil {
		t.Fatal(err)
	}
	var recorded DetachedSlotRecovery
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.Trigger != "periodic" || len(recorded.Report.Reclaimed) != 1 || recorded.Report.Reclaimed[0].Path != slot {
		t.Fatalf("detached recovery event = %+v", recorded)
	}
}

func TestCollectIdleWorktreesUsesOneSnapshotReadForManyWorktrees(t *testing.T) {
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	for n := 0; n < 20; n++ {
		if err := os.MkdirAll(filepath.Join(f.laneRoot, fmt.Sprintf("item-orphan-%02d", n), "worktree"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var starts atomic.Int64
	hook := func() { starts.Add(1) }
	collectIdleWorktreesReadHook.Store(&hook)
	defer collectIdleWorktreesReadHook.Store(nil)

	if _, err := l.collectIdleWorktrees(context.Background()); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("read transaction starts = %d, want 1 for 20 item worktrees", got)
	}
}

func newWorktreeCollectTestLoop(t *testing.T, f refusalLoopFixture) (*Loop, *bytes.Buffer) {
	t.Helper()
	var reports bytes.Buffer
	l := &Loop{cfg: LoopConfig{
		Root:          f.root,
		Store:         f.storePath,
		LaneRoot:      f.laneRoot,
		Lanes:         []string{"lane-1"},
		ItemWorktrees: true,
		Report:        &reports,
		Now:           func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) },
	}}
	return l, &reports
}

// An unqueued item can retain a directory from an earlier run.
func stageFixtureIdleItemDir(t *testing.T, f refusalLoopFixture, itemID, runID string) (itemDir, worktree, scratch, durable, head string) {
	t.Helper()
	itemDir, worktree, scratch, durable, head = stageFixtureItemDir(t, f, itemID, runID)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='not-started' WHERE item_id=?`, itemID)
		return err
	})
	return
}

func TestWorktreeCollectImmediateOnOwnerAndItemWait(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeCountOverride = 10 // well above 3 items

	_, wtOwner, scOwner, _, headOwner := stageFixtureItemDir(t, f, "item-owner-wait", "run-owner-1")
	_, wtDep, scDep, _, headDep := stageFixtureItemDir(t, f, "item-dep-wait", "run-dep-1")
	_, wtWarm, scWarm, _, _ := stageFixtureItemDir(t, f, "item-warm", "run-warm-1")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on='{"waiter":"owner","reason":"needs ruling"}' WHERE item_id='item-owner-wait'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES('item-dep-wait', 'item-warm', 'blocked_by')`); err != nil {
			return err
		}
		return nil
	})

	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}

	// Both waiting items are collected immediately even though OnDisk <= countLimit.
	for _, p := range []string{wtOwner, scOwner, wtDep, scDep} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be collected, stat err=%v", p, err)
		}
	}
	// Warm idle item stays.
	for _, p := range []string{wtWarm, scWarm} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected warm item %s to remain: %v", p, err)
		}
	}
	// Pinned refs and run logs are kept.
	if got := runGit(t, f.root, "rev-parse", itemPinPrefix+"item-owner-wait"); got != headOwner {
		t.Fatalf("owner-wait pin = %s, want %s", got, headOwner)
	}
	if got := runGit(t, f.root, "rev-parse", itemPinPrefix+"item-dep-wait"); got != headDep {
		t.Fatalf("dep-wait pin = %s, want %s", got, headDep)
	}
	if _, err := os.Stat(filepath.Join(RunDir(f.root, "run-owner-1"), "run-owner-1.log")); err != nil {
		t.Fatalf("expected run log to remain: %v", err)
	}
	if snap.OnDisk != 1 {
		t.Fatalf("snap.OnDisk = %d, want 1", snap.OnDisk)
	}
}

func TestWorktreeCollectReclaimsEndedPendingBackendWindowRun(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-phantom")
	l, reports := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1
	const itemID = "item-phantom"
	const runID = "run-item-phantom-a3-n1"
	_, worktree, scratch, _, _ := stageFixtureItemDir(t, f, itemID, runID)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE runs SET state='exited', exit_code=-1, end_cause='signal', finished_at=? WHERE run_id=?`, l.cfg.Now().UnixMilli(), runID); err != nil {
			return err
		}
		d := Decision{ItemID: itemID, LaneID: itemID, Attempt: 3, Action: ActionDispatch, NodeIndex: 1,
			Workflow:   &Workflow{Stages: []WorkflowStage{{ID: "setup", Seat: "build"}, {ID: "build", Seat: "build"}}},
			RunRequest: &run.Request{ItemID: itemID, LaneID: itemID, RunID: runID, Backend: "fixture"}}
		if err := appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: d}, l.cfg.Now()); err != nil {
			return err
		}
		_, err := l.appendItemFaultTx(tx, ItemFault{
			ItemID: itemID, RunID: runID, LaneID: itemID, Reason: ReasonBackendWindow,
			Detail: "pi-build exited -1",
		})
		return err
	})

	inUse, err := l.isItemLaneInUseNow(ctx, itemID, itemID)
	if err != nil {
		t.Fatalf("isItemLaneInUseNow: %v", err)
	}
	if inUse {
		t.Fatal("ended run with a backend-window hold was reported in use")
	}
	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	for _, path := range []string{worktree, scratch} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("ended pending worktree survived collection at %s: %v (snapshot=%+v reports=%q)", path, err, snap, reports.String())
		}
	}
}

// An abandoned pending run releases its lane to the disk bound; below the bound the
// checkout stays warm for a retry, and a landed one stays until its landing is proven.
func TestWorktreeCollectKeepsEndedPendingRunsWarmBelowBudget(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1 << 30
	var worktrees []string
	for _, state := range []string{StateInQueue, StateLanded} {
		id := "item-ended-" + state
		runID := "run-" + id + "-a1-n1"
		_, worktree, _, _, _ := stageFixtureItemDir(t, f, id, runID)
		worktrees = append(worktrees, worktree)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE runs SET state='timed-out' WHERE run_id=?`, runID); err != nil {
				return err
			}
			d := Decision{ItemID: id, LaneID: id, Attempt: 1, Action: ActionDispatch,
				RunRequest: &run.Request{ItemID: id, LaneID: id, RunID: runID, Backend: "fixture"}}
			return appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: d}, l.cfg.Now())
		})
	}
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatal(err)
	}
	for _, worktree := range worktrees {
		if _, err := os.Stat(worktree); err != nil {
			t.Errorf("ended pending worktree collected below budget: %v\n%s", err, reports.String())
		}
	}
	l.cfg.WorktreeDiskBudgetOverride = 1
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatal(err)
	}
	for _, worktree := range worktrees {
		if _, err := os.Stat(worktree); !os.IsNotExist(err) {
			t.Errorf("ended pending worktree %s survived over budget: %v\n%s", worktree, err, reports.String())
		}
	}
}

// Overshoot reports restate disk usage and change no plan input, so byte drift under a
// held budget must not wake the scheduling pass that would trigger the next measurement.
func TestWorktreeBudgetOvershootDoesNotWakeIdleLoop(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1
	const itemID, runID = "item-held-bytes", "run-held-bytes-a1-n1"
	_, _, scratch, _, _ := stageFixtureItemDir(t, f, itemID, runID)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id=? WHERE lane_id=?`, runID, itemID)
		return err
	})
	before, err := l.readEventHeadSeq(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const rounds = 3
	for i := range rounds {
		writeCollectFile(t, filepath.Join(scratch, fmt.Sprintf("grow-%d", i)), strings.Repeat("x", 8192))
		worktreebudget.InvalidateLaneRoot(f.laneRoot)
		if _, err := l.collectIdleWorktrees(ctx); err != nil {
			t.Fatal(err)
		}
	}
	after, err := l.readEventHeadSeq(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND seq>?`, worktreeBudgetOvershootKind, before).Scan(&n)
	})
	if n != rounds {
		t.Fatalf("overshoot events = %d, want %d: byte drift must be reported for this test to mean anything", n, rounds)
	}
	if woke, err := l.hasNonTelemetryEventAfter(ctx, before); err != nil || woke {
		t.Errorf("overshoot reports woke the idle loop: woke=%v err=%v", woke, err)
	}
	if again, err := l.hasActionableEventsSince(ctx, before, after); err != nil || again {
		t.Errorf("overshoot reports asked for another settle pass: again=%v err=%v", again, err)
	}
}

func TestWorktreeCollectDefinitionSyncHoldReportsIdleAndReclaims(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-held")
	l, reports := newWorktreeCollectTestLoop(t, f)
	_, wt, _, _, head := stageFixtureItemDir(t, f, "item-held", "run-held")
	if err := l.holdItemFault(ctx, Candidate{
		ItemID: "item-held", LaneID: "item-held", RunID: "run-held",
	}, ReasonDefinitionSyncFailed, "bad definition"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}

	inUse, err := l.isItemLaneInUseNow(ctx, "item-held", "item-held")
	if err != nil {
		t.Fatalf("isItemLaneInUseNow: %v", err)
	}
	if inUse {
		t.Fatal("held definition-sync item reported in use")
	}

	// Keep another lane over budget so the overshoot payload remains observable
	// after the held worktree is reclaimed immediately as an owner wait.
	l.cfg.WorktreeDiskBudgetOverride = 1
	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("held idle worktree was not collected, stat err=%v", err)
	}
	if usage, ok := snap.Items["item-held"]; ok && (usage.HasWorktree || usage.TotalBytes > 0) {
		t.Fatalf("held item remains in worktree snapshot: %+v", usage)
	}
	for _, entry := range snap.LargestWorktrees {
		if entry.ItemID == "item-held" {
			t.Fatalf("held item remains in largest_worktrees: %+v", entry)
		}
	}
	if got := runGit(t, f.root, "rev-parse", itemPinPrefix+"item-held"); got != head {
		t.Fatalf("item pin = %s, want retained %s", got, head)
	}
	if !strings.Contains(reports.String(), "worktree disk budget overshoot") {
		t.Fatalf("expected an overshoot report from the remaining lane: %s", reports.String())
	}
	if strings.Contains(reports.String(), "item-held/worktree") {
		t.Fatalf("overshoot reported the reclaimed held worktree: %s", reports.String())
	}
}

func TestWorktreeCollectLRUOnDiskBoundNotCount(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeCountOverride = 2                      // deprecated: must not collect anything
	l.cfg.WorktreeDiskBudgetOverride = 100 * 1024 * 1024 // 100 MiB (won't bind yet)

	_, wtOldest, scOldest, _, headOldest := stageFixtureIdleItemDir(t, f, "item-1-oldest", "run-1")
	_, wtMiddle, _, _, _ := stageFixtureIdleItemDir(t, f, "item-2-middle", "run-2")
	_, wtNewest, _, _, _ := stageFixtureIdleItemDir(t, f, "item-3-newest", "run-3")

	now := time.Now().UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-1'`, now-30000); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-2'`, now-20000); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-3'`, now-10000); err != nil {
			return err
		}
		return nil
	})

	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (count only): %v", err)
	}
	if snap.OnDisk != 3 {
		t.Fatalf("snap.OnDisk = %d, want 3 (a worktree count never collects)", snap.OnDisk)
	}
	for _, wt := range []string{wtOldest, wtMiddle, wtNewest} {
		if _, err := os.Stat(wt); err != nil {
			t.Fatalf("expected worktree %s to remain under a count bound: %v", wt, err)
		}
	}

	// Now tighten disk budget so the oldest and middle are collected by the disk bound.
	oldBytes := snap.Items["item-1-oldest"].TotalBytes
	newBytes := snap.Items["item-3-newest"].TotalBytes
	if newBytes > oldBytes {
		writeCollectFile(t, filepath.Join(scOldest, "size-pad.bin"), strings.Repeat("p", int(newBytes-oldBytes)))
		oldBytes = newBytes
	} else if oldBytes > newBytes {
		writeCollectFile(t, filepath.Join(f.laneRoot, "item-3-newest", "scratch", "run-3", "size-pad.bin"), strings.Repeat("p", int(oldBytes-newBytes)))
	}
	writeCollectFile(t, filepath.Join(f.laneRoot, "item-2-middle", "scratch", "run-2", "big.bin"), strings.Repeat("x", 64*1024))
	l.cfg.WorktreeCountOverride = 10
	l.cfg.WorktreeDiskBudgetOverride = oldBytes + 1

	snap, err = l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (disk bound): %v", err)
	}
	if _, err := os.Stat(wtMiddle); !os.IsNotExist(err) {
		t.Fatalf("expected middle worktree to be collected on disk bound, stat err=%v", err)
	}
	if _, err := os.Stat(wtOldest); !os.IsNotExist(err) {
		t.Fatalf("expected oldest equal-sized worktree to be collected on disk bound, stat err=%v", err)
	}
	if _, err := os.Stat(scOldest); !os.IsNotExist(err) {
		t.Fatalf("expected oldest scratch to be collected, stat err=%v", err)
	}
	if got := runGit(t, f.root, "rev-parse", itemPinPrefix+"item-1-oldest"); got != headOldest {
		t.Fatalf("oldest pin = %s, want %s", got, headOldest)
	}
	if _, err := os.Stat(wtNewest); err != nil {
		t.Fatalf("expected newest worktree to remain: %v", err)
	}
	if snap.OnDisk != 1 {
		t.Fatalf("snap.OnDisk after disk bound = %d, want 1", snap.OnDisk)
	}
}

func TestWorktreeCollectEvictsOlderEqualSizedLaneFirst(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1 << 30

	_, oldWorktree, oldScratch, _, _ := stageFixtureIdleItemDir(t, f, "item-tie-old", "run-tie-old")
	_, newWorktree, newScratch, _, _ := stageFixtureIdleItemDir(t, f, "item-tie-new", "run-tie-new")

	now := time.Now().UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-tie-old'`, now-20000); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-tie-new'`, now-10000)
		return err
	})

	initial, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (measure): %v", err)
	}
	oldBytes := initial.Items["item-tie-old"].TotalBytes
	newBytes := initial.Items["item-tie-new"].TotalBytes
	if newBytes > oldBytes {
		writeCollectFile(t, filepath.Join(oldScratch, "size-pad.bin"), strings.Repeat("p", int(newBytes-oldBytes)))
	} else if oldBytes > newBytes {
		writeCollectFile(t, filepath.Join(newScratch, "size-pad.bin"), strings.Repeat("p", int(oldBytes-newBytes)))
	}
	worktreebudget.InvalidateLaneRoot(f.laneRoot)

	initial, err = l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (equal-size measure): %v", err)
	}
	oldBytes = initial.Items["item-tie-old"].TotalBytes
	newBytes = initial.Items["item-tie-new"].TotalBytes
	if oldBytes != newBytes || oldBytes == 0 {
		t.Fatalf("tie fixture bytes: old=%d new=%d, want one equal positive size", oldBytes, newBytes)
	}
	l.cfg.WorktreeDiskBudgetOverride = oldBytes

	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (over budget): %v", err)
	}
	if _, err := os.Stat(oldWorktree); !os.IsNotExist(err) {
		t.Fatalf("older equal-sized lane survived, stat err=%v", err)
	}
	if _, err := os.Stat(newWorktree); err != nil {
		t.Fatalf("newer equal-sized lane was evicted: %v", err)
	}
	if snap.TotalBytes > l.cfg.WorktreeDiskBudgetOverride {
		t.Fatalf("tie eviction left %d bytes over budget %d", snap.TotalBytes, l.cfg.WorktreeDiskBudgetOverride)
	}
}

func TestWorktreeCollectEvictsLargestSettledScratchFirst(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1 << 30

	_, bigWorktree, _, _, _ := stageFixtureIdleItemDir(t, f, "item-large-idle", "run-large")
	writeCollectFile(t, filepath.Join(bigWorktree, "large.bin"), strings.Repeat("l", 1*1024*1024))

	parentDir, _, _, _, _ := stageFixtureItemDir(t, f, "item-split-parent", "run-split-settled")
	settledLane := "lane_closing-item-split-parent-1"
	settledDir := filepath.Join(f.laneRoot, settledLane)
	if err := os.Rename(parentDir, settledDir); err != nil {
		t.Fatal(err)
	}
	settledScratch := filepath.Join(settledDir, "scratch", "run-split-settled")
	writeCollectFile(t, filepath.Join(settledScratch, "largest.bin"), strings.Repeat("s", 2*1024*1024))

	var tinyScratch []string
	for i := 0; i < 5; i++ {
		runID := fmt.Sprintf("run-ended-tiny-%d", i)
		p := filepath.Join(f.laneRoot, "lane-1", "scratch", runID)
		writeCollectFile(t, filepath.Join(p, "tiny.bin"), strings.Repeat("t", 64*1024))
		tinyScratch = append(tinyScratch, p)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,'item-large-idle','lane-1','fixture',?,?,?,?)`, runID, run.StateExited, 1, int64(i+2), i+2)
			return err
		})
	}

	initial, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (measure): %v", err)
	}
	l.cfg.WorktreeDiskBudgetOverride = initial.TotalBytes - 1536*1024
	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (overshoot): %v", err)
	}
	if snap.TotalBytes > l.cfg.WorktreeDiskBudgetOverride {
		t.Fatalf("single pass left %d bytes over budget %d", snap.TotalBytes, l.cfg.WorktreeDiskBudgetOverride)
	}
	if _, err := os.Stat(settledScratch); !os.IsNotExist(err) {
		t.Fatalf("expected largest settled split-closing scratch to be evicted, stat err=%v", err)
	}
	if _, err := os.Stat(bigWorktree); err != nil {
		t.Fatalf("expected smaller idle item worktree to remain after largest eviction: %v", err)
	}
	for _, p := range tinyScratch {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected older tiny scratch %s to remain: %v", p, err)
		}
	}
}

func TestWorktreeCollectDoesNotDoubleCountLaneScratch(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1 << 30

	_, worktree, _, _, _ := stageFixtureIdleItemDir(t, f, "item-overlap", "run-new")
	oldScratch := filepath.Join(f.laneRoot, "item-overlap", "scratch", "run-old")
	writeCollectFile(t, filepath.Join(oldScratch, "old.bin"), strings.Repeat("o", 512*1024))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES('run-old','item-overlap','item-overlap','fixture',?,?,?,?)`, run.StateExited, 1, 2, 0)
		return err
	})

	initial, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (measure): %v", err)
	}
	l.cfg.WorktreeDiskBudgetOverride = initial.TotalBytes - 256*1024
	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (overshoot): %v", err)
	}
	if snap.TotalBytes > l.cfg.WorktreeDiskBudgetOverride {
		t.Fatalf("overlapping lane and scratch accounting left overshoot: %d > %d", snap.TotalBytes, l.cfg.WorktreeDiskBudgetOverride)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Fatalf("expected whole idle lane collection, stat err=%v", err)
	}
	if _, err := os.Stat(oldScratch); !os.IsNotExist(err) {
		t.Fatalf("overlapping old scratch survived lane collection, stat err=%v", err)
	}
	fresh, err := worktreebudget.MeasureLaneRoot(f.laneRoot, nil)
	if err != nil {
		t.Fatalf("fresh physical measurement: %v", err)
	}
	if snap.TotalBytes != fresh.TotalBytes {
		t.Fatalf("returned overlap total = %d, fresh physical total = %d", snap.TotalBytes, fresh.TotalBytes)
	}
}

func TestWorktreeCollectProtectsPreservedLockedAndActiveSplitClosing(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1

	_, preservedWorktree, preservedScratch, _, _ := stageFixtureItemDir(t, f, "item-preserved", "run-preserved")
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-preserved", RunID: "run-preserved", LaneID: "item-preserved"}, ReasonPreserveFailed, "keep for inspection"); err != nil {
		t.Fatal(err)
	}
	_, lockedWorktree, lockedScratch, _, _ := stageFixtureItemDir(t, f, "item-locked", "run-locked")
	unlock, acquired, err := stagelaunch.AcquireStageLock(l.lanePath("item-locked"))
	if err != nil || !acquired {
		t.Fatalf("AcquireStageLock: acquired=%v err=%v", acquired, err)
	}
	defer unlock()

	activeSplitLane := "lane_run-split-active"
	activeSplitDir := filepath.Join(f.laneRoot, activeSplitLane)
	activeSplitScratch := filepath.Join(activeSplitDir, "scratch", "run-split-active")
	writeCollectFile(t, filepath.Join(activeSplitScratch, "active.bin"), strings.Repeat("a", 4096))
	l.mu.Lock()
	l.splitClosing.active = map[string]bool{"run-split-active": true}
	l.mu.Unlock()

	_, eligibleWorktree, _, _, _ := stageFixtureIdleItemDir(t, f, "item-eligible", "run-eligible")
	writeCollectFile(t, filepath.Join(eligibleWorktree, "eligible.bin"), strings.Repeat("e", 8192))

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	for _, p := range []string{preservedWorktree, preservedScratch, lockedWorktree, lockedScratch, activeSplitDir, activeSplitScratch} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("protected path %s was removed: %v", p, err)
		}
	}
	if _, err := os.Stat(eligibleWorktree); !os.IsNotExist(err) {
		t.Fatalf("eligible idle worktree should be evicted around protected lanes, stat err=%v", err)
	}
}

func TestWorktreeCollectProtectsInUseInterruptedAndReportsOvershoot(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeCountOverride = 1
	l.cfg.WorktreeDiskBudgetOverride = 100 // 100 bytes: guaranteed overshoot

	_, wtInUse, scInUse, _, _ := stageFixtureItemDir(t, f, "item-in-use", "run-inuse")
	_, wtPaused, scPaused, _, _ := stageFixtureIdleItemDir(t, f, "item-paused", "run-paused")
	_, wtInterrupted, scInterrupted, _, _ := stageFixtureIdleItemDir(t, f, "item-interrupted", "run-interrupted")
	_, wtIdle, _, _, _ := stageFixtureIdleItemDir(t, f, "item-idle", "run-idle")

	writeCollectFile(t, filepath.Join(scInUse, "huge.bin"), strings.Repeat("a", 4096))

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id='run-inuse' WHERE lane_id='item-in-use'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET state=?, finished_at=0, event_seq=0 WHERE run_id='run-paused'`, run.StatePaused); err != nil {
			return err
		}
		// Leave the node completed so this exercises the interrupted run
		// projection independently of a busy node or a queued item.
		_, err := tx.Exec(`UPDATE runs SET state=? WHERE run_id='run-interrupted'`, run.StateInterrupted)
		return err
	})

	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(wtInUse); err != nil {
		t.Fatalf("in-use worktree must not be collected: %v", err)
	}
	if _, err := os.Stat(scInUse); err != nil {
		t.Fatalf("in-use scratch must not be collected: %v", err)
	}
	for _, path := range []string{wtPaused, scPaused, wtInterrupted, scInterrupted} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("paused or interrupted run path %s must not be collected: %v", path, err)
		}
	}
	for _, id := range []string{"item-paused", "item-interrupted"} {
		if !snap.Items[id].InUse {
			t.Errorf("%s must be counted in use while the run can resume", id)
		}
	}
	if _, err := os.Stat(wtIdle); !os.IsNotExist(err) {
		t.Fatalf("idle worktree should have been collected, stat err=%v", err)
	}
	if snap.TotalBytes <= l.cfg.WorktreeDiskBudgetOverride {
		t.Fatalf("expected overshoot TotalBytes > %d, got %d", l.cfg.WorktreeDiskBudgetOverride, snap.TotalBytes)
	}
	if !strings.Contains(reports.String(), "worktree disk budget overshoot") || !strings.Contains(reports.String(), "run-inuse") {
		t.Fatalf("expected overshoot report naming largest scratch dir, got:\n%s", reports.String())
	}
}

func TestWorktreeCollectUnremovableDirRetriesWithoutFailingItem(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeCountOverride = 10

	_, wtBlocked, scBlocked, _, _ := stageFixtureItemDir(t, f, "item-unremovable", "run-unrem")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on='{"waiter":"owner"}' WHERE item_id='item-unremovable'`)
		return err
	})

	// Simulate an unremovable scratch directory via l.cfg.RemoveEndedDir.
	scratchRoot := filepath.Dir(scBlocked)
	l.cfg.RemoveEndedDir = func(path string) error {
		if path == scratchRoot {
			return errors.New("simulated busy directory")
		}
		return nil
	}

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees pass 1: %v", err)
	}
	// Worktree was removed, scratch could not be removed.
	if _, err := os.Stat(wtBlocked); !os.IsNotExist(err) {
		t.Fatalf("expected worktree to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(scBlocked); err != nil {
		t.Fatalf("expected unremovable scratch to still exist: %v", err)
	}

	// Clear hook and retry: next collection cleans it up.
	l.cfg.RemoveEndedDir = nil
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees pass 2: %v", err)
	}
	if _, err := os.Stat(scBlocked); !os.IsNotExist(err) {
		t.Fatalf("expected scratch to be removed on retry, stat err=%v", err)
	}
}

func TestWorktreeBoundsFollowSavedScaleTargetAndLiveScale(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	if err := Scale(ctx, f.storePath, 10); err != nil {
		t.Fatalf("Scale(10): %v", err)
	}

	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.Lanes = []string{"lane-1", "lane-2"} // default when started without --lanes
	l.cfg.LiveScale = true
	l.cfg.ExplicitLanes = nil
	l.cfg.Now = time.Now

	if err := l.resolveStartupLaneCount(ctx, false); err != nil {
		t.Fatalf("resolveStartupLaneCount: %v", err)
	}
	t.Cleanup(l.endSession)

	checkBudgetMatchesWhy := func(wantAgents int) {
		t.Helper()
		snap, err := l.collectIdleWorktrees(ctx)
		if err != nil {
			t.Fatalf("collectIdleWorktrees: %v", err)
		}
		var bounds settings.Worktrees
		wantBudget := bounds.EffectiveDiskBudgetBytes(wantAgents)
		wantCount := 0 // no count bound: only the disk check limits worktrees
		if snap.DiskBudgetBytes != wantBudget || snap.CountLimit != wantCount {
			t.Fatalf("loop bounds = (%d, %d), want (%d, %d) for %d agents",
				snap.CountLimit, snap.DiskBudgetBytes, wantCount, wantBudget, wantAgents)
		}

		cmd := exec.CommandContext(ctx, "go", "run", "..", "why", "--root", f.root, "--store", f.storePath, "--json")
		cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("drain why --json failed: %v\n%s", err, out)
		}
		var parsed struct {
			WhyAnswer
		}
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal why json: %v\n%s", err, out)
		}
		if parsed.Worktrees == nil {
			t.Fatalf("why json missing worktrees:\n%s", out)
		}
		if snap.DiskBudgetBytes != parsed.Worktrees.DiskBudgetBytes {
			t.Fatalf("loop DiskBudgetBytes = %d, why DiskBudgetBytes = %d (want %d)",
				snap.DiskBudgetBytes, parsed.Worktrees.DiskBudgetBytes, wantBudget)
		}
		if snap.CountLimit != parsed.Worktrees.CountLimit {
			t.Fatalf("loop CountLimit = %d, why CountLimit = %d (want %d)",
				snap.CountLimit, parsed.Worktrees.CountLimit, wantCount)
		}
	}

	checkBudgetMatchesWhy(10)

	// Live scale change updates both the loop's budget and what why sees.
	if err := Scale(ctx, f.storePath, 6); err != nil {
		t.Fatalf("Scale(6): %v", err)
	}
	if err := l.refreshLaneCount(ctx, false); err != nil {
		t.Fatalf("refreshLaneCount: %v", err)
	}
	if err := l.refreshSession(ctx, time.Now().Add(PassInterval)); err != nil {
		t.Fatalf("refreshSession: %v", err)
	}
	checkBudgetMatchesWhy(6)
}

func TestWorktreeCollectOvershootDedupesUnchangedAndRecordsChange(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeCountOverride = 10
	l.cfg.WorktreeDiskBudgetOverride = 100

	_, _, scInUse, _, _ := stageFixtureItemDir(t, f, "item-overshoot", "run-overshoot-1")
	writeCollectFile(t, filepath.Join(scInUse, "data.bin"), strings.Repeat("x", 4096))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id='run-overshoot-1' WHERE lane_id='item-overshoot'`)
		return err
	})

	overshootEventCount := func() int {
		t.Helper()
		var n int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, worktreeBudgetOvershootKind).Scan(&n)
		})
		return n
	}

	overshootClearedCount := func() int {
		t.Helper()
		var n int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, worktreeBudgetOvershootClearedKind).Scan(&n)
		})
		return n
	}

	// Three passes with unchanged overshoot facts record exactly one event and one report line.
	for pass := 1; pass <= 3; pass++ {
		if _, err := l.collectIdleWorktrees(ctx); err != nil {
			t.Fatalf("collectIdleWorktrees pass %d: %v", pass, err)
		}
	}
	if got := overshootEventCount(); got != 1 {
		t.Fatalf("overshoot events after 3 unchanged passes = %d, want 1", got)
	}
	if got := strings.Count(reports.String(), "worktree disk budget overshoot"); got != 1 {
		t.Fatalf("overshoot report lines after 3 unchanged passes = %d, want 1:\n%s", got, reports.String())
	}

	// A fresh measurement after explicit invalidation reports changed bytes once.
	writeCollectFile(t, filepath.Join(scInUse, "more.bin"), strings.Repeat("y", 4096))
	worktreebudget.InvalidateLaneRoot(f.laneRoot)
	for pass := 1; pass <= 2; pass++ {
		if _, err := l.collectIdleWorktrees(ctx); err != nil {
			t.Fatalf("collectIdleWorktrees changed pass %d: %v", pass, err)
		}
	}
	if got := overshootEventCount(); got != 2 {
		t.Fatalf("overshoot events after changed overshoot = %d, want 2", got)
	}

	// Clearing the overshoot records one cleared event and resets dedupe so a later recurrence is recorded again.
	l.cfg.WorktreeDiskBudgetOverride = 100 * 1024 * 1024
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees cleared: %v", err)
	}
	if got := overshootEventCount(); got != 2 {
		t.Fatalf("overshoot events after clearing = %d, want 2", got)
	}
	if got := overshootClearedCount(); got != 1 {
		t.Fatalf("overshoot cleared events after clearing = %d, want 1", got)
	}
	// A second pass while still under budget records no duplicate cleared event.
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees cleared second pass: %v", err)
	}
	if got := overshootClearedCount(); got != 1 {
		t.Fatalf("overshoot cleared events after second under-budget pass = %d, want 1", got)
	}
	l.cfg.WorktreeDiskBudgetOverride = 100
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees recurred: %v", err)
	}
	if got := overshootEventCount(); got != 3 {
		t.Fatalf("overshoot events after recurrence = %d, want 3", got)
	}
}

func TestWorktreeCollectPoolLaneEndedRunScratch(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.WorktreeCountOverride = 10
	l.cfg.WorktreeDiskBudgetOverride = 32 * 1024 // 32 KiB: forces LRU collection of large ended pool scratch

	laneDir := filepath.Join(f.laneRoot, "lane-1")
	poolWorktree := filepath.Join(laneDir, WorktreeDir)
	if _, err := os.Stat(poolWorktree); err != nil {
		t.Fatalf("fixture missing pool worktree: %v", err)
	}

	endedInQueueDir := filepath.Join(laneDir, "durable", "run-pool-inqueue")
	endedWaitingDir := filepath.Join(laneDir, "durable", "run-pool-waiting")
	orphanedDir := filepath.Join(laneDir, "durable", "run-pool-orphaned")
	pausedDir := filepath.Join(laneDir, "durable", "run-pool-paused")

	writeCollectFile(t, filepath.Join(endedInQueueDir, "big.bin"), strings.Repeat("a", 64*1024))
	writeCollectFile(t, filepath.Join(endedInQueueDir, landingOfferFile), `{"call_id":"call-pool-1","result":"done"}`+"\n")
	writeCollectFile(t, filepath.Join(endedWaitingDir, "wait.bin"), strings.Repeat("b", 1024))
	writeCollectFile(t, filepath.Join(orphanedDir, "orphan.bin"), strings.Repeat("c", 1024))
	writeCollectFile(t, filepath.Join(pausedDir, "paused.bin"), strings.Repeat("d", 1024))

	now := time.Now().UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id,state) VALUES('lane-1','idle')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES('item-pool-inqueue','inqueue',?,?, '')`, StateInQueue, now); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,waiting_on,updated_at,seat) VALUES('item-pool-waiting','waiting',?,'{"waiter":"owner"}',?, '')`, StateInQueue, now); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-pool-waiting'`, StateBlocked); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES('item-pool-paused','paused',?,?, '')`, StateInQueue, now); err != nil {
			return err
		}
		for _, r := range []struct {
			runID, itemID, state string
			finishedAt           int64
		}{
			{"run-pool-inqueue", "item-pool-inqueue", run.StateExited, now - 86400_000},
			{"run-pool-waiting", "item-pool-waiting", run.StateExited, now - 86400_000},
			{"run-pool-paused", "item-pool-paused", run.StatePaused, 0},
		} {
			if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
				r.runID, r.itemID, "lane-1", "fixture", r.state, now-90000_000, r.finishedAt, 1); err != nil {
				return err
			}
		}
		return nil
	})

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}

	// Ended runs (waiting, orphaned, and over-budget in-queue) under lane-1/durable are collected.
	for _, gone := range []string{endedWaitingDir, orphanedDir, endedInQueueDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected ended pool scratch %s to be collected, stat err=%v", gone, err)
		}
	}
	// Interrupted (paused) run scratch and the pool lane worktree are preserved.
	for _, kept := range []string{pausedDir, poolWorktree} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s to remain: %v", kept, err)
		}
	}
	// Drain-reader files from collected pool scratch are preserved in RunDir.
	if _, err := os.Stat(filepath.Join(RunDir(f.root, "run-pool-inqueue"), landingOfferFile)); err != nil {
		t.Errorf("expected %s to be preserved in RunDir: %v", landingOfferFile, err)
	}
}

func TestWorktreeCollectInUseItemEndedRunScratchOverBudget(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeCountOverride = 10
	l.cfg.WorktreeDiskBudgetOverride = 100 * 1024 * 1024 // 100 MiB: under budget initially

	itemID := "item-running"
	_, wtRunning, scAttempt3, _, _ := stageFixtureItemDir(t, f, itemID, "run-attempt-3")
	itemDir := filepath.Dir(wtRunning)
	scAttempt1 := filepath.Join(itemDir, "scratch", "run-attempt-1")
	scAttempt2Paused := filepath.Join(itemDir, "durable", "run-attempt-2-paused")

	writeCollectFile(t, filepath.Join(scAttempt1, "big.bin"), strings.Repeat("a", 64*1024))
	writeCollectFile(t, filepath.Join(scAttempt1, landingOfferFile), `{"call_id":"call-1","result":"done"}`+"\n")
	writeCollectFile(t, filepath.Join(scAttempt2Paused, "paused.bin"), strings.Repeat("b", 1024))
	writeCollectFile(t, filepath.Join(scAttempt3, "live.bin"), strings.Repeat("c", 1024))

	now := time.Now().UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id='run-attempt-3' WHERE lane_id=?`, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET state='running', finished_at=0 WHERE run_id='run-attempt-3'`); err != nil {
			return err
		}
		for _, r := range []struct {
			runID, state string
			finishedAt   int64
		}{
			{"run-attempt-1", run.StateExited, now - 60_000},
			{"run-attempt-2-paused", run.StatePaused, 0},
		} {
			if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
				r.runID, itemID, itemID, "fixture", r.state, now-120_000, r.finishedAt, 1); err != nil {
				return err
			}
		}
		return nil
	})

	// Under budget: ended run's scratch is retained.
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees (under budget): %v", err)
	}
	if _, err := os.Stat(scAttempt1); err != nil {
		t.Fatalf("expected ended run scratch %s to remain under budget: %v", scAttempt1, err)
	}

	// Tighten disk budget so total lane size exceeds the budget.
	l.cfg.WorktreeDiskBudgetOverride = 32 * 1024 // 32 KiB
	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (over budget): %v", err)
	}
	if _, err := os.Stat(scAttempt1); !os.IsNotExist(err) {
		t.Errorf("expected ended run scratch %s to be collected when over budget, stat err=%v", scAttempt1, err)
	}
	for _, kept := range []string{wtRunning, scAttempt3, scAttempt2Paused} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s to remain: %v", kept, err)
		}
	}
	if _, err := os.Stat(filepath.Join(RunDir(f.root, "run-attempt-1"), landingOfferFile)); err != nil {
		t.Errorf("expected %s to be preserved in RunDir: %v", landingOfferFile, err)
	}
	if snap.TotalBytes > l.cfg.WorktreeDiskBudgetOverride {
		t.Errorf("expected TotalBytes <= %d after collecting ended scratch, got %d", l.cfg.WorktreeDiskBudgetOverride, snap.TotalBytes)
	}
}

func TestWorktreeOvershootNamesLargestWorktreeAndHoldState(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 4 * 1024

	const itemID, runID = "item-big-idle", "run-big-idle-1"
	_, worktree, scratch, _, _ := stageFixtureIdleItemDir(t, f, itemID, runID)
	writeCollectFile(t, filepath.Join(worktree, "build-out", "artifact.bin"), strings.Repeat("w", 16*1024))
	writeCollectFile(t, filepath.Join(scratch, "small.log"), strings.Repeat("s", 100))

	assertPlannerHold := func(snap worktreebudget.Snapshot, want bool) {
		t.Helper()
		p := planner{Tick: Pass{ItemWorktrees: true, WorktreeSnapshot: &snap}}
		if bound, _ := p.WorktreeBoundReached("item-other"); bound != want {
			t.Fatalf("planner disk hold = %v, want %v", bound, want)
		}
	}
	assertOvershoot := func(inUse bool, holdMessage, pathState string) {
		t.Helper()
		reports.Reset()
		snap, err := l.collectIdleWorktrees(ctx)
		if err != nil {
			t.Fatalf("collectIdleWorktrees (%s): %v", pathState, err)
		}
		if snap.TotalBytes <= snap.DiskBudgetBytes || snap.OnDisk != 1 {
			t.Fatalf("expected one worktree over budget, got %+v", snap)
		}
		for _, want := range []struct {
			path string
			min  int64
			dirs []worktreebudget.DirBytes
		}{
			{worktree, 16 * 1024, snap.LargestWorktrees},
			{scratch, 100, snap.LargestScratch},
		} {
			if _, err := os.Stat(want.path); err != nil {
				t.Fatalf("overshoot path %s should remain on disk: %v", want.path, err)
			}
			if len(want.dirs) == 0 || want.dirs[0].Path != want.path || want.dirs[0].Bytes < want.min || want.dirs[0].InUse != inUse {
				t.Fatalf("expected %s as largest %s path, got %+v", want.path, pathState, want.dirs)
			}
			text := fmt.Sprintf("%s (%s, %s)", want.path, worktreebudget.FormatBytes(want.dirs[0].Bytes), pathState)
			if !strings.Contains(reports.String(), text) {
				t.Fatalf("overshoot report missing %q:\n%s", text, reports.String())
			}
		}
		for _, want := range []string{"worktree disk budget overshoot:", holdMessage, "idle-worktree LRU collection", "tillr drain dispose-ended"} {
			if !strings.Contains(reports.String(), want) {
				t.Fatalf("overshoot report missing %q:\n%s", want, reports.String())
			}
		}

		var payload WorktreeBudgetOvershoot
		fixtureRead(t, f, func(r *store.Reader) error {
			var raw string
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, worktreeBudgetOvershootKind).Scan(&raw); err != nil {
				return err
			}
			return json.Unmarshal([]byte(raw), &payload)
		})
		if payload.HoldingNewWorktrees != inUse || payload.TotalBytes != snap.TotalBytes || payload.DiskBudgetBytes != snap.DiskBudgetBytes ||
			!slices.Equal(payload.LargestWorktrees, snap.LargestWorktrees) || !slices.Equal(payload.LargestScratch, snap.LargestScratch) {
			t.Fatalf("%s overshoot payload does not match snapshot: payload=%+v snapshot=%+v", pathState, payload, snap)
		}
		assertPlannerHold(snap, inUse)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id=? WHERE lane_id=?`, runID, itemID)
		return err
	})
	assertOvershoot(true, "holding new worktrees at disk bound", "in use")

	// Release the lease with the stage lock held. The checkout becomes idle,
	// but collection must wait for the stage lock to be released.
	lockFile, err := os.OpenFile(worktree+".stage.lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL WHERE lane_id=?`, itemID)
		return err
	})
	assertOvershoot(false, "not holding new worktrees (idle worktrees available)", "idle")

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees after unlock: %v", err)
	}
	for _, path := range []string{worktree, scratch} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unlocked path %s was not collected: stat err=%v", path, err)
		}
	}
	if snap.TotalBytes >= snap.DiskBudgetBytes || snap.OnDisk != 0 || len(snap.LargestWorktrees) != 0 || len(snap.LargestScratch) != 0 {
		t.Fatalf("snapshot still shows collected paths after unlock: %+v", snap)
	}
	assertPlannerHold(snap, false)
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, worktreeBudgetOvershootClearedKind).Scan(&raw); err != nil {
			return err
		}
		var cleared WorktreeBudgetOvershootCleared
		if err := json.Unmarshal([]byte(raw), &cleared); err != nil {
			return err
		}
		if cleared.TotalBytes != snap.TotalBytes || cleared.DiskBudgetBytes != snap.DiskBudgetBytes {
			t.Fatalf("overshoot-cleared payload does not match snapshot: payload=%+v snapshot=%+v", cleared, snap)
		}
		return nil
	})
}

func TestSettleActorsBeforeDrainedDetectsWorktreeSnapshotUnblock(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-next")
	l.cfg.ItemWorktrees = true
	l.cfg.WorktreeCountOverride = 1

	// Put an idle worktree on disk (within CountLimit=1, so collection deletes nothing
	// and emits no store event) while the cached snapshot still reports Idle=0, OnDisk=1.
	wtDir := filepath.Join(f.laneRoot, "item-done", "worktree")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	l.actors.SetCachedWorktreeSnapshot(worktreebudget.Snapshot{
		OnDisk:     1,
		InUse:      1,
		Idle:       0,
		CountLimit: 1,
		Items:      map[string]worktreebudget.ItemUsage{},
	})

	changed, err := l.settleActorsBeforeDrained(ctx, &LoopResult{})
	if err != nil {
		t.Fatalf("settleActorsBeforeDrained: %v", err)
	}
	if !changed {
		t.Fatalf("settleActorsBeforeDrained returned changed=false, want true when stale worktree-bound snapshot unblocks")
	}
	snap := l.cachedWorktreeSnapshot()
	if snap == nil || snap.Idle != 1 {
		t.Fatalf("cached snapshot after settle = %+v, want Idle=1", snap)
	}
}

func TestWorktreeCollectSkipsLanePlannedInCurrentPass(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1

	_, plannedWorktree, _, _, _ := stageFixtureItemDir(t, f, "item-planned", "run-planned")
	_, evictableWorktree, _, _, _ := stageFixtureIdleItemDir(t, f, "item-evictable", "run-evictable")
	protected := map[string]bool{}
	l.protectPlannedWorktrees(protected, []plannedApplication{{decision: Decision{
		Action: ActionDispatch, ItemID: "item-planned", LaneID: "item-planned",
	}}})
	defer l.releasePlannedWorktrees(protected)

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(plannedWorktree); err != nil {
		t.Fatalf("planned worktree was collected: %v", err)
	}
	if _, err := os.Stat(evictableWorktree); !os.IsNotExist(err) {
		t.Fatalf("ordinary idle worktree was not collected, stat err=%v", err)
	}
	if got, err := l.isItemLaneInUseNow(ctx, "item-planned", "item-planned"); err != nil || !got {
		t.Fatalf("planned lane in use = %v, %v; want true, nil", got, err)
	}
}

func TestPassInterlocksPlanningAndLaneCollection(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	worktree := l.laneTarget("item-a")
	runGit(t, f.root, "worktree", "add", "--detach", worktree, "HEAD")
	l.cfg.WorktreeDiskBudgetOverride = 1
	var report bytes.Buffer
	l.cfg.Report = &report

	// Have GC act on a stale idle candidate while the pass reads its ready item.
	// GC must wait for the reservations, without taking the dispatch claim stripe.
	collected := make(chan bool, 1)
	started := false
	hook := func() {
		if l.endedLanes.planCollectionMu.TryLock() {
			l.endedLanes.planCollectionMu.Unlock()
			t.Error("planning read ran outside the collection interlock")
		}
		if !started {
			started = true
			go func() {
				collected <- l.collectOneIdleWorktree(ctx, idleWorktreeCandidate{
					itemID: "item-a", laneID: "item-a", itemState: "not-started", waitReason: "lru-bound",
				})
			}()
		}
	}
	readPassPlansReadStarted.Store(&hook)
	defer readPassPlansReadStarted.Store(nil)
	var result LoopResult
	if _, err := l.pass(ctx, &result); err != nil {
		t.Fatal(err)
	}
	if !started || <-collected || result.Dispatched != 1 || l.dispatchDeclines.Load() != 0 {
		t.Fatalf("collection interfered with the ready dispatch: dispatches=%d declines=%d\n%s", result.Dispatched, l.dispatchDeclines.Load(), report.String())
	}
}

func TestWorktreeCollectPrioritizesTerminalLanesOverLargerIdleLanes(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	_, ready, readyScratch, _, _ := stageFixtureItemDir(t, f, "item-ready", "run-ready-a1-n1")
	_, idle, idleScratch, _, _ := stageFixtureIdleItemDir(t, f, "item-idle", "run-idle-a1-n1")
	_, landed, _, _, _ := stageFixtureItemDir(t, f, "defect-landed", "run-defect-landed-a1-n1")
	writeCollectFile(t, filepath.Join(readyScratch, "large.bin"), strings.Repeat("r", 128*1024))
	writeCollectFile(t, filepath.Join(idleScratch, "large.bin"), strings.Repeat("i", 64*1024))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='defect-landed'`)
		return err
	})
	l.cfg.WorktreeDiskBudgetOverride = 1 << 30
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(landed); err != nil {
		t.Fatalf("unproven landed checkout was not retained below budget: %v", err)
	}

	var ended []string
	for _, state := range []string{"closed", "resolved-elsewhere"} {
		id := "defect-" + state
		runID := "run-" + id + "-a1-n1"
		_, wt, _, _, _ := stageFixtureItemDir(t, f, id, runID)
		ended = append(ended, wt)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := l.appendItemFaultTx(tx, ItemFault{ItemID: id, LaneID: id, RunID: runID, Reason: ReasonPreserveFailed, Detail: "stale preserve hold"}); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE runs SET state='interrupted' WHERE run_id=?`, runID); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, id)
			return err
		})
	}
	before, err := worktreebudget.MeasureLaneRoot(f.laneRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	l.cfg.WorktreeDiskBudgetOverride = before.Items["item-idle"].TotalBytes + before.Items["item-ready"].TotalBytes + before.Items["defect-landed"].TotalBytes/2
	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, wt := range append(ended, landed) {
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Errorf("terminal worktree %s remained: %v", wt, err)
		}
	}
	for _, wt := range []string{ready, idle} {
		if _, err := os.Stat(wt); err != nil {
			t.Errorf("nonterminal worktree %s collected ahead of a terminal one: %v", wt, err)
		}
	}
	if snap.TotalBytes > l.cfg.WorktreeDiskBudgetOverride {
		t.Errorf("disk remains over budget: %d > %d", snap.TotalBytes, l.cfg.WorktreeDiskBudgetOverride)
	}
}

func TestWorktreeCollectSkipsPendingBetweenNodeContinuationAndRebase(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1 // always over the disk bound, so LRU collection runs

	// 1. Held lane with a pending between-node continuation held on stage-failed
	// (even with pendingWork marked Done, as after an unlaunched claim retraction).
	dirStageFailed, wtStageFailed, _, _, _ := stageFixtureItemDir(t, f, "item-stage-failed-cont", "run-sf-a4-n3")
	// 2. Idle lane with an actionable trunk-green.json between-node rebase target.
	dirTrunkGreen, wtTrunkGreen, _, _, _ := stageFixtureIdleItemDir(t, f, "item-trunk-green-rebase", "run-tg-a1-n1")
	// 3. Ordinary idle lane that should be evicted first under LRU pressure.
	_, wtEvictable, _, _, _ := stageFixtureIdleItemDir(t, f, "item-lru-evictable", "run-evict-1")

	baseSHA := runGit(t, f.root, "rev-parse", "HEAD")
	writeCollectFile(t, filepath.Join(dirTrunkGreen, ItemBaseSHAFile), baseSHA+"\n")
	tgRaw, err := json.Marshal(trunkgreen.Status{
		Seq:           1,
		State:         trunkgreen.StateGreenAdvanced,
		StagedBaseSHA: baseSHA,
		TargetSHA:     strings.Repeat("a", 40),
		UpdatedAt:     "2026-12-03T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	writeCollectFile(t, filepath.Join(dirTrunkGreen, trunkgreen.FileName), string(tgRaw))
	_ = dirStageFailed

	now := time.Now().UnixMilli()
	wf := &Workflow{
		Name: "scout-build", Version: 1,
		Stages: []WorkflowStage{
			{ID: "scout", Seat: "scout", Kind: "agent", Access: "read-only"},
			{ID: "build", Seat: "build", Kind: "agent", Access: "write"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// Make the two protected lanes older than item-lru-evictable so LRU would
		// target them first if they were eligible.
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-sf-a4-n3'`, now-30000); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-tg-a1-n1'`, now-20000); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-evict-1'`, now-10000); err != nil {
			return err
		}
		// Record a retracted/examined continuation at NodeIndex 1 and a stage-failed hold.
		d := Decision{
			ItemID:    "item-stage-failed-cont",
			LaneID:    "item-stage-failed-cont",
			Attempt:   5,
			Workflow:  wf,
			NodeIndex: 1,
			RunRequest: &run.Request{
				ItemID: "item-stage-failed-cont",
				LaneID: "item-stage-failed-cont",
				RunID:  "run-sf-a5-n2",
			},
		}
		if err := appendEffect(tx, dispatchStartedKind, "run-sf-a5-n2", pendingWork{Decision: d, Done: true}, time.Now().UTC()); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, "run-sf-a5-n2", struct{}{}, time.Now().UTC()); err != nil {
			return err
		}
		_, err := l.appendItemFaultTx(tx, ItemFault{
			ItemID: "item-stage-failed-cont",
			RunID:  "run-sf-a5-n2",
			LaneID: "item-stage-failed-cont",
			Reason: ReasonStageFailed,
			Detail: "between-node rebase: merge conflict",
		})
		return err
	})

	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(wtStageFailed); err != nil {
		t.Fatalf("expected stage-failed continuation worktree %s to be preserved: %v", wtStageFailed, err)
	}
	if _, err := os.Stat(wtTrunkGreen); err != nil {
		t.Fatalf("expected actionable trunk-green worktree %s to be preserved: %v", wtTrunkGreen, err)
	}
	if _, err := os.Stat(wtEvictable); !os.IsNotExist(err) {
		t.Fatalf("expected ordinary idle worktree %s to be collected under the disk bound, stat err=%v", wtEvictable, err)
	}
	if snap.OnDisk != 2 {
		t.Fatalf("snap.OnDisk = %d, want 2", snap.OnDisk)
	}
	for _, id := range []string{"item-stage-failed-cont", "item-trunk-green-rebase"} {
		inUse, err := l.isItemLaneInUseNow(ctx, id, id)
		if err != nil || !inUse {
			t.Fatalf("isItemLaneInUseNow(%q) = (%v, %v), want (true, nil)", id, inUse, err)
		}
	}

	// Negative control: once trunk-green.json is already applied (TargetSHA == itemBase)
	// item-trunk-green-rebase becomes LRU-collectable under the disk bound.
	writeCollectFile(t, filepath.Join(dirTrunkGreen, ItemBaseSHAFile), strings.Repeat("a", 40)+"\n")
	snap, err = l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees (after rebase applied): %v", err)
	}
	if _, err := os.Stat(wtTrunkGreen); !os.IsNotExist(err) {
		t.Fatalf("expected applied trunk-green worktree %s to be collected, stat err=%v", wtTrunkGreen, err)
	}
	if _, err := os.Stat(wtStageFailed); err != nil {
		t.Fatalf("expected stage-failed continuation worktree %s to remain preserved: %v", wtStageFailed, err)
	}
	if snap.OnDisk != 1 {
		t.Fatalf("snap.OnDisk = %d, want 1", snap.OnDisk)
	}
}

func TestWorktreeCollectReclaimsTerminalWithInterruptedRunsAndClearsOvershoot(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)

	// Stage 4 items:
	// 1. item-landed: landed (unproven), with a historical interrupted run, large scratch,
	//    and a per-node worktree + scratch under nodes/build-1/.
	// 2. item-closed: closed, with a historical paused run and stale quota_pauses row.
	// 3. item-parked: in-queue with an icebox (parked) hold decision.
	// 4. item-leased: actively leased worktree that must NEVER be reclaimed.
	dirLanded, wtLanded, scLanded, _, _ := stageFixtureItemDir(t, f, "item-landed", "run-landed-2")
	_, wtClosed, scClosed, _, _ := stageFixtureItemDir(t, f, "item-closed", "run-closed-2")
	_, wtParked, scParked, _, _ := stageFixtureItemDir(t, f, "item-parked", "run-parked-1")
	_, wtLeased, scLeased, _, _ := stageFixtureItemDir(t, f, "item-leased", "run-leased-1")

	// Add a per-node git worktree and per-node scratch under item-landed/nodes/build-1/.
	nodeDir := filepath.Join(dirLanded, "nodes", "build-1")
	nodeWT := filepath.Join(nodeDir, "worktree")
	nodeScratch := filepath.Join(nodeDir, "scratch", "run-landed-1")
	if err := os.MkdirAll(nodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "add", "--detach", nodeWT, "HEAD")
	writeCollectFile(t, filepath.Join(nodeScratch, "node.bin"), strings.Repeat("n", 32*1024))
	writeCollectFile(t, filepath.Join(scLanded, "landed.bin"), strings.Repeat("l", 64*1024))

	now := time.Now().UnixMilli()
	parkedPayload, err := json.Marshal(Decision{ItemID: "item-parked", Action: ActionHold, Reason: "icebox"})
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// item-landed: landed + historical interrupted run from attempt 1.
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-landed'`, StateLanded); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES('run-landed-1','item-landed','item-landed','fixture',?,?,?,1)`,
			run.StateInterrupted, now-40000, now-35000); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-landed',0,'build','run-landed-1','interrupted')`); err != nil {
			return err
		}

		// item-closed: closed + historical paused run + stale quota_pauses row.
		if _, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-closed'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES('run-closed-1','item-closed','item-closed','fixture',?,?,?,1)`,
			run.StatePaused, now-50000, 0); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO quota_pauses(run_id,item_id,lane_id,backend,state,paused_at) VALUES('run-closed-1','item-closed','item-closed','fixture','waiting',?)`, now); err != nil {
			return err
		}

		// item-parked: icebox hold decision.
		if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?,?,'item','item-parked',?)`,
			now, DecisionKind, string(parkedPayload)); err != nil {
			return err
		}

		// item-leased: actively leased.
		if _, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id='run-leased-1' WHERE lane_id='item-leased'`); err != nil {
			return err
		}
		return nil
	})

	// Measure the leased item's size so we set a budget that is above the leased item alone
	// but well below the total with item-landed's scratch + node worktree.
	leasedSnap, err := worktreebudget.MeasureLaneRoot(f.laneRoot, map[string]bool{"item-leased": true})
	if err != nil {
		t.Fatal(err)
	}
	leasedBytes := leasedSnap.Items["item-leased"].TotalBytes
	budget := leasedBytes + 16*1024
	if leasedSnap.TotalBytes <= budget {
		t.Fatalf("test setup error: total %d should exceed budget %d", leasedSnap.TotalBytes, budget)
	}
	l.cfg.WorktreeDiskBudgetOverride = budget

	// Seed an active overshoot so clearing it emits drain.worktree-budget-overshoot-cleared.
	l.endedLanes.lastOvershoot = `{"total_bytes":999999}`

	l.runWorktreeCollection(ctx)

	// Terminal (landed, closed) and parked unleased worktrees/scratch/nodes must be reclaimed.
	for _, gone := range []string{wtLanded, scLanded, nodeWT, nodeScratch, wtClosed, scClosed, wtParked, scParked} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be reclaimed, stat err=%v", gone, err)
		}
	}
	// Active/leased worktree and scratch must NEVER be reclaimed.
	for _, kept := range []string{wtLeased, scLeased} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("leased item %s must not be reclaimed: %v", kept, err)
		}
	}

	snap := l.cachedWorktreeSnapshot()
	if snap == nil {
		t.Fatalf("expected cached worktree snapshot")
	}
	if snap.TotalBytes > budget {
		t.Fatalf("snap.TotalBytes = %d, want <= %d after reclamation", snap.TotalBytes, budget)
	}
	if snap.OnDisk != 1 || snap.InUse != 1 || snap.Idle != 0 {
		t.Fatalf("unexpected snapshot counts after reclamation: OnDisk=%d InUse=%d Idle=%d", snap.OnDisk, snap.InUse, snap.Idle)
	}

	var clearedCount int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ?`, worktreeBudgetOvershootClearedKind).Scan(&clearedCount)
	})
	if clearedCount != 1 {
		t.Fatalf("overshoot-cleared event count = %d, want 1", clearedCount)
	}
}

func TestCollectIdleWorktreesScansLiveRunWorkersAtMostOnce(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 100 * 1024 * 1024 // 100 MiB

	// Stage 6 item worktrees (each with scratch) and mark 2 blocked-on-owner so
	// the first sweep both scans all 6 and collects 2.
	for i := range 6 {
		itemID := fmt.Sprintf("item-scan-%02d", i)
		runID := fmt.Sprintf("run-scan-%02d", i)
		stageFixtureItemDir(t, f, itemID, runID)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{"item-scan-00", "item-scan-01"} {
			if _, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on='{"waiter":"owner","reason":"wait"}' WHERE item_id=?`, id); err != nil {
				return err
			}
		}
		return nil
	})

	var calls atomic.Int64
	l.cfg.LiveRunWorkers = func(path, id string, here *LoopOwner) ([]*runFaceOwner, error) {
		calls.Add(1)
		return nil, nil
	}

	worktreebudget.InvalidateLaneRoot(f.laneRoot)
	walksBefore := worktreebudget.DefaultCacheWalks()

	snap1, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees sweep 1: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("liveRunWorkers calls in sweep 1 (6 worktrees, 2 collected) = %d, want 1", got)
	}
	if snap1.OnDisk != 4 {
		t.Fatalf("sweep 1 OnDisk = %d, want 4", snap1.OnDisk)
	}
	// Sweep 1 walked before collection and re-walked after collection (2 walks).
	walksAfter1 := worktreebudget.DefaultCacheWalks()
	if walksAfter1-walksBefore != 2 {
		t.Fatalf("sweep 1 MeasureLaneRoot walks = %d, want 2 (initial + post-reclaim)", walksAfter1-walksBefore)
	}

	// Sweep 2 with 4 unchanged idle worktrees must scan LiveRunWorkers at most once
	// and reuse the cached MeasureLaneRoot snapshot (0 new walks).
	calls.Store(0)
	snap2, err := l.collectIdleWorktrees(ctx)
	if err != nil {
		t.Fatalf("collectIdleWorktrees sweep 2: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("liveRunWorkers calls in sweep 2 (4 worktrees, 0 collected) = %d, want 1", got)
	}
	if snap2.OnDisk != 4 {
		t.Fatalf("sweep 2 OnDisk = %d, want 4", snap2.OnDisk)
	}
	if got := worktreebudget.DefaultCacheWalks() - walksAfter1; got != 0 {
		t.Fatalf("sweep 2 MeasureLaneRoot walks = %d, want 0 (cached)", got)
	}
}

func TestReadItemFaultsCacheInvalidatesOnHoldAndClear(t *testing.T) {
	f := newRefusalLoopFixture(t)

	appendFault := func(kind, itemID, reason, detail string) {
		t.Helper()
		raw, err := json.Marshal(ItemFault{ItemID: itemID, RunID: "run-1", Reason: reason, Detail: detail})
		if err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, ?, 'item', ?, ?)`, kind, itemID, string(raw))
			return err
		})
	}

	readFaults := func() map[string]ItemFault {
		t.Helper()
		var out map[string]ItemFault
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			out, err = ReadItemFaults(r)
			return err
		})
		return out
	}

	if got := readFaults(); len(got) != 0 {
		t.Fatalf("initial ReadItemFaults = %+v, want empty", got)
	}
	appendFault(itemFaultKind, "item-a", ReasonSettleFailed, "unsettled")
	got := readFaults()
	if len(got) != 1 || got["item-a"].Reason != ReasonSettleFailed {
		t.Fatalf("after hold ReadItemFaults = %+v, want item-a settle-failed", got)
	}
	// Repeat read hits cache and returns identical active fault.
	got2 := readFaults()
	if len(got2) != 1 || got2["item-a"].Detail != "unsettled" {
		t.Fatalf("cached ReadItemFaults = %+v, want item-a unsettled", got2)
	}
	// Clearing invalidates/updates cache immediately.
	appendFault(itemFaultClearedKind, "item-a", ReasonSettleFailed, "")
	if got3 := readFaults(); len(got3) != 0 {
		t.Fatalf("after clear ReadItemFaults = %+v, want empty", got3)
	}
}

func BenchmarkCollectIdleWorktreesSteadyState(b *testing.B) {
	ctx := context.Background()
	tmp := b.TempDir()
	root := filepath.Join(tmp, "repo")
	laneRoot := filepath.Join(tmp, "lanes")
	storePath := filepath.Join(tmp, "state.db")
	if err := os.MkdirAll(root, 0o755); err != nil {
		b.Fatal(err)
	}
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()

	payload := []byte(strings.Repeat("x", 128))
	for i := range 6 {
		itemID := fmt.Sprintf("item-bench-%02d", i)
		wt := filepath.Join(laneRoot, itemID, "worktree", "pkg")
		sc := filepath.Join(laneRoot, itemID, "scratch", fmt.Sprintf("run-bench-%02d", i))
		if err := os.MkdirAll(wt, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.MkdirAll(sc, 0o755); err != nil {
			b.Fatal(err)
		}
		for j := range 50 {
			if err := os.WriteFile(filepath.Join(wt, fmt.Sprintf("f-%02d.go", j)), payload, 0o644); err != nil {
				b.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(sc, "out.log"), payload, 0o644); err != nil {
			b.Fatal(err)
		}
	}

	l := &Loop{cfg: LoopConfig{
		Root:                       root,
		Store:                      storePath,
		LaneRoot:                   laneRoot,
		Lanes:                      []string{"lane-1"},
		ItemWorktrees:              true,
		WorktreeDiskBudgetOverride: 100 * 1024 * 1024,
		Now:                        func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
	}}

	// Warm the MeasureLaneRoot cache once.
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		b.Fatalf("warmup collectIdleWorktrees: %v", err)
	}

	b.ResetTimer()
	for b.Loop() {
		if _, err := l.collectIdleWorktrees(ctx); err != nil {
			b.Fatalf("collectIdleWorktrees: %v", err)
		}
	}
}

func TestPeriodicDirGCReportsIncompleteProcessProbeOnce(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("marked process detection uses Linux /proc")
	}
	f := newRefusalLoopFixture(t)
	lanes := []string{filepath.Join(f.laneRoot, "item-a"), filepath.Join(f.laneRoot, "item-b")}
	for _, dir := range lanes {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		old := time.Unix(1, 0)
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, stage := range []string{"owner", "scan", "cwd"} {
		t.Run(stage, func(t *testing.T) {
			l, reports := newWorktreeCollectTestLoop(t, f)
			failure := errors.New("fixture " + stage + " failed")
			l.cfg.CurrentLoopOwner = func() (*LoopOwner, error) {
				if stage == "owner" {
					return nil, failure
				}
				return &LoopOwner{}, nil
			}
			l.cfg.LiveRunWorkers = func(string, string, *LoopOwner) ([]*runFaceOwner, error) {
				if stage == "scan" {
					return nil, failure
				}
				return []*runFaceOwner{{}}, nil
			}
			l.cfg.ProcessInCheckout = func(*runFaceOwner, string) (bool, error) { return false, failure }
			l.runPeriodicDirGC(context.Background())
			if strings.Count(reports.String(), failure.Error()) != 1 {
				t.Fatalf("want one probe error, got %s", reports)
			}
			for _, dir := range lanes {
				if _, err := os.Stat(dir); err != nil {
					t.Fatalf("gc removed %s after probe failure: %v", dir, err)
				}
			}
		})
	}
}

// TestWorktreeCollectKeepsUnfinishedAttemptScratchUnderLRUBound reproduces TILLR-452: a design
// seat's n1 (conflict-answer) run finishes and its scratch holds the split and amendment
// statements, then the lane is over the disk bound before n2 (check) is dispatched and lands. The
// lru-bound collector must keep the unfinished attempt's predecessor scratch (D-WBE6).
func TestWorktreeCollectKeepsUnfinishedAttemptScratchUnderLRUBound(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1 // always over the disk bound, so LRU collection runs

	const item = "item-tillr-452-n2-pending"
	_, _, scN1, durableN1, _ := stageFixtureItemDir(t, f, item, "run-cn-a2-n1")
	writeCollectFile(t, filepath.Join(durableN1, splitStatementFile), "{\"split\":true}\n")
	writeCollectFile(t, filepath.Join(scN1, splitStatementFile), "{\"split\":true}\n")

	wf := &Workflow{Name: "conflict-answer", Version: 1, Stages: []WorkflowStage{
		{ID: "answer", Seat: "design", Kind: "agent", Access: "write"},
		{ID: "check", Seat: "check", Kind: "agent", Access: "read-only"},
	}}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='not-started' WHERE item_id=?`, item); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id='run-cn-a2-n1'`, time.Now().UnixMilli()-30000); err != nil {
			return err
		}
		d := Decision{
			ItemID:      item,
			LaneID:      item,
			Attempt:     2,
			Workflow:    wf,
			NodeIndex:   1,
			AnswerRunID: "run-cn-a2-n1",
			RunRequest:  &run.Request{ItemID: item, LaneID: item, RunID: "run-cn-a2-n2"},
		}
		return appendEffect(tx, nodeAdvancedKind, "run-cn-a2-n2", pendingWork{Decision: d, ParentRunID: "run-cn-a2-n1", Ready: true}, time.Now().UTC())
	})

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(scN1); err != nil {
		t.Fatalf("n1 scratch of the unfinished attempt was collected under lru-bound: %v", err)
	}
	if _, err := os.Stat(filepath.Join(scN1, splitStatementFile)); err != nil {
		t.Fatalf("split-statement.json was lost with the n1 scratch: %v", err)
	}
	inUse, err := l.isItemLaneInUseNow(ctx, item, item)
	if err != nil {
		t.Fatalf("isItemLaneInUseNow: %v", err)
	}
	if !inUse {
		t.Errorf("item with an unfinished attempt awaiting n2 must be in use under lru-bound")
	}

	// The independent per-run scratch GC must receive the same predecessor protection. Make the
	// directory old enough that age expiry would remove it if n1 were not in activeRuns.
	old := l.cfg.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(scN1, old, old); err != nil {
		t.Fatal(err)
	}
	activeRuns := map[string]bool{}
	if err := l.protectAttemptScratchRuns(ctx, activeRuns); err != nil {
		t.Fatal(err)
	}
	if _, err := dirgc.SweepLaneScratch(ctx, dirgc.ScratchSweepOptions{
		Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, ActiveRuns: activeRuns,
		RetainAge: 24 * time.Hour, Now: l.cfg.Now(), RemoveDir: os.RemoveAll,
	}); err != nil {
		t.Fatalf("scratch GC: %v", err)
	}
	if _, err := os.Stat(filepath.Join(scN1, splitStatementFile)); err != nil {
		t.Fatalf("scratch GC lost n1 split input: %v", err)
	}
}

// TestWorktreeCollectPreservesObstacleScratchEvidence reproduces TILLR-475: an exited tooling
// obstacle leaves nested, reusable evidence in its run scratch while the item waits on the hold.
// Neither lru-bound whole-lane collection nor age-based per-run scratch GC may delete it.
func TestGCObstacleProjectionUsesColdIncrementalAndSteadyStateReads(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	const itemID = "item-gc-obstacle-cache"
	const firstRunID = "run-gc-obstacle-cache-a1-n1"
	stageFixtureItemDir(t, f, itemID, firstRunID)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = ?`, itemID); err != nil {
			return err
		}
		at := l.cfg.Now().UTC()
		for i := 0; i < 256; i++ {
			id := fmt.Sprintf("removed-item-%03d", i)
			hold := obstacles.NewHold(id, "run-"+id, ObstacleTooling, nil, nil, "", nil)
			if err := appendEffectOn(tx, obstacles.HeldKind, "item", id, hold, at); err != nil {
				return err
			}
		}
		hold := obstacles.NewHold(itemID, firstRunID, ObstacleTooling, map[string]string{
			"COMMAND": "check gc cache", "EVIDENCE": "cold", "DETAIL": "cold",
		}, nil, "", nil)
		return appendEffectOn(tx, obstacles.HeldKind, "item", itemID, hold, at)
	})

	protect := func() (map[string]bool, int64, error) {
		s, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			return nil, 0, err
		}
		defer s.Close()
		var protected map[string]bool
		before := store.EventRowsRead()
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			declared, err := definition.ForReader(r)
			if err != nil {
				return err
			}
			protected, err = protectUnfinishedAttemptRunsIn(r, l, declared.Parsed,
				map[string]*pendingWork{}, map[string]*pendingWork{}, map[string]bool{}, nil, nil)
			return err
		})
		return protected, store.EventRowsRead() - before, err
	}

	protected, coldRows, err := protect()
	if err != nil {
		t.Fatalf("cold protectUnfinishedAttemptRunsIn: %v", err)
	}
	if !protected[itemID] {
		t.Fatal("cold obstacle hold did not protect its active item")
	}
	if coldRows < 256 {
		t.Fatalf("cold obstacle read = %d rows, want full historical seed", coldRows)
	}

	protected, steadyRows, err := protect()
	if err != nil {
		t.Fatalf("steady protectUnfinishedAttemptRunsIn: %v", err)
	}
	if !protected[itemID] {
		t.Fatal("steady obstacle cache changed the active projection")
	}
	if steadyRows != 0 {
		t.Fatalf("unchanged GC tick read %d event rows, want 0", steadyRows)
	}

	const secondRunID = "run-gc-obstacle-cache-a1-n2"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		hold := obstacles.NewHold(itemID, secondRunID, ObstacleTooling, map[string]string{
			"COMMAND": "check gc delta", "EVIDENCE": "incremental", "DETAIL": "incremental",
		}, nil, "", nil)
		return appendEffectOn(tx, obstacles.HeldKind, "item", itemID, hold, l.cfg.Now().UTC())
	})
	protected, deltaRows, err := protect()
	if err != nil {
		t.Fatalf("incremental protectUnfinishedAttemptRunsIn: %v", err)
	}
	if !protected[itemID] {
		t.Fatal("incremental obstacle hold did not protect its active item")
	}
	if deltaRows != 1 {
		t.Fatalf("one appended obstacle event read %d rows, want 1", deltaRows)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, obstacles.ClearedKind, "item", itemID, obstacles.ClearPayload{
			ItemID: itemID, RunID: secondRunID,
		}, l.cfg.Now().UTC())
	})
	protected, clearRows, err := protect()
	if err != nil {
		t.Fatalf("cleared protectUnfinishedAttemptRunsIn: %v", err)
	}
	if protected[itemID] {
		t.Fatal("cleared obstacle hold still protected its item")
	}
	if clearRows != 1 {
		t.Fatalf("one appended obstacle clear read %d rows, want 1", clearRows)
	}
}

func TestWorktreeCollectPreservesObstacleScratchEvidence(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1

	const itemID = "item-tillr-475-obstacle-evidence"
	const runID = "run-item-tillr-475-obstacle-evidence-a1-n1"
	_, _, scratchDir, _, _ := stageFixtureItemDir(t, f, itemID, runID)
	evidence := filepath.Join(scratchDir, "ec2", "evidence", "a46-remote.tgz")
	writeCollectFile(t, evidence, "completed arm records\n")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id=?`, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id=?`, time.Now().UnixMilli()-30000, runID); err != nil {
			return err
		}
		hold := obstacles.NewHold(itemID, runID, ObstacleTooling, map[string]string{
			"COMMAND": "ssh experiment", "EVIDENCE": evidence,
		}, nil, "", nil)
		return appendEffectOn(tx, obstacles.HeldKind, "item", itemID, hold, time.Now().UTC())
	})

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if got, err := os.ReadFile(evidence); err != nil || string(got) != "completed arm records\n" {
		t.Fatalf("obstacle evidence after lru collection = (%q, %v)", got, err)
	}

	old := l.cfg.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(scratchDir, old, old); err != nil {
		t.Fatal(err)
	}
	activeRuns := map[string]bool{}
	if err := l.protectAttemptScratchRuns(ctx, activeRuns); err != nil {
		t.Fatal(err)
	}
	if _, err := dirgc.SweepLaneScratch(ctx, dirgc.ScratchSweepOptions{
		Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, ActiveRuns: activeRuns,
		RetainAge: 24 * time.Hour, Now: l.cfg.Now(), RemoveDir: os.RemoveAll,
	}); err != nil {
		t.Fatalf("scratch GC: %v", err)
	}
	if got, err := os.ReadFile(evidence); err != nil || string(got) != "completed arm records\n" {
		t.Fatalf("obstacle evidence after scratch GC = (%q, %v)", got, err)
	}
}

// TestWorktreeStoreInUseAgreesWithCollectorAndIgnoresStaleHolds pins D-WBE5 from both sides: the
// store-backed classification that tillr-drain why reads (ReadStoreInUse) must mark a non-terminal
// preserve hold and an unsettled read-only lane in use, leave a terminal item's stale preserve hold
// and an ordinary idle lane out of use, and the collector under disk overshoot must keep exactly the
// in-use lanes.
func TestWorktreeStoreInUseAgreesWithCollectorAndIgnoresStaleHolds(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1

	_, preservedWorktree, _, _, _ := stageFixtureItemDir(t, f, "item-preserved", "run-preserved")
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-preserved", RunID: "run-preserved", LaneID: "item-preserved"}, ReasonPreserveFailed, "keep for inspection"); err != nil {
		t.Fatal(err)
	}
	_, readOnlyWorktree, _, _, _ := stageFixtureIdleItemDir(t, f, "item-readonly", "run-readonly")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO read_only_runs(run_id, group_id, item_id, lane_id, settled) VALUES('ro-1', 'grp-1', 'item-readonly', 'item-readonly', 0)`)
		return err
	})
	_, staleWorktree, _, _, _ := stageFixtureItemDir(t, f, "item-stale", "run-stale")
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-stale", RunID: "run-stale", LaneID: "item-stale"}, ReasonPreserveFailed, "stale hold"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-stale'`, StateLanded)
		return err
	})
	_, idleWorktree, _, _, _ := stageFixtureIdleItemDir(t, f, "item-idle", "run-idle")
	writeCollectFile(t, filepath.Join(idleWorktree, "idle.bin"), strings.Repeat("i", 8192))
	writeCollectFile(t, filepath.Join(staleWorktree, "stale.bin"), strings.Repeat("s", 8192))

	laneIDs := []string{"item-preserved", "item-readonly", "item-stale", "item-idle"}
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	var inUse map[string]bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		inUse, err = ReadStoreInUse(r, f.laneRoot, laneIDs)
		return err
	}); err != nil {
		t.Fatalf("ReadStoreInUse: %v", err)
	}
	s.Close()
	wantInUse := map[string]bool{"item-preserved": true, "item-readonly": true}
	for _, lane := range laneIDs {
		if inUse[lane] != wantInUse[lane] {
			t.Fatalf("ReadStoreInUse[%s] = %v, want %v (full map %v)", lane, inUse[lane], wantInUse[lane], inUse)
		}
	}

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	for _, p := range []string{preservedWorktree, readOnlyWorktree} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("in-use path %s was removed: %v", p, err)
		}
	}
	for _, p := range []string{staleWorktree, idleWorktree} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("path %s should be auto-reclaimed under overshoot, stat err=%v", p, err)
		}
	}
}

// TestWorktreeStoreInUseKeepsReadyQueuedLaneInUse pins the ready rule of D-WBE5: an item lane whose
// item is in the queue with nothing waiting on it holds its worktree in use in both ReadStoreInUse
// (tillr-drain why) and the collector, which must not reclaim it under overshoot.
func TestWorktreeStoreInUseKeepsReadyQueuedLaneInUse(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1

	_, queuedWorktree, _, _, _ := stageFixtureItemDir(t, f, "item-queued", "run-queued")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-queued'`, StateInQueue)
		return err
	})
	writeCollectFile(t, filepath.Join(queuedWorktree, "queued.bin"), strings.Repeat("q", 8192))

	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	var inUse map[string]bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		inUse, err = ReadStoreInUse(r, f.laneRoot, []string{"item-queued"})
		return err
	}); err != nil {
		t.Fatalf("ReadStoreInUse: %v", err)
	}
	s.Close()
	if !inUse["item-queued"] {
		t.Fatalf("ReadStoreInUse[item-queued] = false, want true for a ready queued lane")
	}

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(queuedWorktree); err != nil {
		t.Fatalf("ready queued worktree was reclaimed: %v", err)
	}
}

func TestWorktreeCollectKeepsOvershootUntilInvalidatedOrExpired(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	now := l.cfg.Now()
	l.cfg.Now = func() time.Time { return now }
	l.cfg.WorktreeDiskBudgetOverride = 1
	const holder, runID = "item-disk-holder", "run-disk-holder"
	_, tree, scratch, _, _ := stageFixtureIdleItemDir(t, f, holder, runID)
	writeCollectFile(t, filepath.Join(scratch, "large"), strings.Repeat("x", 8192))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id=? WHERE lane_id=?`, runID, holder)
		return err
	})
	// Even after custody changes, the staging lock protects the oversized tree.
	unlock, acquired, err := stagelaunch.AcquireStageLock(tree)
	if err != nil || !acquired {
		t.Fatalf("protect worktree: acquired=%v err=%v", acquired, err)
	}
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	passes := 0
	collect := func(label string, walks int64, events int) worktreebudget.Snapshot {
		t.Helper()
		passes++
		before := worktreebudget.DefaultCacheWalks()
		snap, err := l.collectIdleWorktrees(ctx)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if got := worktreebudget.DefaultCacheWalks() - before; got != walks {
			t.Fatalf("%s: %d walks, want %d", label, got, walks)
		}
		var n int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=?`, worktreeBudgetOvershootKind).Scan(&n)
		})
		if n != events || snap.TotalBytes <= l.cfg.WorktreeDiskBudgetOverride {
			t.Fatalf("%s: %d overshoot events, want %d; used=%d budget=%d", label, n, events, snap.TotalBytes, l.cfg.WorktreeDiskBudgetOverride)
		}
		return snap
	}
	first := collect("initial walk", 1, 1)
	grow := func() {
		writeCollectFile(t, filepath.Join(scratch, fmt.Sprint(passes)), strings.Repeat("y", 2048))
		// A direct scratch entry defeats the ordinary shallow fingerprint.
		writeCollectFile(t, filepath.Join(filepath.Dir(scratch), "drift"), strings.Repeat("z", passes))
		writeCollectFile(t, filepath.Join(settings.EffectiveLoopDir(f.root), "extra-log"), strings.Repeat("z", 1024*passes))
	}
	for range 4 {
		now = now.Add(time.Minute)
		grow()
		snap := collect("kept despite growing scratch and run logs", 0, 1)
		if snap.TotalBytes != first.TotalBytes || snap.RunLogBytes != first.RunLogBytes {
			t.Fatalf("kept bytes changed: tree=%d logs=%d, want %d and %d", snap.TotalBytes, snap.RunLogBytes, first.TotalBytes, first.RunLogBytes)
		}
	}
	now = now.Add(time.Minute)
	fresh := collect("expiry with changed bytes", 1, 2)
	if fresh.TotalBytes <= first.TotalBytes || fresh.RunLogBytes <= first.RunLogBytes {
		t.Fatalf("expiry did not remeasure both bytes: tree=%d logs=%d, previously %d and %d", fresh.TotalBytes, fresh.RunLogBytes, first.TotalBytes, first.RunLogBytes)
	}
	now = now.Add(worktreebudget.KeptMeasurementTTL)
	collect("expiry with identical payload", 1, 2)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL WHERE lane_id=?`, holder)
		return err
	})
	if snap := collect("custody change", 1, 3); snap.Items[holder].InUse {
		t.Fatal("released lane still marked in use")
	}
	// An empty indexed directory changes the indexed set but not custody or bytes.
	const indexed = "item-new-index"
	path := filepath.Join(f.laneRoot, indexed)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return lanepool.UpsertLaneDir(tx, lanepool.LaneDir{LaneID: indexed, Path: path})
	})
	collect("indexed lane change", 1, 3)
	l.cfg.PostLanding.Pool.PreservePaths = []string{"unused-path"}
	collect("preserve path change", 1, 3)
	worktreebudget.InvalidateLaneRoot(f.laneRoot)
	collect("explicit invalidation", 1, 3)
	l.cfg.WorktreeDiskBudgetOverride++
	collect("budget change while still over budget", 1, 4)
	if _, err := os.Stat(tree); err != nil {
		t.Fatalf("protected tree was lost: %v", err)
	}
	unlock()
	locked = false
	// Releasing the stage lock does not change the indexed or in-use sets.
	// The next pass still tries this candidate using the kept measurement.
	before := worktreebudget.DefaultCacheWalks()
	snap, err := l.collectIdleWorktrees(ctx)
	if err != nil || snap.TotalBytes > l.cfg.WorktreeDiskBudgetOverride || worktreebudget.DefaultCacheWalks()-before != 1 {
		t.Fatalf("reclaim within kept window: bytes=%d walks=%d err=%v", snap.TotalBytes, worktreebudget.DefaultCacheWalks()-before, err)
	}
	if _, err := os.Stat(tree); !os.IsNotExist(err) {
		t.Fatalf("unlocked tree was not collected: %v", err)
	}
}

func TestPeriodicDirGCSkipsUnchangedUntilRetentionDue(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)
	now := l.cfg.Now()
	l.cfg.Now = func() time.Time { return now }
	orphan := filepath.Join(f.laneRoot, "orphan")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	mtime := now.Add(-dirgc.DefaultRetainAge + 2*time.Hour)
	if err := os.Chtimes(orphan, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	l.runPeriodicDirGC(ctx)
	if strings.Contains(reports.String(), "failed") {
		t.Fatalf("initial sweep failed: %s", reports)
	}
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	renameItemState := func(from, to string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec("ALTER TABLE items RENAME COLUMN " + from + " TO " + to)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	renameItemState("state", "state_tripwire")
	now = now.Add(time.Hour)
	l.runPeriodicDirGC(ctx)
	if strings.Contains(reports.String(), "failed") {
		t.Fatalf("unchanged idle tick entered retention sweep: %s", reports)
	}
	renameItemState("state_tripwire", "state")
	now = now.Add(time.Hour)
	l.runPeriodicDirGC(ctx)
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan not collected at retention deadline: %v", err)
	}
	newOrphan := filepath.Join(f.laneRoot, "new-orphan")
	if err := os.MkdirAll(newOrphan, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newOrphan, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	l.runPeriodicDirGC(ctx)
	if _, err := os.Stat(newOrphan); !os.IsNotExist(err) {
		t.Fatalf("changed lane fingerprint did not trigger a sweep: %v", err)
	}
	reports.Reset()
	l.runPeriodicDirGC(ctx) // Record the post-prune fingerprint.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		id := "item-a"
		_, err := tx.Append(event.Event{Kind: "item.update", ObjectType: "item", ObjectID: &id, At: now, Payload: []byte(`{}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	renameItemState("state", "state_tripwire")
	l.runPeriodicDirGC(ctx)
	if !strings.Contains(reports.String(), "no such column: state") {
		t.Fatalf("changed store did not trigger a sweep: %s", reports)
	}
}

func TestSettleFailedWorktreePinnedAndCollectedForLRU(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1

	itemID := "item-settle-faulted"
	runID := "run-settle-faulted-1"
	_, worktree, _, _, head := stageFixtureItemDir(t, f, itemID, runID)
	if err := l.holdItemFault(ctx, Candidate{ItemID: itemID, RunID: runID, LaneID: itemID}, ReasonSettleFailed, "settle failed"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}

	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Fatalf("expected settle-failed worktree %s to be pinned and collected, stat err=%v", worktree, err)
	}
	pin := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--verify", "refs/tillr/items/"+itemID))
	if pin != head {
		t.Fatalf("item pin = %q, want %q", pin, head)
	}
}
