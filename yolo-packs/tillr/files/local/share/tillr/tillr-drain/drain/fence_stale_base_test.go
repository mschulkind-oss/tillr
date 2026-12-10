package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFenceCleanWorktreeAtNewerTrunkPastStaleBaseHasNoScopeEscape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")

	writeForkFile(t, filepath.Join(root, "candidate.txt"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "base trunk")
	oldTrunk := runGit(t, root, "rev-parse", "HEAD")

	// Create a stale unlanded commit branched off oldTrunk to simulate a prior
	// attempt / objector base that is not an ancestor of the newer trunk tip.
	runGit(t, root, "checkout", "-qb", "stale-attempt", oldTrunk)
	writeForkFile(t, filepath.Join(root, "stale.txt"), "stale\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "stale unlanded commit")
	staleUnlanded := runGit(t, root, "rev-parse", "HEAD")

	// Advance main past oldTrunk touching a file outside the node's write_scope.
	runGit(t, root, "checkout", "-q", "main")
	if err := os.MkdirAll(filepath.Join(root, "docs", "design"), 0o755); err != nil {
		t.Fatalf("creating docs/design: %v", err)
	}
	writeForkFile(t, filepath.Join(root, "docs", "design", "stencil-plan.md"), "# Stencil Plan\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "unrelated trunk commit")
	newTrunk := runGit(t, root, "rev-parse", "HEAD")

	laneRoot := filepath.Join(root, ".tillr", "lanes")
	laneDir := filepath.Join(laneRoot, "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatalf("creating lane dir: %v", err)
	}
	runGit(t, root, "worktree", "add", "-b", "lane-1", worktree, newTrunk)
	fencePath := filepath.Join(laneDir, FenceFile)
	writeForkFile(t, fencePath, "candidate.txt\n")

	loop := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}

	for _, tc := range []struct {
		name    string
		baseSHA string
	}{
		{name: "stale older trunk base", baseSHA: oldTrunk},
		{name: "stale unlanded base", baseSHA: staleUnlanded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cand := Candidate{
				ItemID:   "item-a",
				LaneID:   "lane-1",
				RunID:    "run-1",
				Worktree: worktree,
				BaseSHA:  tc.baseSHA,
				HeadSHA:  newTrunk,
			}
			escape, escaped, err := loop.changeFenceEscapeAt(ctx, cand, fencePath, false)
			if err != nil {
				t.Fatalf("changeFenceEscapeAt: %v", err)
			}
			if escape != "" || len(escaped) != 0 {
				t.Fatalf("clean worktree at newer trunk produced scope escape: detail=%q escaped=%v", escape, escaped)
			}
		})
	}
}

