package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func writeCollectFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// stageFixtureItemDir builds an item directory (<laneRoot>/<itemID>) by hand with a real
// Git worktree, per-run scratch and legacy durable directories, item/run refs, run logs,
// brief, report, node directory, and idle lane + run store records.
func stageFixtureItemDir(t *testing.T, f refusalLoopFixture, itemID, runID string) (itemDir, worktree, scratchDir, durableDir, head string) {
	t.Helper()
	itemDir = filepath.Join(f.laneRoot, itemID)
	worktree = filepath.Join(itemDir, WorktreeDir)
	scratchDir = filepath.Join(itemDir, "scratch", runID)
	durableDir = filepath.Join(itemDir, "durable", runID)
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "worktree", "add", "--detach", worktree, base)
	writeCollectFile(t, filepath.Join(worktree, itemID+".txt"), "committed work for "+itemID+"\n")
	runGit(t, worktree, "add", itemID+".txt")
	runGit(t, worktree, "commit", "-qm", "work for "+itemID)
	head = runGit(t, worktree, "rev-parse", "HEAD")

	// Pin both the item ref and the run pin.
	runGit(t, f.root, "update-ref", itemPinPrefix+itemID, head)
	runGit(t, f.root, "update-ref", "refs/tillr/runs/"+runID, head)

	// Populate scratch and legacy durable dirs.
	writeCollectFile(t, filepath.Join(itemDir, FenceFile), "")
	writeCollectFile(t, filepath.Join(scratchDir, "build.out"), "scratch bytes\n")
	writeCollectFile(t, filepath.Join(durableDir, "legacy.out"), "durable bytes\n")

	// Populate run artifacts outside scratch (log, brief, report, node dir).
	runDir := RunDir(f.root, runID)
	writeCollectFile(t, filepath.Join(runDir, runID+".log"), "run log line\n")
	writeCollectFile(t, filepath.Join(runDir, BriefFile), "# brief\n")
	writeCollectFile(t, filepath.Join(runDir, "node-report.md"), "RESULT: done\n")
	writeCollectFile(t, filepath.Join(runDir, "artifacts", "node-out.txt"), "kept node output\n")

	now := time.Now().UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
			itemID, itemID, StateInQueue, now, ""); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state,run_id,leased_until) VALUES(?,?,NULL,NULL) ON CONFLICT(lane_id) DO UPDATE SET state='idle', retention_state='free',run_id=NULL,leased_until=NULL`,
			itemID, run.LaneStateIdle); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
			runID, itemID, itemID, "fixture", run.StateExited, now-1000, now, 1); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,?)`,
			itemID, 1, "build", runID, "done"); err != nil {
			return err
		}
		// Real staging indexes each new directory; collection only reads the index.
		return lanepool.UpsertLaneDir(tx, lanepool.LaneDir{LaneID: itemID, ItemID: itemID, Path: itemDir})
	})
	return itemDir, worktree, scratchDir, durableDir, head
}

func TestRunWorktreeCollectionKeepsEndedItemDirUntilMarkedChildExits(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, reports := newWorktreeCollectTestLoop(t, f)
	const itemID, runID = "item-child", "run-item-child-a1-n1"
	itemDir, worktree, scratch, _, _ := stageFixtureItemDir(t, f, itemID, runID)
	const sibling = "item-child-other"
	siblingDir, _, _, _, _ := stageFixtureItemDir(t, f, sibling, "run-item-child-other-a1-n1")
	// Let GC remove both item directories once their contents are gone.
	for _, dir := range []string{itemDir, siblingDir} {
		if err := os.Remove(filepath.Join(dir, FenceFile)); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	l.cfg.Now = func() time.Time { return now }
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{itemID, sibling} {
			if _, err := item.Close(ctx, tx, id, "done", "owner", now); err != nil {
				return err
			}
		}
		return nil
	})

	// Exercise periodic retention as well as the immediate ended-item sweep.
	old := now.Add(-2 * dirgc.DefaultRetainAge)
	if err := os.Chtimes(scratch, old, old); err != nil {
		t.Fatal(err)
	}
	child := exec.Command("sh", "-c", `printf ready; read -r release || exit 0`)
	child.Dir = scratch
	child.Env = []string{"TILLR_RUN_ID=" + runID, "TILLR_LOOP_STORE=" + f.storePath}
	release, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	ready, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = release.Close()
			_ = child.Wait()
		}
	})
	var buf [5]byte
	if _, err := io.ReadFull(ready, buf[:]); err != nil || string(buf[:]) != "ready" {
		t.Fatalf("child readiness = %q, err = %v", buf, err)
	}

	// Background GC can run before the pass records the hold, or after it.
	checkProtected := func() {
		t.Helper()
		l.runWorktreeCollection(ctx)
		for _, path := range []string{filepath.Join(worktree, itemID+".txt"), filepath.Join(scratch, "build.out")} {
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("GC removed a live child's files: %v\n%s", err, reports)
			}
		}
		now = now.Add(dirgc.DefaultPeriodicInterval)
	}
	checkProtected()
	if _, err := os.Stat(siblingDir); !os.IsNotExist(err) {
		t.Fatalf("expected GC to remove idle sibling, stat err = %v\n%s", err, reports)
	}
	if err := l.recheckLaneChildren(ctx); err != nil {
		t.Fatal(err)
	}
	if !l.hasLaneCondition(itemID, ReasonLaneChildren) {
		t.Fatal("marked child did not hold the ended item lane")
	}
	checkProtected()
	if err := release.Close(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	// Until the pass clears the hold, periodic GC must still respect it.
	l.runPeriodicDirGC(ctx)
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("GC removed held worktree before recheck: %v\n%s", err, reports)
	}
	if err := l.recheckLaneChildren(ctx); err != nil {
		t.Fatal(err)
	}
	if l.hasLaneCondition(itemID, ReasonLaneChildren) {
		t.Fatal("child hold remained after exit")
	}
	l.runWorktreeCollection(ctx)
	if _, err := os.Stat(itemDir); !os.IsNotExist(err) {
		t.Fatalf("expected GC to remove %s after exit, stat err = %v\n%s", itemDir, err, reports)
	}
}

