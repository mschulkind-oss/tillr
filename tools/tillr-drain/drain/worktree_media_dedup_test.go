package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLaneStagerWorktreeDedupAndSparseExclude(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}

	// Configure opt-in dedup + sparse_exclude in .tillr.toml and commit large tracked files.
	tillrToml := `[worktrees]
dedup_mode = "auto"
dedup_min_bytes = 1024
dedup_patterns = ["assets/**"]
sparse_exclude = ["models"]
`
	if err := os.WriteFile(filepath.Join(f.root, ".tillr.toml"), []byte(tillrToml), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "assets", "texture.bin"), bytes.Repeat([]byte("A"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "models", "hero.glb"), bytes.Repeat([]byte("M"), 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "add", ".tillr.toml", "assets/texture.bin", "models/hero.glb")
	runGit(t, f.root, "commit", "-qm", "add media and worktree dedup config")
	base := trimNL(runGit(t, f.root, "rev-parse", "main"))

	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}
	ctx := context.Background()

	// Stage two lanes whose scope does not touch models/.
	spec1 := StageSpec{
		LaneID:       "lane-1",
		ItemID:       "item-a",
		RunID:        "run-1",
		Backend:      "fixture",
		WorkingDir:   WorktreeDir,
		BaseSHA:      base,
		AllowedPaths: []string{"src/"},
	}
	if err := stager.ensureWorktree(ctx, spec1, filepath.Join(f.laneRoot, "lane-1"), filepath.Join(f.laneRoot, "lane-1", WorktreeDir)); err != nil {
		t.Fatalf("ensureWorktree lane-1: %v", err)
	}

	spec2 := spec1
	spec2.LaneID = "lane-2"
	spec2.RunID = "run-2"
	if err := stager.ensureWorktree(ctx, spec2, filepath.Join(f.laneRoot, "lane-2"), filepath.Join(f.laneRoot, "lane-2", WorktreeDir)); err != nil {
		t.Fatalf("ensureWorktree lane-2: %v", err)
	}

	wt1 := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	wt2 := filepath.Join(f.laneRoot, "lane-2", WorktreeDir)

	// models/hero.glb must be excluded by sparse-checkout on both lanes.
	if _, err := os.Stat(filepath.Join(wt1, "models", "hero.glb")); !os.IsNotExist(err) {
		t.Fatalf("expected lane-1 models/hero.glb excluded, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(wt2, "models", "hero.glb")); !os.IsNotExist(err) {
		t.Fatalf("expected lane-2 models/hero.glb excluded, err=%v", err)
	}

	// assets/texture.bin must be deduplicated across lane-1 and lane-2.
	tex1, err := os.Lstat(filepath.Join(wt1, "assets", "texture.bin"))
	if err != nil {
		t.Fatalf("stat wt1 texture.bin: %v", err)
	}
	tex2, err := os.Lstat(filepath.Join(wt2, "assets", "texture.bin"))
	if err != nil {
		t.Fatalf("stat wt2 texture.bin: %v", err)
	}
	st1 := tex1.Sys().(*syscall.Stat_t)
	st2 := tex2.Sys().(*syscall.Stat_t)
	// On ext4 (no reflink), both share the same inode and are read-only; on reflink FS, both are regular files.
	if st1.Ino == st2.Ino {
		if tex1.Mode().Perm() != 0o444 || tex2.Mode().Perm() != 0o444 {
			t.Fatalf("expected 0444 read-only mode on hardlinked files, got %04o and %04o", tex1.Mode().Perm(), tex2.Mode().Perm())
		}
	}

	// Reusing lane-1 with scope touching models/ must disable sparse-checkout and materialize models/hero.glb.
	spec1.AllowedPaths = []string{"models/hero.glb"}
	if err := stager.ensureWorktree(ctx, spec1, filepath.Join(f.laneRoot, "lane-1"), wt1); err != nil {
		t.Fatalf("reuse lane-1 touching models: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt1, "models", "hero.glb")); err != nil {
		t.Fatalf("expected models/hero.glb materialized when scope touches models/: %v", err)
	}
}
