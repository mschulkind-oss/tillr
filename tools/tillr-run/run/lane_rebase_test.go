package run

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func setupLaneRebaseRepo(t *testing.T) (repoRoot, laneDir, worktree, durableDir, baseSHA string) {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-b", "main")
	runGit(t, root, "config", "user.name", "Test")
	runGit(t, root, "config", "user.email", "test@example.com")

	writeFile(t, filepath.Join(root, "base.txt"), "base\n")
	writeFile(t, filepath.Join(root, "shared.txt"), "line1\nline2\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "base")
	baseSHA = strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))

	laneDir = filepath.Join(root, ".tillr", "lanes", "lane-1")
	worktree = filepath.Join(laneDir, "worktree")
	durableDir = filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "worktree", "add", "-b", "lane/item-1", worktree, baseSHA)
	runGit(t, worktree, "config", "user.name", "Test")
	runGit(t, worktree, "config", "user.email", "test@example.com")
	writeFile(t, filepath.Join(laneDir, "base_sha"), baseSHA+"\n")
	writeFile(t, filepath.Join(laneDir, "item_base_sha"), baseSHA+"\n")
	return root, laneDir, worktree, durableDir, baseSHA
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return string(out)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeTrunkGreenJSON(t *testing.T, laneDir, stagedBase, targetSHA string, seq int) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"seq":             seq,
		"state":           "green-advanced",
		"staged_base_sha": stagedBase,
		"target_sha":      targetSHA,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(laneDir, "trunk-green.json"), string(raw)+"\n")
}

func TestLaneRebaseCleanAutostashAndSupersession(t *testing.T) {
	root, laneDir, worktree, durableDir, baseSHA := setupLaneRebaseRepo(t)

	// Advance main with a non-conflicting commit.
	writeFile(t, filepath.Join(root, "trunk.txt"), "trunk\n")
	runGit(t, root, "add", "trunk.txt")
	runGit(t, root, "commit", "-m", "trunk advance")
	targetSHA := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	writeTrunkGreenJSON(t, laneDir, baseSHA, targetSHA, 2)

	// Worker commits a change and leaves an uncommitted file (to test --autostash).
	writeFile(t, filepath.Join(worktree, "worker.txt"), "worker\n")
	runGit(t, worktree, "add", "worker.txt")
	runGit(t, worktree, "commit", "-m", "worker commit")
	origHead := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))
	writeFile(t, filepath.Join(worktree, "base.txt"), "dirty autostash\n")

	res, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	})
	if err != nil {
		t.Fatalf("LaneRebase: %v", err)
	}
	if res.Status != "rebased" || res.EffectiveBaseSHA != targetSHA || res.RebasedFromHead != origHead {
		t.Fatalf("unexpected result: %+v", res)
	}
	// Autostash should be restored.
	dirtyBytes, err := os.ReadFile(filepath.Join(worktree, "base.txt"))
	if err != nil || string(dirtyBytes) != "dirty autostash\n" {
		t.Fatalf("autostash lost: %q err=%v", string(dirtyBytes), err)
	}
	// rebased-base.json must exist in durableDir.
	rb, ok, err := ReadRebasedBase(durableDir)
	if err != nil || !ok || rb.EffectiveBaseSHA != targetSHA || rb.TrunkGreenSeq != 2 {
		t.Fatalf("unexpected rebased-base.json: ok=%v err=%v rb=%+v", ok, err, rb)
	}

	// Now test supersession: trunk already has the worker's exact commit.
	runGit(t, worktree, "checkout", "--", "base.txt")
	writeFile(t, filepath.Join(root, "worker2.txt"), "same\n")
	runGit(t, root, "add", "worker2.txt")
	runGit(t, root, "commit", "-m", "same change on trunk")
	target2 := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	writeTrunkGreenJSON(t, laneDir, baseSHA, target2, 3)

	// Reset worktree to targetSHA + same worker2.txt commit.
	runGit(t, worktree, "reset", "--hard", targetSHA)
	writeFile(t, filepath.Join(worktree, "worker2.txt"), "same\n")
	runGit(t, worktree, "add", "worker2.txt")
	runGit(t, worktree, "commit", "-m", "same change on lane")

	res2, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	})
	if err != nil {
		t.Fatalf("LaneRebase supersession: %v", err)
	}
	if res2.Status != "superseded" || res2.RebasedToHead != target2 {
		t.Fatalf("expected superseded at %s, got %+v", target2, res2)
	}
}