func TestCollectEndedItemDirRemovesWorktreeScratchAndIdleLaneRow(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	var reports bytes.Buffer
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   &reports,
		Now:      func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) },
	}}

	itemID := "item-collect-1"
	runID := "run-item-collect-1-a1-n1"
	itemDir, worktree, scratchDir, durableDir, head := stageFixtureItemDir(t, f, itemID, runID)

	// tillr-run installs per-run shims in a read-only directory. Removing a
	// shim needs write permission on bin, not on the executable or its links.
	bin := filepath.Join(scratchDir, "shims", "bin")
	writeCollectFile(t, filepath.Join(bin, "kill"), "shim")
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(bin, "external")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bin, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bin, 0o755) })

	// Add uncommitted work to verify saveEndedItemWork runs before deletion.
	writeForkFile(t, filepath.Join(worktree, "uncommitted.txt"), "unsaved edit\n")

	ctx := context.Background()
	// End the item as closed.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, itemID, "done elsewhere", "owner", l.cfg.Now())
		return err
	})

	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}

	// Worktree, scratch, and durable must be gone.
	for _, gone := range []string{worktree, filepath.Join(itemDir, "scratch"), scratchDir, filepath.Join(itemDir, "durable"), durableDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s to be deleted, stat err=%v", gone, err)
		}
	}

	if info, err := os.Stat(outside); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("collection changed symlink target: info=%v err=%v", info, err)
	}

	// Git worktree registration must be pruned.
	wtList := runGit(t, f.root, "worktree", "list", "--porcelain")
	if strings.Contains(wtList, worktree) {
		t.Errorf("worktree %s still registered in git worktree list:\n%s", worktree, wtList)
	}

	// Uncommitted work must have been saved before deletion.
	endedRef := runGit(t, f.root, "for-each-ref", "--format=%(refname)", endedWorkPrefix+runID)
	if strings.TrimSpace(endedRef) != endedWorkPrefix+runID {
		t.Errorf("expected uncommitted work saved at %s, got %q", endedWorkPrefix+runID, endedRef)
	}

	// Item ref and run pin must remain intact.
	if got := runGit(t, f.root, "rev-parse", itemPinPrefix+itemID); got != head {
		t.Errorf("item ref = %q, want %q", got, head)
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/runs/"+runID); got != head {
		t.Errorf("run pin = %q, want %q", got, head)
	}

	// Run logs, brief, per-run report, and node output directory must remain intact.
	runDir := RunDir(f.root, runID)
	for _, kept := range []string{
		filepath.Join(runDir, runID+".log"),
		filepath.Join(runDir, BriefFile),
		filepath.Join(runDir, "node-report.md"),
		filepath.Join(runDir, "artifacts", "node-out.txt"),
	} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s to be kept, stat err=%v", kept, err)
		}
	}

	// Idle lanes row must be deleted, while runs, node_runs, items, and collection event remain.
	fixtureRead(t, f, func(r *store.Reader) error {
		var laneCount, runCount, nodeCount, itemCount int
		if err := r.QueryRow(`SELECT count(*) FROM lanes WHERE lane_id = ?`, itemID).Scan(&laneCount); err != nil {
			return err
		}
		if laneCount != 0 {
			t.Errorf("idle lanes row for %s still present (%d)", itemID, laneCount)
		}
		if err := r.QueryRow(`SELECT count(*) FROM runs WHERE run_id = ?`, runID).Scan(&runCount); err != nil {
			return err
		}
		if runCount != 1 {
			t.Errorf("runs row count = %d, want 1", runCount)
		}
		if err := r.QueryRow(`SELECT count(*) FROM node_runs WHERE run_id = ?`, runID).Scan(&nodeCount); err != nil {
			return err
		}
		if nodeCount != 1 {
			t.Errorf("node_runs row count = %d, want 1", nodeCount)
		}
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id = ?`, itemID).Scan(&itemCount); err != nil {
			return err
		}
		if itemCount != 1 {
			t.Errorf("items row count = %d, want 1", itemCount)
		}
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`,
			endedWorktreeCollectedKind, itemID).Scan(&raw); err != nil {
			t.Errorf("expected %s event for %s: %v", endedWorktreeCollectedKind, itemID, err)
			return nil
		}
		var p EndedWorktreeCollected
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		if p.ItemID != itemID || !slices.Contains(p.Deleted, "worktree") || !slices.Contains(p.Deleted, "scratch") || !slices.Contains(p.Deleted, "durable") || !slices.Contains(p.Deleted, "lane-row") {
			t.Errorf("unexpected collection event payload: %+v", p)
		}
		return nil
	})
}

func TestCollectLandedItemDirWaitsForGreenRef(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   io.Discard,
		Now:      func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) },
	}}

	initialTrunk := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", GreenRef, initialTrunk)

	itemID := "item-landed-1"
	runID := "run-item-landed-1-a1-n1"
	_, worktree, scratchDir, _, head := stageFixtureItemDir(t, f, itemID, runID)

	// Simulate landing on trunk ahead of refs/tillr/green.
	writeForkFile(t, filepath.Join(f.root, "landed.txt"), "landed commit\n")
	runGit(t, f.root, "add", "landed.txt")
	runGit(t, f.root, "commit", "-qm", "land "+itemID)
	landedTrunk := runGit(t, f.root, "rev-parse", "HEAD")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, itemID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			"land-1", itemID, runID, "verdict-1", "landed", initialTrunk, head, initialTrunk, landedTrunk, 10)
		return err
	})

	ctx := context.Background()
	// Before refs/tillr/green contains landedTrunk, directory must stay.
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes before green: %v", err)
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("unproven landed item worktree was deleted early: %v", err)
	}
	if _, err := os.Stat(scratchDir); err != nil {
		t.Fatalf("unproven landed item scratch was deleted early: %v", err)
	}

	// Advance refs/tillr/green to contain landedTrunk.
	runGit(t, f.root, "update-ref", GreenRef, landedTrunk)

	// Now collection must delete worktree, scratch, and idle lane row.
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes after green: %v", err)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Errorf("proven landed item worktree still exists: err=%v", err)
	}
	if _, err := os.Stat(scratchDir); !os.IsNotExist(err) {
		t.Errorf("proven landed item scratch still exists: err=%v", err)
	}
}