func TestFenceRealEscapeOnTopOfNewerTrunkStillCaught(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")

	writeForkFile(t, filepath.Join(root, "candidate.txt"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "base trunk")
	oldTrunk := runGit(t, root, "rev-parse", "HEAD")

	runGit(t, root, "checkout", "-qb", "stale-attempt", oldTrunk)
	writeForkFile(t, filepath.Join(root, "stale.txt"), "stale\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "stale unlanded commit")
	staleUnlanded := runGit(t, root, "rev-parse", "HEAD")

	runGit(t, root, "checkout", "-q", "main")
	if err := os.MkdirAll(filepath.Join(root, "docs", "design"), 0o755); err != nil {
		t.Fatalf("creating docs/design: %v", err)
	}
	writeForkFile(t, filepath.Join(root, "docs", "design", "stencil-plan.md"), "# Stencil Plan\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "unrelated trunk commit")
	newTrunk := runGit(t, root, "rev-parse", "HEAD")

	laneRoot := filepath.Join(root, ".tillr", "lanes")
	laneDir := filepath.Join(laneRoot, "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatalf("creating lane dir: %v", err)
	}
	runGit(t, root, "worktree", "add", "-b", "lane-1", worktree, newTrunk)
	fencePath := filepath.Join(laneDir, FenceFile)
	writeForkFile(t, fencePath, "candidate.txt\n")

	// Commit a real change outside write_scope on top of newTrunk.
	writeForkFile(t, filepath.Join(worktree, "outside.txt"), "escape\n")
	runGit(t, worktree, "add", "outside.txt")
	runGit(t, worktree, "commit", "-qm", "lane escape commit")
	escapeHead := runGit(t, worktree, "rev-parse", "HEAD")

	loop := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}

	for _, tc := range []struct {
		name    string
		baseSHA string
	}{
		{name: "stale older trunk base", baseSHA: oldTrunk},
		{name: "stale unlanded base", baseSHA: staleUnlanded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cand := Candidate{
				ItemID:   "item-a",
				LaneID:   "lane-1",
				RunID:    "run-1",
				Worktree: worktree,
				BaseSHA:  tc.baseSHA,
				HeadSHA:  escapeHead,
			}
			escape, escaped, err := loop.changeFenceEscapeAt(ctx, cand, fencePath, false)
			if err != nil {
				t.Fatalf("changeFenceEscapeAt: %v", err)
			}
			if !strings.Contains(escape, ScopeEscape) || !strings.Contains(escape, "outside.txt") {
				t.Fatalf("expected boundary-scope-escape for outside.txt, got detail=%q escaped=%v", escape, escaped)
			}
			for _, p := range escaped {
				if strings.Contains(p, "stencil-plan.md") {
					t.Fatalf("unrelated trunk file leaked into escaped paths: %v", escaped)
				}
			}
		})
	}
}

func TestFenceStageSyncsBaseSHAToCheckedOutTrunkHead(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	oldTrunk := runGit(t, f.root, "rev-parse", "main")

	// Advance trunk with an unrelated doc commit.
	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatalf("creating docs/design: %v", err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "stencil-plan.md"), "# Stencil Plan\n")
	runGit(t, f.root, "add", "docs/design/stencil-plan.md")
	runGit(t, f.root, "commit", "-qm", "advance trunk")
	newTrunk := runGit(t, f.root, "rev-parse", "main")
	runGit(t, f.root, "update-ref", GreenRef, newTrunk)

	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}

	// Case 1: Fresh/reused staging where worktree checks out newTrunk (via KeptHeadSHA)
	// while KeptItemBaseSHA holds the stale older trunk commit.
	spec := StageSpec{
		LaneID:          "lane-1",
		ItemID:          "item-a",
		RunID:           "run-sync-1",
		Backend:         "codex",
		WorkingDir:      "worktree",
		BaseSHA:         oldTrunk,
		KeptHeadSHA:     newTrunk,
		KeptItemBaseSHA: oldTrunk,
	}
	if err := stager.Stage(ctx, spec); err != nil {
		t.Fatalf("Stage (kept trunk head): %v", err)
	}
	laneDir := l.laneDirPath("lane-1")
	runDir := RunDir(f.root, "run-sync-1")
	for _, path := range []string{
		filepath.Join(laneDir, BaseSHAFile),
		filepath.Join(laneDir, ItemBaseSHAFile),
		filepath.Join(runDir, BaseSHAFile),
		filepath.Join(runDir, ItemBaseSHAFile),
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		if got := strings.TrimSpace(string(raw)); got != newTrunk {
			t.Fatalf("%s = %q, want %q (checked-out trunk HEAD)", path, got, newTrunk)
		}
	}

	// Case 2: Continued staging where the lane's files hold stale oldTrunk while
	// the worktree is already cleanly at newTrunk.
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), oldTrunk+"\n")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), oldTrunk+"\n")
	contSpec := StageSpec{
		LaneID:     "lane-1",
		ItemID:     "item-a",
		RunID:      "run-sync-2",
		Backend:    "codex",
		WorkingDir: "worktree",
		BaseSHA:    oldTrunk,
		Continue:   true,
	}
	if err := stager.Stage(ctx, contSpec); err != nil {
		t.Fatalf("Stage (continue at newer trunk): %v", err)
	}
	runDir2 := RunDir(f.root, "run-sync-2")
	for _, path := range []string{
		filepath.Join(laneDir, BaseSHAFile),
		filepath.Join(laneDir, ItemBaseSHAFile),
		filepath.Join(runDir2, BaseSHAFile),
		filepath.Join(runDir2, ItemBaseSHAFile),
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		if got := strings.TrimSpace(string(raw)); got != newTrunk {
			t.Fatalf("%s = %q, want %q (checked-out trunk HEAD)", path, got, newTrunk)
		}
	}
}
