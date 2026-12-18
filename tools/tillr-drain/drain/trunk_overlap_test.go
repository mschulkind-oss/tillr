package drain

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRefreshLanesTrunkOverlapFilteringAndExclusions(t *testing.T) {
	ctx := context.Background()
	f, l, _, _, base, _ := ordinaryCandidateFixture(t)

	// Stage lane-overlap (modifies shared.txt), lane-untracked (creates untracked.txt),
	// lane-disjoint (modifies other.txt), lane-readonly (modifies shared.txt but read-only).
	setupLane := func(lane, item, runID, seat string, readOnly bool, modifyFile, untrackedFile string) {
		t.Helper()
		laneDir := l.laneDirPath(lane)
		wt := filepath.Join(laneDir, WorktreeDir)
		if _, err := os.Stat(wt); os.IsNotExist(err) {
			runGit(t, f.root, "worktree", "add", "--detach", wt, base)
		}
		if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laneDir, ItemBaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if modifyFile != "" {
			writeForkFile(t, filepath.Join(wt, modifyFile), "lane edit\n")
			runGit(t, wt, "add", modifyFile)
		}
		if untrackedFile != "" {
			writeForkFile(t, filepath.Join(wt, untrackedFile), "lane untracked\n")
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO runs(run_id, item_id, lane_id, backend, seat, state, started_at, finished_at) VALUES(?,?,?,?,?,?,?,?)`,
				runID, item, lane, "fixture", seat, "running", "2026-12-02T00:00:00Z", ""); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id) VALUES(?,?,'leased',?)`,
				lane, LaneStateLeased, runID); err != nil {
				return err
			}
			if readOnly {
				if _, err := tx.Exec(`INSERT OR REPLACE INTO read_only_runs(run_id, group_id, item_id, lane_id, settled) VALUES(?,?,?,?,0)`,
					runID, "grp-1", item, lane); err != nil {
					return err
				}
			}
			return nil
		})
	}

	setupLane("lane-1", "item-overlap", "run-overlap-1", "build", false, "shared.txt", "")
	setupLane("lane-untracked", "item-untracked", "run-untracked-1", "build", false, "", "untracked.txt")
	setupLane("lane-disjoint", "item-disjoint", "run-disjoint-1", "build", false, "disjoint.txt", "")
	setupLane("lane-ro", "item-ro", "run-ro-1", "scout", true, "shared.txt", "")

	// Advance trunk with a landed commit touching shared.txt and untracked.txt, plus a refused landing on disjoint.txt.
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "trunk shared\n")
	writeForkFile(t, filepath.Join(f.root, "untracked.txt"), "trunk untracked\n")
	runGit(t, f.root, "add", "shared.txt", "untracked.txt")
	runGit(t, f.root, "commit", "-qm", "land shared and untracked")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, "land.landing", "item", "item-landed", map[string]any{
			"item_id":       "item-landed",
			"result":        "landed",
			"base_ref":      TrunkRef,
			"trunk_before":  base,
			"trunk_after":   tip,
			"changed_paths": []string{"shared.txt", "untracked.txt"},
		}, l.cfg.Now()); err != nil {
			return err
		}
		return appendEffectOn(tx, "land.landing", "item", "item-refused", map[string]any{
			"item_id":       "item-refused",
			"result":        "refused",
			"base_ref":      TrunkRef,
			"trunk_before":  base,
			"trunk_after":   tip,
			"changed_paths": []string{"disjoint.txt"},
		}, l.cfg.Now())
	})

	if err := l.refreshLanesTrunkOverlap(ctx, tip); err != nil {
		t.Fatalf("refreshLanesTrunkOverlap: %v", err)
	}

	// lane-1 (modified shared.txt) receives trunk-overlap.json outside worktree.
	st1, ok, err := trunkgreen.ReadOverlap(l.laneDirPath("lane-1"))
	if err != nil || !ok {
		t.Fatalf("expected trunk-overlap.json on lane-1, got ok=%v err=%v", ok, err)
	}
	if st1.Seq != 1 || st1.TargetSHA != tip || !slices.Equal(st1.OverlappingPaths, []string{"shared.txt"}) {
		t.Fatalf("unexpected lane-1 overlap status: %+v", st1)
	}
	if _, statErr := os.Stat(filepath.Join(l.laneTarget("lane-1"), trunkgreen.OverlapFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("trunk-overlap.json must not be written inside worktree: %v", statErr)
	}

	// lane-untracked (untracked.txt) receives trunk-overlap.json.
	st2, ok, err := trunkgreen.ReadOverlap(l.laneDirPath("lane-untracked"))
	if err != nil || !ok || !slices.Equal(st2.OverlappingPaths, []string{"untracked.txt"}) {
		t.Fatalf("expected untracked overlap on lane-untracked, got ok=%v st=%+v err=%v", ok, st2, err)
	}

	// Disjoint and read-only lanes receive 0 files.
	for _, excluded := range []string{"lane-disjoint", "lane-ro"} {
		if _, ok, _ := trunkgreen.ReadOverlap(l.laneDirPath(excluded)); ok {
			t.Fatalf("expected no trunk-overlap.json on %s", excluded)
		}
	}
}