func TestCollectNeverDeletesRunningLeasedOrInterruptedItem(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f refusalLoopFixture, itemID, runID string)
	}{
		{
			name: "running-node",
			setup: func(t *testing.T, f refusalLoopFixture, itemID, runID string) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`UPDATE node_runs SET outcome = 'running' WHERE run_id = ?`, runID); err != nil {
						return err
					}
					_, err := tx.Exec(`UPDATE runs SET state = ?, finished_at = 0 WHERE run_id = ?`, run.StateRunning, runID)
					return err
				})
			},
		},
		{
			name: "leased-lane",
			setup: func(t *testing.T, f refusalLoopFixture, itemID, runID string) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE lanes SET state = ?, retention_state = 'leased', run_id = ? WHERE lane_id = ?`, run.LaneStateLeased, runID, itemID)
					return err
				})
			},
		},
		{
			name: "interrupted-node-with-active-run",
			setup: func(t *testing.T, f refusalLoopFixture, itemID, runID string) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ?`, runID); err != nil {
						return err
					}
					_, err := tx.Exec(`UPDATE runs SET state = ?, finished_at = 0 WHERE run_id = ?`, run.StateRunning, runID)
					return err
				})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
			l := &Loop{cfg: LoopConfig{
				Root:     f.root,
				Store:    f.storePath,
				LaneRoot: f.laneRoot,
				Lanes:    []string{"lane-1"},
				Report:   io.Discard,
				Now:      func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) },
			}}

			itemID := "item-" + tc.name
			runID := "run-" + tc.name + "-a1-n1"
			_, worktree, scratchDir, _, _ := stageFixtureItemDir(t, f, itemID, runID)

			ctx := context.Background()
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := item.Close(ctx, tx, itemID, "closed while busy", "owner", l.cfg.Now())
				return err
			})
			tc.setup(t, f, itemID, runID)

			if err := l.reclaimEndedItemLanes(ctx); err != nil {
				t.Fatalf("reclaimEndedItemLanes: %v", err)
			}
			if _, err := os.Stat(worktree); err != nil {
				t.Errorf("%s: worktree was unexpectedly deleted: %v", tc.name, err)
			}
			if _, err := os.Stat(scratchDir); err != nil {
				t.Errorf("%s: scratch was unexpectedly deleted: %v", tc.name, err)
			}
			// Leased lane row must never be deleted.
			if tc.name == "leased-lane" {
				fixtureRead(t, f, func(r *store.Reader) error {
					var state string
					if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id = ?`, itemID).Scan(&state); err != nil {
						t.Errorf("leased lane row was deleted: %v", err)
						return nil
					}
					if state != run.LaneStateLeased {
						t.Errorf("leased lane state = %q, want %q", state, run.LaneStateLeased)
					}
					return nil
				})
			}

			// Leave the node outcome untouched. Once the run exits and the
			// lease is gone, a stale node cannot keep a closed item forever.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE runs SET state = ?, finished_at = ? WHERE run_id = ?`, run.StateExited, l.cfg.Now().UnixMilli(), runID); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE lanes SET state = 'idle', retention_state = 'free', run_id = NULL, leased_until = NULL WHERE lane_id = ?`, itemID)
				return err
			})
			if err := l.reclaimEndedItemLanes(ctx); err != nil {
				t.Fatalf("reclaimEndedItemLanes after settlement: %v", err)
			}
			for _, path := range []string{worktree, scratchDir} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Errorf("settled item path %s should be collected: stat err=%v", path, err)
				}
			}
		})
	}
}

func TestCollectDeletesClosedItemWithHistoricalInterruptedNode(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   io.Discard,
		Now:      func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) },
	}}

	itemID := "item-closed-historical-interrupted"
	runID := "run-closed-historical-interrupted-a1-n1"
	_, worktree, scratchDir, _, _ := stageFixtureItemDir(t, f, itemID, runID)

	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := item.Close(ctx, tx, itemID, "closed after timeout", "owner", l.cfg.Now()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE node_runs SET outcome = 'interrupted' WHERE run_id = ?`, runID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE runs SET state = ? WHERE run_id = ?`, run.StateTimedOut, runID)
		return err
	})

	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Errorf("closed item worktree still exists: err=%v", err)
	}
	if _, err := os.Stat(scratchDir); !os.IsNotExist(err) {
		t.Errorf("closed item scratch still exists: err=%v", err)
	}
}

func TestCollectUnremovableDirectoryReportedAndDeletedOnLaterPass(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	var reports bytes.Buffer
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   &reports,
		Now:      func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) },
	}}

	itemID := "item-retry-delete"
	runID := "run-item-retry-delete-a1-n1"
	itemDir, worktree, scratchDir, _, _ := stageFixtureItemDir(t, f, itemID, runID)

	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, itemID, "closed", "owner", l.cfg.Now())
		return err
	})

	scratchRoot := filepath.Join(itemDir, "scratch")
	failErr := errors.New("simulated busy directory")
	l.cfg.RemoveEndedDir = func(path string) error {
		if path == scratchRoot {
			return failErr
		}
		return nil
	}

	// Pass 1: worktree is removed, scratch removal fails, is left in place, and is reported.
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("pass 1 reclaimEndedItemLanes: %v", err)
	}
	if _, err := os.Stat(scratchDir); err != nil {
		t.Fatalf("expected unremovable scratch %s to remain after pass 1: %v", scratchDir, err)
	}
	if !strings.Contains(reports.String(), scratchRoot) || !strings.Contains(reports.String(), failErr.Error()) {
		t.Errorf("report missing failed dir/reason: %q", reports.String())
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`,
			endedWorktreeCollectFailedKind, itemID).Scan(&raw); err != nil {
			t.Errorf("expected %s event: %v", endedWorktreeCollectFailedKind, err)
			return nil
		}
		var p EndedWorktreeCollectFailed
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		if p.Directory != scratchRoot || !strings.Contains(p.Reason, failErr.Error()) {
			t.Errorf("unexpected failure event payload: %+v", p)
		}
		return nil
	})

	// Pass 2: clear the failure and verify the later pass deletes scratch and the idle lane row.
	l.cfg.RemoveEndedDir = nil
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("pass 2 reclaimEndedItemLanes: %v", err)
	}
	if _, err := os.Stat(worktree); !os.IsNotExist(err) {
		t.Errorf("worktree still present after pass 2: %v", err)
	}
	if _, err := os.Stat(scratchRoot); !os.IsNotExist(err) {
		t.Errorf("scratch still present after pass 2: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var laneCount int
		if err := r.QueryRow(`SELECT count(*) FROM lanes WHERE lane_id = ?`, itemID).Scan(&laneCount); err != nil {
			return err
		}
		if laneCount != 0 {
			t.Errorf("idle lanes row still present after pass 2 (%d)", laneCount)
		}
		return nil
	})
}

