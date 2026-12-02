package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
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
			if _, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, run_id) VALUES(?,?,?)`, spec.lane, LaneStateLeased, spec.runID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES(?,?,?,?,?,?,?)`, "run-ordinary-1", "item-spare", "lane-1", "fixture", "running", "2026-12-02T00:00:00Z", ""); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO lanes(lane_id, state, run_id) VALUES(?,?,?)`, "lane-1", LaneStateLeased, "run-ordinary-1")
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