func TestLaneRebaseConflictCleanAbortAndReconcile(t *testing.T) {
	root, laneDir, worktree, durableDir, baseSHA := setupLaneRebaseRepo(t)

	// Conflicting edit on main.
	writeFile(t, filepath.Join(root, "shared.txt"), "trunk-edit\nline2\n")
	runGit(t, root, "add", "shared.txt")
	runGit(t, root, "commit", "-m", "trunk shared edit")
	targetSHA := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	writeTrunkGreenJSON(t, laneDir, baseSHA, targetSHA, 4)

	// Conflicting edit on lane + dirty untracked/tracked change.
	writeFile(t, filepath.Join(worktree, "shared.txt"), "worker-edit\nline2\n")
	runGit(t, worktree, "add", "shared.txt")
	runGit(t, worktree, "commit", "-m", "worker shared edit")
	origHead := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))
	writeFile(t, filepath.Join(worktree, "base.txt"), "keep-me\n")

	// Without --reconcile: aborts byte-for-byte cleanly, no rebased-base.json.
	res, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	})
	if err == nil {
		t.Fatal("expected conflict error without --reconcile")
	}
	if res.Status != "conflict" || len(res.ConflictingPaths) != 1 || res.ConflictingPaths[0] != "shared.txt" {
		t.Fatalf("unexpected conflict result: %+v", res)
	}
	if gotHead := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD")); gotHead != origHead {
		t.Fatalf("HEAD after abort = %s, want %s", gotHead, origHead)
	}
	if gotDirty, _ := os.ReadFile(filepath.Join(worktree, "base.txt")); string(gotDirty) != "keep-me\n" {
		t.Fatalf("dirty file not restored after abort: %q", string(gotDirty))
	}
	if _, ok, _ := ReadRebasedBase(durableDir); ok {
		t.Fatal("rebased-base.json must not be written on aborted conflict")
	}

	// With --reconcile: advances rebased-base.json to targetSHA and materializes conflict markers.
	recRes, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
		Reconcile:  true,
	})
	if err != nil {
		t.Fatalf("LaneRebase --reconcile: %v", err)
	}
	if recRes.Status != "reconciled" || recRes.EffectiveBaseSHA != targetSHA {
		t.Fatalf("unexpected reconcile result: %+v", recRes)
	}
	if gotHead := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD")); gotHead != targetSHA {
		t.Fatalf("HEAD after --reconcile = %s, want %s", gotHead, targetSHA)
	}
	sharedBytes, _ := os.ReadFile(filepath.Join(worktree, "shared.txt"))
	if !strings.Contains(string(sharedBytes), "<<<<<<<") {
		t.Fatalf("expected conflict markers in shared.txt, got:\n%s", string(sharedBytes))
	}
	rb, ok, err := ReadRebasedBase(durableDir)
	if err != nil || !ok || !rb.Reconciled || rb.EffectiveBaseSHA != targetSHA || rb.RebasedFromHead != origHead {
		t.Fatalf("unexpected rebased-base.json after --reconcile: ok=%v err=%v rb=%+v", ok, err, rb)
	}
}

func TestLaneRebaseRejectsForgedOrNonTrunkTargets(t *testing.T) {
	root, laneDir, worktree, durableDir, baseSHA := setupLaneRebaseRepo(t)

	// Create a non-trunk branch commit.
	runGit(t, root, "checkout", "-b", "forged-branch", baseSHA)
	writeFile(t, filepath.Join(root, "forged.txt"), "forged\n")
	runGit(t, root, "add", "forged.txt")
	runGit(t, root, "commit", "-m", "forged")
	forgedSHA := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	runGit(t, root, "checkout", "main")

	writeTrunkGreenJSON(t, laneDir, baseSHA, forgedSHA, 1)
	if _, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	}); err == nil || !strings.Contains(err.Error(), "refs/heads/main") {
		t.Fatalf("expected non-trunk refusal, got %v", err)
	}

	// Non-existent SHA.
	writeTrunkGreenJSON(t, laneDir, baseSHA, strings.Repeat("a", 40), 2)
	if _, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	}); err == nil {
		t.Fatal("expected refusal for unknown commit")
	}
}