func TestCollectPoolLaneScratchDeletesEndedRunsAndKeepsWorktree(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   io.Discard,
		Now:      func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) },
	}}

	initialTrunk := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", GreenRef, initialTrunk)

	laneDir := filepath.Join(f.laneRoot, "lane-1")
	poolWorktree := filepath.Join(laneDir, WorktreeDir)
	if _, err := os.Stat(poolWorktree); err != nil {
		t.Fatalf("fixture missing pool lane worktree: %v", err)
	}

	endedRun := "run-ended-pool-a1"
	activeRun := "run-active-pool-a1"
	landedRun := "run-landed-pool-a1"

	endedScratch := filepath.Join(laneDir, "scratch", endedRun)
	endedDurable := filepath.Join(laneDir, "durable", endedRun)
	activeScratch := filepath.Join(laneDir, "scratch", activeRun)
	landedScratch := filepath.Join(laneDir, "scratch", landedRun)
	writeCollectFile(t, filepath.Join(endedScratch, "tmp.bin"), "ended\n")
	writeCollectFile(t, filepath.Join(endedDurable, "old.bin"), "old\n")
	writeCollectFile(t, filepath.Join(activeScratch, "tmp.bin"), "active\n")
	writeCollectFile(t, filepath.Join(landedScratch, "tmp.bin"), "landed\n")

	writeForkFile(t, filepath.Join(f.root, "pool-landed.txt"), "landed\n")
	runGit(t, f.root, "add", "pool-landed.txt")
	runGit(t, f.root, "commit", "-qm", "land item-pool-landed")
	landedTrunk := runGit(t, f.root, "rev-parse", "HEAD")

	now := time.Now().UnixMilli()
	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes(lane_id,state) VALUES('lane-1','idle')`); err != nil {
			return err
		}
		for _, id := range []string{"item-pool-ended", "item-pool-active", "item-pool-landed"} {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
				id, id, StateInQueue, now, ""); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, "item-pool-landed"); err != nil {
			return err
		}
		if _, err := item.Close(ctx, tx, "item-pool-ended", "done", "owner", l.cfg.Now()); err != nil {
			return err
		}
		for _, r := range []struct{ runID, itemID string }{
			{endedRun, "item-pool-ended"},
			{activeRun, "item-pool-active"},
			{landedRun, "item-pool-landed"},
		} {
			if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
				r.runID, r.itemID, "lane-1", "fixture", run.StateExited, now-1000, now, 1); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			"land-pool-1", "item-pool-landed", landedRun, "v-1", "landed", initialTrunk, initialTrunk, initialTrunk, landedTrunk, 10)
		return err
	})

	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes pass 1: %v", err)
	}
	// Ended item's scratch and durable under pool lane are gone.
	if _, err := os.Stat(endedScratch); !os.IsNotExist(err) {
		t.Errorf("ended run scratch under pool lane still exists: %v", err)
	}
	if _, err := os.Stat(endedDurable); !os.IsNotExist(err) {
		t.Errorf("ended run durable under pool lane still exists: %v", err)
	}
	// Pool lane's worktree, active item's scratch, and unproven landed item's scratch stay.
	for _, kept := range []string{poolWorktree, activeScratch, landedScratch} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s to stay: %v", kept, err)
		}
	}
	// Pool lane's lanes row stays.
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM lanes WHERE lane_id = 'lane-1'`).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("pool lane row count = %d, want 1", n)
		}
		return nil
	})

	// Once refs/tillr/green contains landedTrunk, landedRun's scratch is deleted too.
	runGit(t, f.root, "update-ref", GreenRef, landedTrunk)
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes pass 2: %v", err)
	}
	if _, err := os.Stat(landedScratch); !os.IsNotExist(err) {
		t.Errorf("proven landed run scratch under pool lane still exists: %v", err)
	}
	if _, err := os.Stat(poolWorktree); err != nil {
		t.Errorf("pool lane worktree was deleted: %v", err)
	}
}

