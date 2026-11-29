package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A lane worktree registered with an abandoned "initializing" lock must not be reused in
// place: the reuse would carry a lock no live process holds into the run, which the
// lock-dead-holder invariant reports. Staging recreates it so the lock is released.
func TestStagingDoesNotReuseAnAbandonedInitializingLock(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", "main")
	spec := StageSpec{LaneID: "item-a", ItemID: "item-a", RunID: "run-item-a-1", Backend: "fixture", WorkingDir: WorktreeDir, BaseSHA: base}
	if err := stager.Stage(ctx, spec); err != nil {
		t.Fatalf("first stage: %v", err)
	}
	wt := filepath.Join(f.laneRoot, "item-a", WorktreeDir)
	runGit(t, f.root, "worktree", "lock", "--reason", "initializing", wt)

	spec.RunID = "run-item-a-2"
	if err := stager.Stage(ctx, spec); err != nil {
		t.Fatalf("restage over the abandoned lock: %v", err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("worktree missing after restage: %v", err)
	}
	gitDir := runGit(t, wt, "rev-parse", "--path-format=absolute", "--git-dir")
	if _, err := os.Stat(filepath.Join(filepath.Clean(trimNL(gitDir)), "locked")); !os.IsNotExist(err) {
		t.Fatalf("the restaged worktree is still locked (stat err = %v)", err)
	}
}

func trimNL(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
