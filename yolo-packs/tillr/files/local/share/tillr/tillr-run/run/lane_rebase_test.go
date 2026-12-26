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

func writeFailingGitWrapper(t *testing.T, operation string) (gitBin, logPath string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gitBin = filepath.Join(dir, "git")
	logPath = filepath.Join(dir, "commands.log")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$TILLR_TEST_GIT_LOG"
case "$TILLR_TEST_GIT_FAIL" in
  status)
    if [ "${3-}" = status ]; then echo 'forced status failure' >&2; exit 91; fi ;;
  stash-push)
    if [ "${3-}" = stash ] && [ "${4-}" = push ]; then echo 'forced stash push failure' >&2; exit 92; fi ;;
  apply)
    if [ "${3-}" = apply ]; then echo 'forced apply failure' >&2; exit 93; fi ;;
  stash-pop)
    if [ "${3-}" = stash ] && [ "${4-}" = pop ]; then echo 'forced stash pop failure' >&2; exit 94; fi ;;
esac
exec ` + realGit + ` "$@"
`
	writeFile(t, gitBin, script)
	if err := os.Chmod(gitBin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_TEST_GIT_FAIL", operation)
	t.Setenv("TILLR_TEST_GIT_LOG", logPath)
	return gitBin, logPath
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

func TestReconcileRefusesResetWhenStatusOrStashFails(t *testing.T) {
	for _, operation := range []string{"status", "stash-push"} {
		t.Run(operation, func(t *testing.T) {
			root, _, worktree, durableDir, base := setupLaneRebaseRepo(t)
			writeFile(t, filepath.Join(worktree, "worker.txt"), "worker\n")
			runGit(t, worktree, "add", "worker.txt")
			runGit(t, worktree, "commit", "-m", "worker commit")
			origHead := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))
			writeFile(t, filepath.Join(worktree, "base.txt"), "dirty\n")

			writeFile(t, filepath.Join(root, "trunk.txt"), "trunk\n")
			runGit(t, root, "add", "trunk.txt")
			runGit(t, root, "commit", "-m", "trunk commit")
			target := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
			gitBin, logPath := writeFailingGitWrapper(t, operation)

			_, err := reconcileOntoTarget(context.Background(), gitBin, worktree, durableDir, base, base, base, origHead, target, 0, 0, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "forced "+strings.ReplaceAll(operation, "-", " ")+" failure") {
				t.Fatalf("reconcile error = %v, want forced %s failure", err, operation)
			}
			if got := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD")); got != origHead {
				t.Fatalf("HEAD = %s, want preserved %s", got, origHead)
			}
			if got, _ := os.ReadFile(filepath.Join(worktree, "base.txt")); string(got) != "dirty\n" {
				t.Fatalf("dirty tracked work was not preserved: %q", string(got))
			}
			commands, readErr := os.ReadFile(logPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if strings.Contains(string(commands), " reset --hard ") {
				t.Fatalf("git reset --hard ran despite %s failure:\n%s", operation, commands)
			}
		})
	}
}

func TestReconcileReturnsOperationFailureWithoutConflicts(t *testing.T) {
	for _, operation := range []string{"apply", "stash-pop"} {
		t.Run(operation, func(t *testing.T) {
			root, _, worktree, durableDir, base := setupLaneRebaseRepo(t)
			writeFile(t, filepath.Join(worktree, "worker.txt"), "worker\n")
			runGit(t, worktree, "add", "worker.txt")
			runGit(t, worktree, "commit", "-m", "worker commit")
			origHead := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))
			writeFile(t, filepath.Join(worktree, "base.txt"), "dirty\n")

			writeFile(t, filepath.Join(root, "trunk.txt"), "trunk\n")
			runGit(t, root, "add", "trunk.txt")
			runGit(t, root, "commit", "-m", "trunk commit")
			target := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
			gitBin, _ := writeFailingGitWrapper(t, operation)
			rebaseFrom := base
			if operation == "stash-pop" {
				rebaseFrom = origHead
			}

			_, err := reconcileOntoTarget(context.Background(), gitBin, worktree, durableDir, base, base, rebaseFrom, origHead, target, 0, 0, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "forced "+strings.ReplaceAll(operation, "-", " ")+" failure") {
				t.Fatalf("reconcile error = %v, want forced %s failure", err, operation)
			}
			note, readErr := os.ReadFile(filepath.Join(durableDir, "reconcile-orig-head"))
			if readErr != nil || strings.TrimSpace(string(note)) != origHead {
				t.Fatalf("recovery note = %q, err=%v, want %s", string(note), readErr, origHead)
			}
			if _, ok, readErr := ReadRebasedBase(durableDir); readErr != nil || ok {
				t.Fatalf("rebased-base state written after failure: ok=%v err=%v", ok, readErr)
			}
			if conflicts := runGit(t, worktree, "diff", "--name-only", "--diff-filter=U"); strings.TrimSpace(conflicts) != "" {
				t.Fatalf("unexpected unmerged paths: %q", conflicts)
			}
			if strings.TrimSpace(runGit(t, worktree, "stash", "list")) == "" {
				t.Fatalf("failed %s did not retain the stash", operation)
			}
		})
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

func TestLaneRebaseMultiNodeMapsNodeBaseSHA(t *testing.T) {
	root, laneDir, worktree, durableDir, itemBase := setupLaneRebaseRepo(t)

	// Node 1 commits C1 on top of itemBase.
	writeFile(t, filepath.Join(worktree, "node1.txt"), "node 1\n")
	runGit(t, worktree, "add", "node1.txt")
	runGit(t, worktree, "commit", "-m", "node 1 work")
	c1 := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))

	// Stage node 2 with base_sha = C1 (NodeBaseSHA) and item_base_sha = itemBase.
	writeFile(t, filepath.Join(laneDir, "base_sha"), c1+"\n")
	writeFile(t, filepath.Join(laneDir, "item_base_sha"), itemBase+"\n")
	t.Setenv("TILLR_GOAL_BASE", c1)

	// Node 2 commits C2 on top of C1.
	writeFile(t, filepath.Join(worktree, "node2.txt"), "node 2\n")
	runGit(t, worktree, "add", "node2.txt")
	runGit(t, worktree, "commit", "-m", "node 2 work")
	c2 := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))

	// Advance main with a non-conflicting commit and write trunk-green.json.
	writeFile(t, filepath.Join(root, "trunk.txt"), "trunk\n")
	runGit(t, root, "add", "trunk.txt")
	runGit(t, root, "commit", "-m", "trunk advance")
	targetSHA := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	writeTrunkGreenJSON(t, laneDir, itemBase, targetSHA, 4)

	refsBefore := strings.TrimSpace(runGit(t, root, "for-each-ref", "--format=%(refname)"))

	res, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
	})
	if err != nil {
		t.Fatalf("LaneRebase multi-node: %v", err)
	}
	if res.Status != "rebased" {
		t.Fatalf("status = %q, want rebased (%+v)", res.Status, res)
	}
	if res.StagedBaseSHA != itemBase {
		t.Fatalf("StagedBaseSHA = %s, want %s", res.StagedBaseSHA, itemBase)
	}
	if res.EffectiveBaseSHA != targetSHA {
		t.Fatalf("EffectiveBaseSHA = %s, want %s", res.EffectiveBaseSHA, targetSHA)
	}
	if res.EffectiveNodeBaseSHA == "" || res.EffectiveNodeBaseSHA == c1 || res.EffectiveNodeBaseSHA == targetSHA || res.EffectiveNodeBaseSHA == res.RebasedToHead {
		t.Fatalf("EffectiveNodeBaseSHA = %q, want distinct rewritten C1' between %s and %s", res.EffectiveNodeBaseSHA, targetSHA, res.RebasedToHead)
	}
	if res.RebasedFromHead != c2 {
		t.Fatalf("RebasedFromHead = %s, want %s", res.RebasedFromHead, c2)
	}

	// Verify C1' only contains node1.txt relative to targetSHA, and C1'..HEAD only contains node2.txt.
	node1Diff := strings.TrimSpace(runGit(t, worktree, "diff", "--name-only", targetSHA+".."+res.EffectiveNodeBaseSHA))
	if node1Diff != "node1.txt" {
		t.Fatalf("targetSHA..Ck' diff = %q, want node1.txt", node1Diff)
	}
	node2Diff := strings.TrimSpace(runGit(t, worktree, "diff", "--name-only", res.EffectiveNodeBaseSHA+"..HEAD"))
	if node2Diff != "node2.txt" {
		t.Fatalf("Ck'..HEAD diff = %q, want node2.txt", node2Diff)
	}

	// Verify zero refs were written into .git/refs/.
	refsAfter := strings.TrimSpace(runGit(t, root, "for-each-ref", "--format=%(refname)"))
	if refsAfter != refsBefore {
		t.Fatalf(".git/refs changed:\nbefore:\n%s\nafter:\n%s", refsBefore, refsAfter)
	}

	// Verify rebased-base.json and ResolveEffectiveNodeBase / ResolveEffectiveBase.
	rb, ok, err := ReadRebasedBase(durableDir)
	if err != nil || !ok || rb.EffectiveNodeBaseSHA != res.EffectiveNodeBaseSHA || rb.EffectiveBaseSHA != targetSHA {
		t.Fatalf("unexpected rebased-base.json: ok=%v err=%v rb=%+v", ok, err, rb)
	}
	if got := ResolveEffectiveNodeBase(durableDir, c1); got != res.EffectiveNodeBaseSHA {
		t.Fatalf("ResolveEffectiveNodeBase = %s, want %s", got, res.EffectiveNodeBaseSHA)
	}
	if got := ResolveEffectiveBase(durableDir, itemBase); got != targetSHA {
		t.Fatalf("ResolveEffectiveBase = %s, want %s", got, targetSHA)
	}
}

func TestLaneRebaseRefusesParallelNodeCheckout(t *testing.T) {
	root, laneDir, _, durableDir, baseSHA := setupLaneRebaseRepo(t)
	nodeWT := filepath.Join(laneDir, "nodes", "piece-1", "worktree")
	runGit(t, root, "worktree", "add", "-b", "lane/item-1-piece-1", nodeWT, baseSHA)

	_, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   nodeWT,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	})
	if err == nil || !strings.Contains(err.Error(), "disabled inside parallel per-node checkouts") {
		t.Fatalf("expected D-GP16 parallel checkout refusal, got %v", err)
	}
}

func TestLaneRebaseWithoutTrunkGreenJSON(t *testing.T) {
	t.Run("HEAD already contains main with older recorded base", func(t *testing.T) {
		root, laneDir, worktree, durableDir, oldBase := setupLaneRebaseRepo(t)

		// Advance main to midTrunk (simulating 01fbb118 -> 3e9eda16).
		writeFile(t, filepath.Join(root, "shared.txt"), "line1\nline2\nfrom-trunk\n")
		runGit(t, root, "add", "shared.txt")
		runGit(t, root, "commit", "-m", "mid trunk")
		midTrunk := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))

		// Lane branch HEAD has midTrunk as an ancestor (without trunk-green.json).
		runGit(t, worktree, "reset", "--hard", midTrunk)
		writeFile(t, filepath.Join(worktree, "worker.txt"), "worker\n")
		runGit(t, worktree, "add", "worker.txt")
		runGit(t, worktree, "commit", "-m", "worker on midTrunk")
		origHead := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))

		res, err := LaneRebase(context.Background(), LaneRebaseOptions{
			Worktree:   worktree,
			LaneDir:    laneDir,
			DurableDir: durableDir,
			StagedBase: oldBase,
		})
		if err != nil {
			t.Fatalf("LaneRebase without trunk-green.json: %v", err)
		}
		if res.Status != "rebased" || res.EffectiveBaseSHA != midTrunk || res.RebasedToHead != origHead {
			t.Fatalf("unexpected result: %+v", res)
		}
		rb, ok, err := ReadRebasedBase(durableDir)
		if err != nil || !ok || rb.EffectiveBaseSHA != midTrunk {
			t.Fatalf("unexpected rebased-base.json: ok=%v err=%v rb=%+v", ok, err, rb)
		}
	})

	t.Run("staged base moved ahead of where branch started", func(t *testing.T) {
		root, laneDir, worktree, durableDir, oldBase := setupLaneRebaseRepo(t)

		writeFile(t, filepath.Join(root, "mid.txt"), "mid\n")
		runGit(t, root, "add", "mid.txt")
		runGit(t, root, "commit", "-m", "mid trunk")
		midTrunk := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))

		// Lane branch started at midTrunk.
		runGit(t, worktree, "reset", "--hard", midTrunk)
		writeFile(t, filepath.Join(worktree, "worker.txt"), "worker\n")
		runGit(t, worktree, "add", "worker.txt")
		runGit(t, worktree, "commit", "-m", "worker on midTrunk")

		// Main (and staged base) moved ahead to newTrunk.
		writeFile(t, filepath.Join(root, "new.txt"), "new\n")
		runGit(t, root, "add", "new.txt")
		runGit(t, root, "commit", "-m", "new trunk")
		newTrunk := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
		writeFile(t, filepath.Join(laneDir, "base_sha"), newTrunk+"\n")
		writeFile(t, filepath.Join(laneDir, "item_base_sha"), oldBase+"\n")

		res, err := LaneRebase(context.Background(), LaneRebaseOptions{
			Worktree:   worktree,
			LaneDir:    laneDir,
			DurableDir: durableDir,
			StagedBase: newTrunk,
		})
		if err != nil {
			t.Fatalf("LaneRebase when staged base moved ahead: %v", err)
		}
		if res.Status != "rebased" || res.EffectiveBaseSHA != newTrunk {
			t.Fatalf("unexpected result: %+v", res)
		}
		// newTrunk must now be an ancestor of HEAD.
		runGit(t, worktree, "merge-base", "--is-ancestor", newTrunk, "HEAD")
	})
}

// A restage after a refused landing pins the staged base at the refused lane commit, which is not
// on the trunk. The rebase must fall back to the item's own base (item_base_sha) instead of
// refusing because that commit is not an ancestor of the trunk target.
func TestLaneRebaseStagedBaseIsRefusedLaneCommit(t *testing.T) {
	root, laneDir, worktree, durableDir, itemBase := setupLaneRebaseRepo(t)

	writeFile(t, filepath.Join(worktree, "worker.txt"), "worker\n")
	runGit(t, worktree, "add", "worker.txt")
	runGit(t, worktree, "commit", "-m", "worker change")
	refused := strings.TrimSpace(runGit(t, worktree, "rev-parse", "HEAD"))

	writeFile(t, filepath.Join(root, "trunk.txt"), "trunk\n")
	runGit(t, root, "add", "trunk.txt")
	runGit(t, root, "commit", "-m", "trunk advance")
	target := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	writeTrunkGreenJSON(t, laneDir, itemBase, target, 1)

	res, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: refused,
	})
	if err != nil {
		t.Fatalf("LaneRebase with the refused commit as staged base: %v", err)
	}
	if res.Status != "rebased" || res.EffectiveBaseSHA != target {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestLaneRebaseAuthorizesTrunkOverlapJSON(t *testing.T) {
	root, laneDir, worktree, durableDir, base := setupLaneRebaseRepo(t)

	// Worker modifies shared.txt on its branch.
	writeFile(t, filepath.Join(worktree, "shared.txt"), "worker version\n")
	runGit(t, worktree, "add", "shared.txt")
	runGit(t, worktree, "commit", "-m", "worker shared")

	// Trunk lands a conflicting change to shared.txt, and trunk-overlap.json authorizes it.
	writeFile(t, filepath.Join(root, "shared.txt"), "trunk version\n")
	runGit(t, root, "add", "shared.txt")
	runGit(t, root, "commit", "-m", "trunk shared")
	overlapTarget := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))

	toRaw, _ := json.Marshal(TrunkOverlapStatus{
		Seq:              1,
		TargetSHA:        overlapTarget,
		OverlappingPaths: []string{"shared.txt"},
		UpdatedAt:        "2026-12-08T00:00:00Z",
	})
	writeFile(t, filepath.Join(laneDir, "trunk-overlap.json"), string(toRaw)+"\n")

	// Without --reconcile: aborts cleanly and reports conflict.
	resConflict, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: base,
	})
	if err == nil || resConflict.Status != "conflict" {
		t.Fatalf("expected clean conflict abort, got res=%+v err=%v", resConflict, err)
	}

	// With --reconcile: advances rebased-base.json to overlapTarget and records TrunkOverlapSeq.
	resRec, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: base,
		Reconcile:  true,
	})
	if err != nil {
		t.Fatalf("LaneRebase --reconcile with trunk-overlap.json: %v", err)
	}
	if resRec.Status != "reconciled" || resRec.EffectiveBaseSHA != overlapTarget || resRec.TrunkOverlapSeq != 1 {
		t.Fatalf("unexpected reconcile result: %+v", resRec)
	}
	rb, ok, err := ReadRebasedBase(durableDir)
	if err != nil || !ok || rb.EffectiveBaseSHA != overlapTarget || rb.TrunkOverlapSeq != 1 || !rb.Reconciled {
		t.Fatalf("unexpected rebased-base.json: ok=%v err=%v rb=%+v", ok, err, rb)
	}
}

func TestLaneRebaseConfiguredTrunkBranch(t *testing.T) {
	root := t.TempDir()
	runGit(t, root, "init", "-b", "MS/dev")
	runGit(t, root, "config", "user.name", "Test")
	runGit(t, root, "config", "user.email", "test@example.com")

	writeFile(t, filepath.Join(root, ".tillr.toml"), "[trunk]\nbranch = \"MS/dev\"\n")
	writeFile(t, filepath.Join(root, "base.txt"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "base on MS/dev")
	baseSHA := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))

	// Create a divergent refs/heads/main branch so target_sha on MS/dev is not an ancestor of refs/heads/main.
	runGit(t, root, "checkout", "-b", "main", baseSHA)
	writeFile(t, filepath.Join(root, "main-only.txt"), "main only\n")
	runGit(t, root, "add", "main-only.txt")
	runGit(t, root, "commit", "-m", "divergent main commit")
	mainOnlySHA := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	runGit(t, root, "checkout", "MS/dev")

	laneDir := filepath.Join(root, ".tillr", "lanes", "lane-1")
	worktree := filepath.Join(laneDir, "worktree")
	durableDir := filepath.Join(laneDir, "scratch", "run-1")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "worktree", "add", "-b", "lane/item-1", worktree, baseSHA)
	runGit(t, worktree, "config", "user.name", "Test")
	runGit(t, worktree, "config", "user.email", "test@example.com")
	writeFile(t, filepath.Join(laneDir, "base_sha"), baseSHA+"\n")
	writeFile(t, filepath.Join(laneDir, "item_base_sha"), baseSHA+"\n")

	// Worker commits on lane/item-1.
	writeFile(t, filepath.Join(worktree, "worker.txt"), "worker\n")
	runGit(t, worktree, "add", "worker.txt")
	runGit(t, worktree, "commit", "-m", "worker commit")

	// Advance MS/dev (not an ancestor of refs/heads/main) and authorize via trunk-green.json.
	writeFile(t, filepath.Join(root, "trunk1.txt"), "trunk1\n")
	runGit(t, root, "add", "trunk1.txt")
	runGit(t, root, "commit", "-m", "MS/dev advance 1")
	target1 := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	writeTrunkGreenJSON(t, laneDir, baseSHA, target1, 1)

	res, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	})
	if err != nil {
		t.Fatalf("LaneRebase on configured trunk MS/dev: %v", err)
	}
	if res.Status != "rebased" || res.EffectiveBaseSHA != target1 {
		t.Fatalf("unexpected result: %+v", res)
	}

	// Without trunk-green.json, LaneRebase falls back to refs/heads/MS/dev (not refs/heads/main).
	if err := os.Remove(filepath.Join(laneDir, "trunk-green.json")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "trunk2.txt"), "trunk2\n")
	runGit(t, root, "add", "trunk2.txt")
	runGit(t, root, "commit", "-m", "MS/dev advance 2")
	target2 := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))

	res2, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	})
	if err != nil {
		t.Fatalf("LaneRebase fallback on MS/dev without trunk-green.json: %v", err)
	}
	if res2.Status != "rebased" || res2.EffectiveBaseSHA != target2 {
		t.Fatalf("unexpected fallback result: %+v", res2)
	}

	// A commit on refs/heads/main (not on refs/heads/MS/dev) is rejected even if the candidate
	// worktree edits .tillr.toml to claim branch = "main".
	writeFile(t, filepath.Join(worktree, ".tillr.toml"), "[trunk]\nbranch = \"main\"\n")
	writeTrunkGreenJSON(t, laneDir, baseSHA, mainOnlySHA, 2)
	if _, err := LaneRebase(context.Background(), LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: baseSHA,
	}); err == nil || !strings.Contains(err.Error(), "refs/heads/MS/dev") {
		t.Fatalf("expected non-trunk refusal naming refs/heads/MS/dev, got %v", err)
	}
}

func TestCreateScratchPostRewriteHookUsesTier1EphemeralDir(t *testing.T) {
	t.Run("honors TILLR_EPHEMERAL_DIR", func(t *testing.T) {
		ephemeral := t.TempDir()
		t.Setenv("TILLR_EPHEMERAL_DIR", ephemeral)

		hooksDir, mapPath, err := createScratchPostRewriteHook()
		if err != nil {
			t.Fatalf("createScratchPostRewriteHook: %v", err)
		}
		defer os.RemoveAll(hooksDir)

		if filepath.Dir(hooksDir) != ephemeral {
			t.Fatalf("hooksDir = %q, want parent %q", hooksDir, ephemeral)
		}
		if !strings.HasPrefix(filepath.Base(hooksDir), "lane-rebase-hooks-") {
			t.Fatalf("hooksDir base = %q, want lane-rebase-hooks-*", filepath.Base(hooksDir))
		}
		if filepath.Dir(mapPath) != hooksDir {
			t.Fatalf("mapPath = %q, want under %q", mapPath, hooksDir)
		}
		info, err := os.Stat(filepath.Join(hooksDir, "post-rewrite"))
		if err != nil {
			t.Fatalf("post-rewrite hook missing: %v", err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("post-rewrite hook mode = %v, want executable", info.Mode().Perm())
		}
	})

	t.Run("falls back to os.TempDir when TILLR_EPHEMERAL_DIR is unset", func(t *testing.T) {
		t.Setenv("TILLR_EPHEMERAL_DIR", "")

		hooksDir, _, err := createScratchPostRewriteHook()
		if err != nil {
			t.Fatalf("createScratchPostRewriteHook: %v", err)
		}
		defer os.RemoveAll(hooksDir)

		if filepath.Clean(filepath.Dir(hooksDir)) != filepath.Clean(os.TempDir()) {
			t.Fatalf("hooksDir = %q, want parent %q", hooksDir, os.TempDir())
		}
	})
}