func TestCollectPreservesScratchFilesReadByDrainReaders(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   io.Discard,
		Now:      func() time.Time { return time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC) },
	}}

	itemID := "item-readers"
	runID := "run-item-readers-a1-n1"
	_, _, scratchDir, _, _ := stageFixtureItemDir(t, f, itemID, runID)

	// Write all four scratch files that drain readers inspect.
	writeForkFile(t, filepath.Join(scratchDir, graphExitFile), `{"item_id":"`+itemID+`","reason":"no commit by design"}`+"\n")
	writeForkFile(t, filepath.Join(scratchDir, landingOfferFile), `{"call_id":"call-1","base":"abc123","result":"done"}`+"\n")
	writeForkFile(t, filepath.Join(scratchDir, "eval.output"), `{"verdict":"done"}`+"\n")
	writeForkFile(t, filepath.Join(scratchDir, commentRepliesFile), `{"id":"c1","round":0,"summary":"answered in section 2"}`+"\n")

	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// Attach a comment batch so readCommentReplies can validate replies.jsonl after collection.
		batch := item.CommentBatch{
			Document: "docs/example.md",
			Comments: []item.ReviewComment{{ID: "c1", Comment: "clarify this"}},
		}
		rawBatch, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO comment_batches(item_id,document,batch) VALUES(?,?,?)`, itemID, batch.Document, string(rawBatch)); err != nil {
			return err
		}
		_, err = item.Close(ctx, tx, itemID, "closed", "owner", l.cfg.Now())
		return err
	})

	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}
	if _, err := os.Stat(scratchDir); !os.IsNotExist(err) {
		t.Fatalf("scratchDir %s still exists after collection", scratchDir)
	}

	// 1. Workflow exit record is readable via graphExitReadPath.
	exitPath := l.graphExitReadPath(itemID, runID)
	if raw, err := os.ReadFile(exitPath); err != nil || !strings.Contains(string(raw), "no commit by design") {
		t.Errorf("graphExitReadPath(%s) = %q, err=%v", exitPath, string(raw), err)
	}

	// 2. Landing offer is preserved beside the run's log in RunDir.
	offerPath := filepath.Join(RunDir(f.root, runID), landingOfferFile)
	if raw, err := os.ReadFile(offerPath); err != nil || !strings.Contains(string(raw), "call-1") {
		t.Errorf("preserved landing-offer.json = %q, err=%v", string(raw), err)
	}

	// 3. Judge output is readable via judgeEvalOutputPath.
	evalPath := l.judgeEvalOutputPath(itemID, runID)
	if raw, err := os.ReadFile(evalPath); err != nil || !strings.Contains(string(raw), `"verdict":"done"`) {
		t.Errorf("judgeEvalOutputPath(%s) = %q, err=%v", evalPath, string(raw), err)
	}

	// 4. Comment replies are readable via readCommentReplies.
	batch, replies, err := l.readCommentReplies(ctx, Candidate{ItemID: itemID, LaneID: itemID, RunID: runID})
	if err != nil {
		t.Fatalf("readCommentReplies after collection: %v", err)
	}
	if batch == nil || len(replies) != 1 || replies[0].ID != "c1" {
		t.Errorf("unexpected replies after collection: batch=%+v replies=%+v", batch, replies)
	}
}

// OQ-EW3 (Option A): an ended item's directory is saved and reclaimed within the
// [preservation] bound, and held in place when untracked files pass it.
func TestCollectEndedItemDirHoldsOverBoundUntrackedFilesInPlace(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	var reports bytes.Buffer
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   &reports,
		Now:      func() time.Time { return time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC) },
	}}
	l.cfg.PostLanding.Preservation.MaxUntrackedFiles = 1

	itemID := "item-collect-bound"
	runID := "run-item-collect-bound-a1-n1"
	itemDir, worktree, scratchDir, _, _ := stageFixtureItemDir(t, f, itemID, runID)
	writeForkFile(t, filepath.Join(worktree, itemID+".txt"), "edited tracked\n")
	writeCollectFile(t, filepath.Join(worktree, "build/a.o"), "a")
	writeCollectFile(t, filepath.Join(worktree, "build/b.o"), "b")

	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, itemID, "done elsewhere", "owner", l.cfg.Now())
		return err
	})
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}

	// Held in place: the checkout, its untracked files, and the scratch all remain.
	for _, kept := range []string{worktree, filepath.Join(worktree, "build/a.o"), filepath.Join(worktree, "build/b.o"), scratchDir} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s held in place: %v", kept, err)
		}
	}
	if _, err := os.Stat(itemDir); err != nil {
		t.Errorf("item directory removed: %v", err)
	}
	// The tracked edit is still saved, and the untracked build output is not.
	if got := runGit(t, f.root, "show", endedWorkPrefix+runID+":"+itemID+".txt"); got != "edited tracked" {
		t.Errorf("saved tracked edit = %q", got)
	}
	if !l.hasLaneCondition(itemID, ReasonUntrackedSaveBoundExceeded) {
		t.Errorf("lane %s not held with %s", itemID, ReasonUntrackedSaveBoundExceeded)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ? AND object_id = ?`, endedWorktreeCollectedKind, itemID).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("collection recorded %d times for a held directory", n)
		}
		return nil
	})
}