func TestRefreshLanesTrunkOverlapCapsToGreenRefWhenTrunkRed(t *testing.T) {
	ctx := context.Background()
	f, l, _, _, base, _ := ordinaryCandidateFixture(t)

	setupLane := func(lane, itemID, runID, laneBase, modifyFile string) {
		t.Helper()
		laneDir := l.laneDirPath(lane)
		wt := filepath.Join(laneDir, WorktreeDir)
		if _, err := os.Stat(wt); os.IsNotExist(err) {
			runGit(t, f.root, "worktree", "add", "--detach", wt, laneBase)
		} else {
			runGit(t, wt, "reset", "--hard", laneBase)
		}
		if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(laneBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laneDir, ItemBaseSHAFile), []byte(laneBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(wt, modifyFile), "lane edit\n")
		runGit(t, wt, "add", modifyFile)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO runs(run_id, item_id, lane_id, backend, seat, state, started_at, finished_at) VALUES(?,?,?,?,?,?,?,?)`,
				runID, itemID, lane, "fixture", "build", "running", "2026-12-02T00:00:00Z", ""); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id) VALUES(?,?,'leased',?)`,
				lane, LaneStateLeased, runID)
			return err
		})
	}

	// Land a proved green commit touching shared.txt, then advance refs/tillr/green to it.
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "green change\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "land green shared")
	greenTip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, greenTip)

	// Land a newer red/unproved commit ahead of refs/tillr/green also touching shared.txt.
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "red change\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "land red shared")
	redTip := runGit(t, f.root, "rev-parse", TrunkRef)

	setupLane("lane-1", "item-old-base", "run-old-1", base, "shared.txt")
	setupLane("lane-at-green", "item-green-base", "run-green-1", greenTip, "shared.txt")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, "land.landing", "item", "item-green-landed", map[string]any{
			"item_id":       "item-green-landed",
			"result":        "landed",
			"base_ref":      TrunkRef,
			"trunk_before":  base,
			"trunk_after":   greenTip,
			"changed_paths": []string{"shared.txt"},
		}, l.cfg.Now()); err != nil {
			return err
		}
		return appendEffectOn(tx, "land.landing", "item", "item-red-landed", map[string]any{
			"item_id":       "item-red-landed",
			"result":        "landed",
			"base_ref":      TrunkRef,
			"trunk_before":  greenTip,
			"trunk_after":   redTip,
			"changed_paths": []string{"shared.txt"},
		}, l.cfg.Now().Add(time.Second))
	})

	if err := l.refreshLanesTrunkOverlap(ctx, redTip); err != nil {
		t.Fatalf("refreshLanesTrunkOverlap: %v", err)
	}

	// lane-1 (at base < greenTip < redTip) must be capped to greenTip, never redTip.
	st1, ok, err := trunkgreen.ReadOverlap(l.laneDirPath("lane-1"))
	if err != nil || !ok {
		t.Fatalf("expected trunk-overlap.json on lane-1, got ok=%v err=%v", ok, err)
	}
	if st1.TargetSHA != greenTip {
		t.Fatalf("lane-1 overlap target_sha = %s, want refs/tillr/green %s (not red %s)", st1.TargetSHA, greenTip, redTip)
	}

	// lane-at-green (already at greenTip) must receive no trunk-overlap.json targeting redTip.
	if st2, ok, err := trunkgreen.ReadOverlap(l.laneDirPath("lane-at-green")); err != nil || ok {
		t.Fatalf("lane-at-green should not receive overlap targeting red tip: ok=%v st=%+v err=%v", ok, st2, err)
	}
}

