package drain

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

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