func TestCollectEndedItemDirPrunesLogsReportsBriefAndEmptyLaneDir(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   io.Discard,
		Now:      func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) },
	}}

	itemID := "item-prune-empty"
	runID := "run-item-prune-empty-a1-n1"
	itemDir, worktree, scratchDir, durableDir, _ := stageFixtureItemDir(t, f, itemID, runID)
	// Remove FenceFile from stageFixtureItemDir so itemDir becomes empty after pruning.
	if err := os.Remove(filepath.Join(itemDir, FenceFile)); err != nil {
		t.Fatal(err)
	}

	logFile := filepath.Join(itemDir, runID+".log")
	otherLogFile := filepath.Join(itemDir, "run-item-prune-empty-a1-n2.log")
	reportFile := filepath.Join(itemDir, runID+".report.md")
	genericReport := filepath.Join(itemDir, "run.report.md")
	briefFile := filepath.Join(itemDir, BriefFile)
	for _, p := range []string{logFile, otherLogFile, reportFile, genericReport, briefFile} {
		writeCollectFile(t, p, "artifact\n")
	}

	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, itemID, "done", "owner", l.cfg.Now())
		return err
	})

	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}

	for _, gone := range []string{worktree, scratchDir, durableDir, logFile, otherLogFile, reportFile, genericReport, briefFile, itemDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s to be deleted, stat err=%v", gone, err)
		}
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`,
			endedWorktreeCollectedKind, itemID).Scan(&raw); err != nil {
			return err
		}
		var p EndedWorktreeCollected
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		for _, want := range []string{"worktree", "scratch", "durable", "logs", "reports", "brief", "lane-row", "lane-dir"} {
			if !slices.Contains(p.Deleted, want) {
				t.Errorf("expected %q in Deleted %v", want, p.Deleted)
			}
		}
		return nil
	})
}

func TestCollectEndedItemDirKeepsNonEmptyLaneDirAndNestedFiles(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   io.Discard,
		Now:      func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) },
	}}

	itemID := "item-prune-nonempty"
	runID := "run-item-prune-nonempty-a1-n1"
	itemDir := filepath.Join(f.laneRoot, itemID)
	logFile := filepath.Join(itemDir, runID+".log")
	reportFile := filepath.Join(itemDir, runID+".report.md")
	briefFile := filepath.Join(itemDir, BriefFile)
	nestedLog := filepath.Join(itemDir, "nodes", runID+".log")
	extraFile := filepath.Join(itemDir, FenceFile)
	for _, p := range []string{logFile, reportFile, briefFile, nestedLog, extraFile} {
		writeCollectFile(t, p, "content\n")
	}

	now := time.Now().UnixMilli()
	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
			itemID, itemID, StateInQueue, now, ""); err != nil {
			return err
		}
		_, err := item.Close(ctx, tx, itemID, "done", "owner", l.cfg.Now())
		return err
	})

	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}

	for _, gone := range []string{logFile, reportFile, briefFile} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected top-level %s to be deleted, stat err=%v", gone, err)
		}
	}
	for _, kept := range []string{itemDir, nestedLog, extraFile} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("expected %s to remain, stat err=%v", kept, err)
		}
	}
}

func TestCollectEndedItemDirWaitsForProofBeforePruningArtifactsAndEmptyDir(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   io.Discard,
		Now:      func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) },
	}}

	initialTrunk := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", GreenRef, initialTrunk)

	itemID := "item-prune-landed"
	runID := "run-item-prune-landed-a1-n1"
	itemDir, _, _, _, head := stageFixtureItemDir(t, f, itemID, runID)
	if err := os.Remove(filepath.Join(itemDir, FenceFile)); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(itemDir, runID+".log")
	reportFile := filepath.Join(itemDir, runID+".report.md")
	briefFile := filepath.Join(itemDir, BriefFile)
	for _, p := range []string{logFile, reportFile, briefFile} {
		writeCollectFile(t, p, "artifact\n")
	}

	writeForkFile(t, filepath.Join(f.root, "landed-prune.txt"), "landed\n")
	runGit(t, f.root, "add", "landed-prune.txt")
	runGit(t, f.root, "commit", "-qm", "land "+itemID)
	landedTrunk := runGit(t, f.root, "rev-parse", "HEAD")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, itemID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			"land-prune-1", itemID, runID, "verdict-1", "landed", initialTrunk, head, initialTrunk, landedTrunk, 10)
		return err
	})

	ctx := context.Background()
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes before green: %v", err)
	}
	for _, kept := range []string{itemDir, logFile, reportFile, briefFile} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("unproven landed item lost %s early: %v", kept, err)
		}
	}

	runGit(t, f.root, "update-ref", GreenRef, landedTrunk)
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes after green: %v", err)
	}
	for _, gone := range []string{logFile, reportFile, briefFile, itemDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("proven landed item still has %s: err=%v", gone, err)
		}
	}
}

func TestCollectEndedItemDirRemovesAlreadyEmptyLaneDir(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Report:   io.Discard,
		Now:      func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) },
	}}

	itemID := "item-already-empty"
	itemDir := filepath.Join(f.laneRoot, itemID)
	if err := os.MkdirAll(itemDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UnixMilli()
	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,seat) VALUES(?,?,?,?,?)`,
			itemID, itemID, StateInQueue, now, ""); err != nil {
			return err
		}
		_, err := item.Close(ctx, tx, itemID, "done", "owner", l.cfg.Now())
		return err
	})

	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}
	if _, err := os.Stat(itemDir); !os.IsNotExist(err) {
		t.Errorf("expected empty lane dir %s to be deleted, stat err=%v", itemDir, err)
	}
}

