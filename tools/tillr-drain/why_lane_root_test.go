package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/store"
)

// TestWhyWorktreesUseExplicitLaneRoot pins that `why --json --lane-root` measures item
// worktrees under the explicit root the loop was started with, overriding the default.
func TestWhyWorktreesUseExplicitLaneRoot(t *testing.T) {
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	laneRoot := filepath.Join(t.TempDir(), "cli-items")

	if out, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(laneRoot, "item-a", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneRoot, "item-a", "worktree", "a.go"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.Context(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "why", "--root", root, "--store", storePath, "--lane-root", laneRoot, "--json")
	if code != 0 {
		t.Fatalf("why json exit %d:\n%s", code, out)
	}
	var parsed struct {
		drain.WhyAnswer
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal why json: %v\n%s", err, out)
	}
	if parsed.Worktrees == nil {
		t.Fatalf("expected Worktrees in JSON output, got nil:\n%s", out)
	}
	if parsed.Worktrees.OnDisk != 1 || parsed.Worktrees.WorktreeBytes != 2048 || parsed.Worktrees.TotalBytes == 0 {
		t.Fatalf("JSON Worktrees = %+v, want OnDisk 1, WorktreeBytes 2048, non-zero TotalBytes", *parsed.Worktrees)
	}
}

// TestWhyWorktreesUseConfiguredLaneRoot pins that `why --json` measures item worktrees under
// a configured drain.lane_root, the root the loop's budget overshoot check collects under,
// instead of reporting zero from the default root.
func TestWhyWorktreesUseConfiguredLaneRoot(t *testing.T) {
	root := t.TempDir()
	storePath := filepath.Join(root, ".tillr", "state.db")
	laneRoot := filepath.Join(root, "custom-items")

	if out, err := exec.Command("git", "init", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[drain]\nlane_root = \"custom-items\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(laneRoot, "item-a", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneRoot, "item-a", "worktree", "a.go"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.Context(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "why", "--root", root, "--store", storePath, "--json")
	if code != 0 {
		t.Fatalf("why json exit %d:\n%s", code, out)
	}
	var parsed struct {
		drain.WhyAnswer
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal why json: %v\n%s", err, out)
	}
	if parsed.Worktrees == nil {
		t.Fatalf("expected Worktrees in JSON output, got nil:\n%s", out)
	}
	if parsed.Worktrees.OnDisk != 1 || parsed.Worktrees.WorktreeBytes != 2048 || parsed.Worktrees.TotalBytes == 0 {
		t.Fatalf("JSON Worktrees = %+v, want OnDisk 1, WorktreeBytes 2048, non-zero TotalBytes", *parsed.Worktrees)
	}
}