func TestBetweenNodeRebaseTrunkOverlapCapsToGreenRef(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, base, _ := ordinaryCandidateFixture(t)
	laneDir := l.laneDirPath(c.LaneID)

	// Advance trunk: base -> greenTip (refs/tillr/green) -> redTip (main).
	writeForkFile(t, filepath.Join(f.root, "green-file.txt"), "green\n")
	runGit(t, f.root, "add", "green-file.txt")
	runGit(t, f.root, "commit", "-qm", "green commit")
	greenTip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, greenTip)

	writeForkFile(t, filepath.Join(f.root, "red-file.txt"), "red\n")
	runGit(t, f.root, "add", "red-file.txt")
	runGit(t, f.root, "commit", "-qm", "red commit")
	redTip := runGit(t, f.root, "rev-parse", TrunkRef)

	// Seed a pre-existing trunk-overlap.json pointing at redTip ahead of refs/tillr/green.
	if _, wrote, err := trunkgreen.WriteOverlapMonotonic(ctx, f.root, laneDir, trunkgreen.OverlapStatus{
		TargetSHA:        redTip,
		OverlappingPaths: []string{"feature.txt"},
	}); err != nil || !wrote {
		t.Fatalf("WriteOverlapMonotonic: wrote=%v err=%v", wrote, err)
	}

	wf := &Workflow{
		Name: "two-node", Version: 1,
		Stages: []WorkflowStage{
			{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "write"},
		},
	}
	d := Decision{
		ItemID:         c.ItemID,
		LaneID:         c.LaneID,
		Workflow:       wf,
		NodeIndex:      1,
		NodeStartRunID: c.RunID,
	}
	spec := StageSpec{ItemBaseSHA: base, BaseSHA: c.HeadSHA, Continue: true}
	if handled, err := l.betweenNodeRebaseTrunkGreen(ctx, &d, &spec, redTip, &LoopResult{}); err != nil || handled {
		t.Fatalf("betweenNodeRebaseTrunkGreen: handled=%v err=%v", handled, err)
	}
	if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != greenTip {
		t.Fatalf("ItemBaseSHAFile = %s, want refs/tillr/green %s (not red %s)", got, greenTip, redTip)
	}
	if spec.ItemBaseSHA != greenTip {
		t.Fatalf("spec.ItemBaseSHA = %s, want %s", spec.ItemBaseSHA, greenTip)
	}

	// Running again at greenTip with redTip still in trunk-overlap.json must be a no-op.
	headAtGreen := l.laneFile(c.LaneID, BaseSHAFile)
	if handled, err := l.betweenNodeRebaseTrunkGreen(ctx, &d, &spec, redTip, &LoopResult{}); err != nil || handled {
		t.Fatalf("second betweenNodeRebaseTrunkGreen: handled=%v err=%v", handled, err)
	}
	if got := l.laneFile(c.LaneID, ItemBaseSHAFile); got != greenTip {
		t.Fatalf("second ItemBaseSHAFile = %s, want unchanged %s", got, greenTip)
	}
	if got := l.laneFile(c.LaneID, BaseSHAFile); got != headAtGreen {
		t.Fatalf("second BaseSHAFile = %s, want unchanged %s", got, headAtGreen)
	}
}

