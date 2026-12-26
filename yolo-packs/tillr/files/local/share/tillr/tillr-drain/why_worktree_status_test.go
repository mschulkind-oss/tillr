package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyWorktreeStatusReportsCountsAndBytes(t *testing.T) {
	ctx := t.Context()
	// Run logs live under the Tier-2 scratch directory when TILLR_SCRATCH_DIR is set (as in a
	// jail), so pin it empty to keep the run log at <root>/.tillr/loop, as the test expects.
	t.Setenv("TILLR_SCRATCH_DIR", "")
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	laneRoot := filepath.Join(root, ".tillr", "items")

	if out, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[worktrees]\nmax_count = 6\ndisk_budget_bytes = 1048576\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create 1 in-use item worktree + scratch, 1 idle item worktree + scratch, and 1 run log.
	if err := os.MkdirAll(filepath.Join(laneRoot, "item-live", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(laneRoot, "item-live", "scratch", "run-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneRoot, "item-live", "worktree", "a.go"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneRoot, "item-live", "scratch", "run-1", "out.bin"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(laneRoot, "item-idle", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneRoot, "item-idle", "worktree", "b.go"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".tillr", "loop", "run-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr", "loop", "run-1", "run-1.log"), make([]byte, 512), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"lane-1", "lane-2"} {
			if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES(?, ?)`, id, run.LaneStateIdle); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('item-live', 'leased', 'run-1', ?)`, now+60000); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Test human output.
	code, outBytes := invoke(t, "why", "--root", root, "--store", storePath)
	out := string(outBytes)
	if code != 0 {
		t.Fatalf("why human exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "worktrees: 2 active (1 in use, 1 idle; no count limit, disk check only)") {
		t.Fatalf("human output missing worktrees summary:\n%s", out)
	}
	if !strings.Contains(out, "512 B run logs") {
		t.Fatalf("human output missing run logs bytes:\n%s", out)
	}
	for _, want := range []string{
		"largest worktrees:",
		filepath.Join(laneRoot, "item-live", "worktree") + " (2.0 KiB, in use)",
		filepath.Join(laneRoot, "item-idle", "worktree") + " (1.0 KiB, idle)",
		"largest scratch:",
		filepath.Join(laneRoot, "item-live", "scratch", "run-1") + " (4.0 KiB, in use)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("human output missing %q:\n%s", want, out)
		}
	}

	// Test JSON output.
	code, jsonOut := invoke(t, "why", "--root", root, "--store", storePath, "--json")
	if code != 0 {
		t.Fatalf("why json exit %d:\n%s", code, jsonOut)
	}
	var parsed struct {
		drain.WhyAnswer
	}
	if err := json.Unmarshal(jsonOut, &parsed); err != nil {
		t.Fatalf("unmarshal why json: %v\n%s", err, jsonOut)
	}
	if parsed.Worktrees == nil {
		t.Fatalf("expected Worktrees in JSON output, got nil:\n%s", jsonOut)
	}
	want := worktreebudget.Snapshot{
		OnDisk:          2,
		InUse:           1,
		Idle:            1,
		CountLimit:      0,
		WorktreeBytes:   3072,
		ScratchBytes:    4096,
		TotalBytes:      7168,
		DiskBudgetBytes: 1048576,
		RunLogBytes:     512,
	}
	if parsed.Worktrees.OnDisk != want.OnDisk ||
		parsed.Worktrees.InUse != want.InUse ||
		parsed.Worktrees.Idle != want.Idle ||
		parsed.Worktrees.CountLimit != want.CountLimit ||
		parsed.Worktrees.WorktreeBytes != want.WorktreeBytes ||
		parsed.Worktrees.ScratchBytes != want.ScratchBytes ||
		parsed.Worktrees.TotalBytes != want.TotalBytes ||
		parsed.Worktrees.DiskBudgetBytes != want.DiskBudgetBytes ||
		parsed.Worktrees.RunLogBytes != want.RunLogBytes {
		t.Fatalf("JSON Worktrees = %+v, want %+v", *parsed.Worktrees, want)
	}
	if len(parsed.Worktrees.LargestWorktrees) != 2 ||
		parsed.Worktrees.LargestWorktrees[0].Path != filepath.Join(laneRoot, "item-live", "worktree") ||
		!parsed.Worktrees.LargestWorktrees[0].InUse ||
		parsed.Worktrees.LargestWorktrees[1].Path != filepath.Join(laneRoot, "item-idle", "worktree") ||
		parsed.Worktrees.LargestWorktrees[1].InUse {
		t.Fatalf("JSON Worktrees.LargestWorktrees = %+v", parsed.Worktrees.LargestWorktrees)
	}
	if len(parsed.Worktrees.LargestScratch) != 1 ||
		parsed.Worktrees.LargestScratch[0].Path != filepath.Join(laneRoot, "item-live", "scratch", "run-1") ||
		!parsed.Worktrees.LargestScratch[0].InUse {
		t.Fatalf("JSON Worktrees.LargestScratch = %+v", parsed.Worktrees.LargestScratch)
	}
}

// TestWhyWorktreeStatusCountsUnsettledReadOnlyLaneInUse pins the shared store-backed in_use
// classification (D-WBE5): an item lane whose read-only run is unsettled holds its worktree
// in use, exactly as drain.worktree-budget-overshoot reports it, even though its lanes row is idle.
func TestWhyWorktreeStatusCountsUnsettledReadOnlyLaneInUse(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	laneRoot := filepath.Join(root, ".tillr", "items")

	if out, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[worktrees]\nmax_count = 6\ndisk_budget_bytes = 1048576\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(laneRoot, "item-ro", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneRoot, "item-ro", "worktree", "r.go"), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES('item-ro', 'read only', 'in-queue', 1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES('item-ro', ?)`, run.LaneStateIdle); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO read_only_runs(run_id, group_id, item_id, lane_id, settled) VALUES('ro-1', 'grp-1', 'item-ro', 'item-ro', 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, outBytes := invoke(t, "why", "--root", root, "--store", storePath)
	out := string(outBytes)
	if code != 0 {
		t.Fatalf("why human exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "worktrees: 1 active (1 in use, 0 idle; no count limit, disk check only)") {
		t.Fatalf("unsettled read-only lane should count as in use:\n%s", out)
	}
	if want := filepath.Join(laneRoot, "item-ro", "worktree") + " (1.0 KiB, in use)"; !strings.Contains(out, want) {
		t.Fatalf("human output missing %q:\n%s", want, out)
	}
}
