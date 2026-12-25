package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestFenceIgnoresGeneratedPackMirrorDriftButRefusesOtherDirt reproduces the refusal the request
// reports: uncommitted pack-docs copies under yolo-packs/.../docs/ and the tillr-loop README left
// in a candidate worktree tripped boundary-scope-escape. Those copies are generated, so the fence
// must clear them and accept the candidate; any other dirt must still be refused.
// writeDriftFile writes body to path, creating its parent directories first.
func writeDriftFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(path), err)
	}
	writeForkFile(t, path, body)
}

func TestFenceIgnoresGeneratedPackMirrorDriftButRefusesOtherDirt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := scratchUnderDurable(t)
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "test")

	const mirror = "yolo-packs/tillr/files/local/share/tillr/"
	docCopy := mirror + "docs/design/landing-principles.md"
	readmeCopy := mirror + "tillr-loop/README.md"
	writeForkFile(t, filepath.Join(root, "candidate.txt"), "base\n")
	writeDriftFile(t, filepath.Join(root, docCopy), "delivered doc\n")
	writeDriftFile(t, filepath.Join(root, readmeCopy), "delivered readme\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "base with pack-docs copies")
	head := runGit(t, root, "rev-parse", "HEAD")

	laneRoot := filepath.Join(root, ".tillr", "lanes")
	laneDir := filepath.Join(laneRoot, "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatalf("creating lane dir: %v", err)
	}
	runGit(t, root, "worktree", "add", "-b", "lane-1", worktree, head)
	fencePath := filepath.Join(laneDir, FenceFile)
	writeForkFile(t, fencePath, "candidate.txt\n")

	loop := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}
	cand := Candidate{ItemID: "item-a", LaneID: "lane-1", RunID: "run-1", Worktree: worktree, BaseSHA: head, HeadSHA: head}

	// Drift the request names: a dirty tracked docs copy, an untracked docs copy, and a dirty README copy.
	writeDriftFile(t, filepath.Join(worktree, docCopy), "edited by pack-docs\n")
	writeDriftFile(t, filepath.Join(worktree, mirror+"docs/design/new-leftover.md"), "leftover\n")
	writeDriftFile(t, filepath.Join(worktree, readmeCopy), "edited readme\n")

	escape, _, err := loop.changeFenceEscapeAt(ctx, cand, fencePath, false)
	if err != nil {
		t.Fatalf("changeFenceEscapeAt: %v", err)
	}
	if escape != "" {
		t.Fatalf("generated pack-mirror drift was refused as a scope escape: %q", escape)
	}
	if got, _ := os.ReadFile(filepath.Join(worktree, docCopy)); string(got) != "delivered doc\n" {
		t.Fatalf("tracked docs copy not restored to HEAD: %q", got)
	}
	if _, err := os.Stat(filepath.Join(worktree, mirror+"docs/design/new-leftover.md")); !os.IsNotExist(err) {
		t.Fatalf("untracked docs copy not removed: %v", err)
	}

	// Dirt that is not a mirror copy must still be refused.
	writeForkFile(t, filepath.Join(worktree, "stray.txt"), "stray\n")
	escape, _, err = loop.changeFenceEscapeAt(ctx, cand, fencePath, false)
	if err != nil {
		t.Fatalf("changeFenceEscapeAt (stray): %v", err)
	}
	if escape == "" {
		t.Fatal("non-mirror untracked dirt was accepted; the fence must still refuse it")
	}
}