func TestObserveRunCommittedTracksCleanCommitAndSkipsBase(t *testing.T) {
	ctx := context.Background()
	f, l, _, _, base, _ := ordinaryCandidateFixture(t)

	setupRunningLane := func(lane, item, runID string, makeCommit, makeDirty bool) string {
		t.Helper()
		laneDir := l.laneDirPath(lane)
		wt := filepath.Join(laneDir, WorktreeDir)
		if _, err := os.Stat(wt); os.IsNotExist(err) {
			runGit(t, f.root, "worktree", "add", "--detach", wt, base)
		}
		if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(base+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		head := base
		if makeCommit {
			writeForkFile(t, filepath.Join(wt, "work.txt"), "done\n")
			runGit(t, wt, "add", "work.txt")
			runGit(t, wt, "commit", "-qm", "lane work")
			head = runGit(t, wt, "rev-parse", "HEAD")
		}
		if makeDirty {
			writeForkFile(t, filepath.Join(wt, "untracked.txt"), "wip\n")
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO runs(run_id, item_id, lane_id, backend, seat, state, started_at, finished_at) VALUES(?,?,?,?,?,?,?,?)`,
				runID, item, lane, "fixture", "build", "running", l.cfg.Now().UnixMilli(), 0); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id) VALUES(?,?,'leased',?)`,
				lane, LaneStateLeased, runID); err != nil {
				return err
			}
			return nil
		})
		return head
	}

	setupRunningLane("lane-at-base", "item-base", "run-base", false, true)
	committedHead := setupRunningLane("lane-committed", "item-committed", "run-committed", true, false)

	if err := l.observeRunCommitted(ctx); err != nil {
		t.Fatalf("observeRunCommitted: %v", err)
	}

	countEvents := func(runID, kind string) int {
		t.Helper()
		var n int
		if err := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_type = 'run' AND object_id = ? AND kind = ?`, runID, kind).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if got := countEvents("run-base", "drain.run-committed"); got != 0 {
		t.Fatalf("run-base emitted %d drain.run-committed events, want 0", got)
	}
	if got := countEvents("run-committed", "drain.run-committed"); got != 1 {
		t.Fatalf("run-committed emitted %d drain.run-committed events, want 1 (head %s)", got, committedHead)
	}

	// Within the throttle interval, a second call uses the cached commit state.
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-committed"), WorktreeDir, "dirty.txt"), "more wip\n")
	if err := l.observeRunCommitted(ctx); err != nil {
		t.Fatalf("throttled observeRunCommitted: %v", err)
	}
	if got := countEvents("run-committed", "drain.run-committed-cleared"); got != 0 {
		t.Fatalf("run-committed emitted %d cleared events within throttle interval, want 0", got)
	}

	// Advancing past the throttle interval re-probes and clears the open alert.
	now := l.cfg.Now().Add(defaultRunCommittedPollInterval + time.Second)
	l.cfg.Now = func() time.Time { return now }
	if err := l.observeRunCommitted(ctx); err != nil {
		t.Fatalf("second observeRunCommitted: %v", err)
	}
	if got := countEvents("run-committed", "drain.run-committed-cleared"); got != 1 {
		t.Fatalf("run-committed emitted %d cleared events after dirtying, want 1", got)
	}
}

func TestRefreshLanesTrunkGreenBatchedOverlap(t *testing.T) {
	ctx := context.Background()
	f, l, _, _, base, _ := ordinaryCandidateFixture(t)

	// Advance trunk by 2 commits touching shared.txt and extra.txt.
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "trunk v1\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "land 1")
	tip1 := runGit(t, f.root, "rev-parse", TrunkRef)

	writeForkFile(t, filepath.Join(f.root, "extra.txt"), "trunk v2\n")
	runGit(t, f.root, "add", "extra.txt")
	runGit(t, f.root, "commit", "-qm", "land 2")
	tip2 := runGit(t, f.root, "rev-parse", TrunkRef)

	setupLane := func(lane, item, runID, laneBase, editFile string) {
		t.Helper()
		laneDir := l.laneDirPath(lane)
		wt := filepath.Join(laneDir, WorktreeDir)
		if _, err := os.Stat(wt); os.IsNotExist(err) {
			runGit(t, f.root, "worktree", "add", "--detach", wt, laneBase)
		}
		if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(laneBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laneDir, ItemBaseSHAFile), []byte(laneBase+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if editFile != "" {
			writeForkFile(t, filepath.Join(wt, editFile), "lane edit\n")
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO runs(run_id, item_id, lane_id, backend, seat, state, started_at, finished_at) VALUES(?,?,?,?,?,?,?,?)`,
				runID, item, lane, "fixture", "build", "running", "2026-12-02T00:00:00Z", ""); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id) VALUES(?,?,'leased',?)`,
				lane, LaneStateLeased, runID); err != nil {
				return err
			}
			return nil
		})
	}

	setupLane("lane-behind", "item-behind", "run-behind", base, "shared.txt")
	setupLane("lane-at-tip", "item-at-tip", "run-at-tip", tip2, "shared.txt")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, "land.landing", "item", "item-landed-1", map[string]any{
			"item_id":       "item-landed-1",
			"result":        "landed",
			"base_ref":      TrunkRef,
			"trunk_before":  base,
			"trunk_after":   tip1,
			"changed_paths": []string{"shared.txt"},
		}, l.cfg.Now()); err != nil {
			return err
		}
		return appendEffectOn(tx, "land.landing", "item", "item-landed-2", map[string]any{
			"item_id":       "item-landed-2",
			"result":        "landed",
			"base_ref":      TrunkRef,
			"trunk_before":  tip1,
			"trunk_after":   tip2,
			"changed_paths": []string{"extra.txt"},
		}, l.cfg.Now().Add(time.Second))
	})

	if err := l.refreshLanesTrunkGreen(ctx, tip2); err != nil {
		t.Fatalf("refreshLanesTrunkGreen: %v", err)
	}

	st, ok, err := trunkgreen.ReadOverlap(l.laneDirPath("lane-behind"))
	if err != nil || !ok {
		t.Fatalf("lane-behind ReadOverlap: ok=%v err=%v", ok, err)
	}
	if st.TargetSHA != tip1 || !slices.Equal(st.OverlappingPaths, []string{"shared.txt"}) {
		t.Fatalf("lane-behind overlap = %+v, want target=%s paths=[shared.txt]", st, tip1)
	}
	if _, ok, err := trunkgreen.ReadOverlap(l.laneDirPath("lane-at-tip")); err != nil || ok {
		t.Fatalf("lane-at-tip should have no overlap notice: ok=%v err=%v", ok, err)
	}
}
