package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func initHeavyLockRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	return root
}

func TestHeavyTreeLockSerializesSameRepoHolders(t *testing.T) {
	t.Setenv(heavyCheckHeldEnv, "")
	t.Setenv(heavyCheckSlotLimitEnv, "1")
	root := initHeavyLockRepo(t)

	first, err := acquireHeavyTreeLock(root)
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan func(), 1)
	go func() {
		rel, err := acquireHeavyTreeLock(root)
		if err != nil {
			t.Error(err)
		}
		acquired <- rel
	}()
	select {
	case <-acquired:
		t.Fatal("second heavy-tree run acquired the lock while the first held it")
	case <-time.After(300 * time.Millisecond):
	}
	first()
	select {
	case rel := <-acquired:
		rel()
	case <-time.After(5 * time.Minute):
		t.Fatal("second heavy-tree run never acquired the lock after the first released")
	}
}

func TestHeavyTreeLockRefusesNestedChildOfHolder(t *testing.T) {
	t.Setenv(heavyCheckSlotLimitEnv, "1")
	// Pin the adopt flag off: change-gate exports it to every check it runs, and this test
	// exercises the refuse branch, which only applies without it.
	t.Setenv(heavyCheckAdoptEnv, "")
	root := initHeavyLockRepo(t)
	held, err := acquireHeavyTreeLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	// A child process of the holder carries the holder's PID, not its own: it must be refused
	// (not waited on, which would deadlock, and not let through, which would breach cap 1).
	t.Setenv(heavyCheckHeldEnv, testLockDir(t, root)+"|"+strconv.Itoa(os.Getpid()+1))
	done := make(chan error, 1)
	go func() {
		rel, err := acquireHeavyTreeLock(root)
		if err == nil {
			rel()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("nested heavy-tree run was let through beside its parent")
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("nested heavy-tree run waited on its parent's lock")
	}
}

func TestHeavyCheckChildAdoptsChangeGateSlot(t *testing.T) {
	root := initHeavyLockRepo(t)
	t.Setenv(heavyCheckHeldEnv, testLockDir(t, root)+"|"+strconv.Itoa(os.Getpid()+1))
	t.Setenv(heavyCheckAdoptEnv, "1")
	rel, err := acquireHeavyCheckSlot(root)
	if err != nil {
		t.Fatalf("change-gate child did not adopt its parent's slot: %v", err)
	}
	rel()
}

func TestHeavyTreeLockIgnoresMarkerOfAnotherRepository(t *testing.T) {
	// A heavy-tree run in one repository (a test sandbox, say) must not be refused because an
	// unrelated repository's holder marked its environment.
	other := initHeavyLockRepo(t)
	held, err := acquireHeavyTreeLock(other)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	root := initHeavyLockRepo(t)
	t.Setenv(heavyCheckHeldEnv, testLockDir(t, other)+"|"+strconv.Itoa(os.Getpid()+1))
	rel, err := acquireHeavyTreeLock(root)
	if err != nil {
		t.Fatalf("heavy-tree run in another repository refused: %v", err)
	}
	rel()
}

func testLockDir(t *testing.T, root string) string {
	t.Helper()
	common, err := exec.Command("git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(strings.TrimSpace(string(common)), "tillr-gate", "heavy-check-slots")
}

func TestHeavyCheckSlotsUseSharedLaneCacheWhenCommonDirIsReadOnly(t *testing.T) {
	t.Setenv(heavyCheckHeldEnv, "")
	t.Setenv(heavyCheckSlotLimitEnv, "1")
	root := initHeavyLockRepo(t)
	commit := exec.Command("git", "-C", root, "commit", "--allow-empty", "-qm", "init")
	commit.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Tillr Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=Tillr Test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v %s", err, out)
	}
	laneTwo := filepath.Join(t.TempDir(), "lane-two")
	if out, err := exec.Command("git", "-C", root, "worktree", "add", "--detach", laneTwo, "HEAD").CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v %s", err, out)
	}

	common := strings.TrimSpace(testLockDirCommon(t, root))
	// The file obstruction makes the write denial observable even when the test runner is root;
	// ordinary users also get the intended denial from the read-only directory mode below.
	if err := os.WriteFile(filepath.Join(common, "tillr-gate"), []byte("read-only common dir"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(common, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(common, 0o755) })
	laneRoot := filepath.Join(t.TempDir(), "items")
	t.Setenv("TILLR_REPO_COMMON_DIR", common)
	t.Setenv("TILLR_LANE_ROOT", laneRoot)

	first, err := acquireHeavyCheckSlot(root)
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan func(), 1)
	go func() {
		rel, err := acquireHeavyCheckSlot(laneTwo)
		if err != nil {
			t.Error(err)
		}
		acquired <- rel
	}()
	select {
	case <-acquired:
		t.Fatal("simultaneous lane bypassed the shared repository cap")
	case <-time.After(300 * time.Millisecond):
	}
	first()
	select {
	case rel := <-acquired:
		rel()
	case <-time.After(5 * time.Minute):
		t.Fatal("simultaneous lane did not acquire a released shared slot")
	}
}

func testLockDirCommon(t *testing.T, root string) string {
	t.Helper()
	common, err := exec.Command("git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(common))
}

func TestHeavyCheckSlotsBoundOfferGateAndProofTogether(t *testing.T) {
	t.Setenv(heavyCheckHeldEnv, "")
	t.Setenv(heavyCheckSlotLimitEnv, "2")
	root := initHeavyLockRepo(t)

	first, err := acquireHeavyCheckSlot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	second, err := acquireHeavyCheckSlot(root)
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan func(), 1)
	go func() {
		rel, err := acquireHeavyCheckSlot(root)
		if err != nil {
			t.Error(err)
		}
		acquired <- rel
	}()
	select {
	case <-acquired:
		t.Fatal("third heavy check acquired beyond the shared two-slot bound")
	case <-time.After(300 * time.Millisecond):
	}
	second()
	select {
	case rel := <-acquired:
		rel()
	case <-time.After(5 * time.Minute):
		t.Fatal("waiting heavy check did not acquire a released slot")
	}
}

func TestHeavyTreeLockNoopOutsideGitRepo(t *testing.T) {
	t.Setenv(heavyCheckHeldEnv, "")
	dir := t.TempDir()
	rel, err := acquireHeavyTreeLock(filepath.Clean(dir))
	if err != nil {
		t.Fatal(err)
	}
	rel()
	if _, statErr := os.Stat(filepath.Join(dir, "tillr-gate")); statErr == nil {
		t.Fatal("lock directory created outside a git repository")
	}
}