func TestDirGCKeepsWorktreeStagedAfterSnapshot(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.ItemWorktrees = true
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: "../../tillr-run/backends/brief-template.md", Now: l.cfg.Now}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if p.decision.LaneID != "item-a" {
		t.Fatalf("expected item-a dispatch: %+v", p.decision)
	}
	for _, id := range []string{"item-a", "item-b"} {
		runGit(t, f.root, "worktree", "add", "-b", LaneBranch(f.laneRoot, id), l.lanePath(id), base)
	}
	staged := false
	rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, HasLiveProcess: func(path string) bool {
		// ReadDir visits B after GC has queued A, but before deletion.
		if path == l.laneDirPath("item-b") && !staged {
			at := l.cfg.Now()
			ok, work, err := l.applyPlan(ctx, p, base, at)
			if !ok || work == nil || err != nil {
				t.Fatalf("applyPlan: ok=%v work=%+v err=%v", ok, work, err)
			}
			ready, cancelled, err := l.stageAssignedRun(ctx, work.Decision, work.BaseSHA, at, &LoopResult{})
			if err != nil || cancelled || ready == nil {
				t.Fatalf("stageAssignedRun: ready=%v cancelled=%v err=%v", ready != nil, cancelled, err)
			}
			staged = true // Stage lock released; launch has not begun.
		}
		return false
	}})
	if err != nil || !staged || len(rep.Errors) != 0 {
		t.Fatalf("dirgc: staged=%v err=%v report=%+v", staged, err, rep)
	}
	if _, err := os.Stat(l.lanePath("item-a")); err != nil {
		t.Errorf("GC lost newly staged checkout: %v; pruned=%+v", err, rep.PrunedWorktrees)
	}
	if _, err := os.Stat(l.lanePath("item-b")); !os.IsNotExist(err) {
		t.Errorf("idle sibling worktree not collected: %v", err)
	}
}

func TestDirGCDefersClaimDuringRemovalUntilNextPass(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: "../../tillr-run/backends/brief-template.md", Now: l.cfg.Now}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wt := l.lanePath("item-a")
	runGit(t, f.root, "worktree", "add", "--detach", wt, base)
	p := mustPlan(t, l)[0]
	probes := 0
	rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, HasLiveProcess: func(path string) bool {
		if path == l.laneDirPath("item-a") {
			probes++
			if probes == 2 { // Ownership checked, deletion still pending.
				ok, work, err := l.applyPlan(ctx, p, base, l.cfg.Now())
				if ok || work != nil || err != nil {
					t.Fatalf("dispatch during removal: ok=%v work=%+v err=%v", ok, work, err)
				}
			}
		}
		return false
	}})
	if err != nil || probes < 2 || len(rep.Errors) != 0 || len(rep.PrunedWorktrees) != 1 {
		t.Fatalf("dirgc: probes=%d err=%v report=%+v", probes, err, rep)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("idle checkout not removed: %v", err)
	}
	ok, work, err := l.applyPlan(ctx, mustPlan(t, l)[0], base, l.cfg.Now())
	if !ok || work == nil || err != nil {
		t.Fatalf("retry: ok=%v work=%+v err=%v", ok, work, err)
	}
	ready, cancelled, err := l.stageAssignedRun(ctx, work.Decision, work.BaseSHA, l.cfg.Now(), &LoopResult{})
	if err != nil || cancelled || ready == nil {
		t.Fatalf("retry stage: ready=%v cancelled=%v err=%v", ready != nil, cancelled, err)
	}
	if head := runGit(t, wt, "rev-parse", "HEAD"); head != base {
		t.Fatalf("retry staged %s, want %s", head, base)
	}
}

func TestDirGCRechecksReopenedParentAndDirtyCheckout(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, "item-a", "done elsewhere", "owner", l.cfg.Now())
		return err
	})
	for _, id := range []string{"item-a", "item-b", "item-c"} {
		runGit(t, f.root, "worktree", "add", "--detach", l.lanePath(id), TrunkRef)
	}
	changed := false
	wip := filepath.Join(l.lanePath("item-b"), "wip")
	rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, RetainAgeSet: true, Now: time.Now().Add(time.Hour), HasLiveProcess: func(path string) bool {
		if path == l.laneDirPath("item-c") && !changed {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := item.Reopen(ctx, tx, "item-a", "work remains", "owner", l.cfg.Now())
				return err
			})
			writeCollectFile(t, wip, "keep me")
			changed = true
		}
		return false
	}})
	if err != nil || !changed || len(rep.Errors) != 0 || len(rep.PrunedLanes) != 0 || len(rep.PrunedWorktrees) != 1 || rep.PrunedWorktrees[0].Name != "item-c" {
		t.Fatalf("dirgc: changed=%v err=%v report=%+v", changed, err, rep)
	}
	for _, path := range []string{l.lanePath("item-a"), wip} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("GC lost %s: %v", path, err)
		}
	}
}

func TestBackgroundCollectionExcludesWholeLaneGC(t *testing.T) {
	for _, collector := range []string{"ended", "idle"} {
		t.Run(collector, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a", "item-b")
			l.cfg.ItemWorktrees = true
			l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: "../../tillr-run/backends/brief-template.md", Now: l.cfg.Now}
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			for _, id := range []string{"item-a", "item-b"} {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := item.Close(ctx, tx, id, "done", "owner", l.cfg.Now())
					return err
				})
				runGit(t, f.root, "worktree", "add", "--detach", l.lanePath(id), base)
			}
			wt := l.lanePath("item-a")
			dispatch := func() bool {
				plan := mustPlan(t, l)[0]
				if plan.decision.LaneID != "item-a" {
					t.Fatalf("expected dispatch for reopened item, got lane %q", plan.decision.LaneID)
				}
				ok, work, err := l.applyPlan(ctx, plan, base, l.cfg.Now())
				if err != nil || ok != (work != nil) {
					t.Fatalf("applyPlan: ok=%v work=%+v err=%v", ok, work, err)
				}
				if !ok {
					return false
				}
				ready, cancelled, err := l.stageAssignedRun(ctx, work.Decision, work.BaseSHA, l.cfg.Now(), &LoopResult{})
				if err != nil || cancelled || ready == nil {
					t.Fatalf("stageAssignedRun: ready=%v cancelled=%v err=%v", ready != nil, cancelled, err)
				}
				if head := runGit(t, wt, "rev-parse", "HEAD"); head != base {
					t.Fatalf("staged %s, want %s", head, base)
				}
				return true
			}
			// The collector has checked ownership and pinned HEAD, but hasn't
			// removed the checkout. Run independent GC before reopening the item.
			var attempted, staged bool
			l.cfg.RemoveEndedDir = func(path string) error {
				if path != wt {
					return os.RemoveAll(path)
				}
				attempted = true
				rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, RetainAgeSet: true, Now: time.Now().Add(time.Hour)})
				if err != nil || len(rep.Errors) != 0 {
					t.Fatalf("dirgc: err=%v report=%+v", err, rep)
				}
				busy := slices.ContainsFunc(rep.Skipped, func(e dirgc.Entry) bool {
					return e.Name == "item-a" && e.Reason == "lane-busy"
				})
				if !busy || len(rep.PrunedLanes) != 1 || rep.PrunedLanes[0].Name != "item-b" {
					t.Errorf("expected GC to skip only the busy lane and remove its sibling: %+v", rep)
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := item.Reopen(ctx, tx, "item-a", "work remains", "owner", l.cfg.Now())
					return err
				})
				staged = dispatch()
				return nil
			}
			if collector == "ended" {
				l.collectEndedItemDir(ctx, endedLaneCandidate{lane: "item-a", itemID: "item-a", itemState: "closed"}, 0)
			} else {
				l.collectOneIdleWorktree(ctx, idleWorktreeCandidate{laneID: "item-a", itemID: "item-a", itemState: "closed"})
			}
			if !attempted {
				t.Fatal("collector did not reach worktree removal")
			}
			if staged {
				if _, err := os.Stat(wt); err != nil {
					t.Fatalf("collector lost newly staged checkout: %v", err)
				}
				t.Fatal("dispatch should defer while collection holds the lane")
			}
			if _, err := os.Stat(wt); !os.IsNotExist(err) {
				t.Fatalf("old worktree not collected: %v", err)
			}
			if !dispatch() {
				t.Fatal("next pass did not stage the reopened item at base")
			}
		})
	}
}

func TestDirGCRechecksResumedSegmentAfterSnapshot(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.ItemWorktrees = true
	d := mustPlan(t, l)[0].decision
	req := d.RunRequest
	_, wt, _, _, head := stageFixtureItemDir(t, f, req.ItemID, req.RunID)
	b, sibling, _, _, _ := stageFixtureItemDir(t, f, "item-b", "run-b")
	at := l.cfg.Now()
	appendRun := func(kind string, payload any) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error { return appendEffect(tx, kind, req.RunID, payload, at) })
	}
	appendRun(dispatchStartedKind, pendingWork{Decision: d})
	appendRun(candidateReadyKind, Candidate{ItemID: req.ItemID, RunID: req.RunID, LaneID: req.LaneID, Worktree: wt, HeadSHA: head})
	appendRun(examinationDoneKind, struct{}{})
	segment := map[string]string{
		"item_id": req.ItemID, "run_id": req.RunID, "lane_id": req.LaneID, "backend": req.Backend,
		"session_id": "11111111-1111-4111-8111-111111111111", "resumed_at": at.Format(time.RFC3339Nano),
	}
	resumed := false
	opts := dirgc.Options{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, HasLiveProcess: func(path string) bool {
		// A was disposable at the snapshot. A new segment has finished by the
		// locked recheck, but the drain hasn't yet examined its checkout.
		if path == b && !resumed {
			appendRun(run.ResumeKind, segment)
			resumed = true
		}
		return false
	}}
	rep, err := dirgc.Run(ctx, PendingCheckoutLanes, opts)
	if err != nil || !resumed || len(rep.Errors) != 0 || len(rep.PrunedWorktrees) != 1 || rep.PrunedWorktrees[0].Path != sibling {
		t.Fatalf("GC during resume: resumed=%v err=%v report=%+v", resumed, err, rep)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("resumed checkout lost: %v", err)
	}
	appendRun(examinationDoneKind, struct{}{})
	appendRun(run.ResumeKind, segment) // A replay must not reopen the examined segment.
	rep, err = dirgc.Run(ctx, PendingCheckoutLanes, opts)
	if err != nil || len(rep.Errors) != 0 || len(rep.PrunedWorktrees) != 1 || rep.PrunedWorktrees[0].Path != wt {
		t.Fatalf("GC after examination: err=%v report=%+v", err, rep)
	}
}

func TestDirGCCollectsReleasedAndRestageableCheckouts(t *testing.T) {
	for _, assigned := range []bool{false, true} {
		f, l := passFixture(t, "item-a")
		l.cfg.ItemWorktrees = true
		d := mustPlan(t, l)[0].decision
		req := d.RunRequest
		_, wt, _, _, head := stageFixtureItemDir(t, f, req.ItemID, req.RunID)
		c := Candidate{ItemID: req.ItemID, RunID: req.RunID, LaneID: req.LaneID, Worktree: wt, HeadSHA: head}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			w := pendingWork{Decision: d, Candidate: &c}
			if err := appendEffect(tx, dispatchStartedKind, req.RunID, w, l.cfg.Now()); err != nil {
				return err
			}
			if err := appendEffect(tx, candidateLaneKind, req.RunID, candidateLane{Candidate: c, Released: true}, l.cfg.Now()); err != nil {
				return err
			}
			if assigned {
				w.NeedsStage = true
				return appendEffect(tx, candidateAssignedKind, req.RunID, w, l.cfg.Now())
			}
			return nil
		})
		rep, err := dirgc.Run(context.Background(), PendingCheckoutLanes, dirgc.Options{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot})
		if err != nil || len(rep.Errors) != 0 || len(rep.PrunedWorktrees) != 1 || rep.PrunedWorktrees[0].Path != wt {
			t.Fatalf("assigned=%v err=%v report=%+v", assigned, err, rep)
		}
		if got := runGit(t, f.root, "rev-parse", "refs/tillr/runs/"+req.RunID); got != head {
			t.Fatalf("run pin = %s, want %s", got, head)
		}
	}
}
