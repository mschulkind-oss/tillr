package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A failed add whose registration will not unlock is removed with `remove --force --force`:
// the locked registration and its directory both go, and nothing names the directory after.
func TestFailedAddRemovesLockedRegistrationItCannotUnlock(t *testing.T) {
	root, tip := heavyRepo(t)
	dir := filepath.Join(scratchUnderDurable(t), "replay")
	heavyGit(t, root, "worktree", "add", "--detach", dir, tip)
	heavyGit(t, root, "worktree", "lock", "--reason", "initializing", dir)
	unlockAfterFailedAdd = func(context.Context, string, string, string) (string, time.Time, bool, error) {
		return "", time.Time{}, false, errors.New("unlock refused")
	}
	t.Cleanup(func() { unlockAfterFailedAdd = unlockRegisteredWorktree })

	(&ProcessSteps{Root: root}).clearFailedAdd(context.Background(), dir)

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the replay directory survived the failed add: %v", err)
	}
	if list := heavyGit(t, root, "worktree", "list", "--porcelain"); strings.Contains(list, dir) {
		t.Fatalf("a registration still names the replay directory:\n%s", list)
	}
}

// When the registration cannot be unlocked or removed, the directory is kept: deleting it
// would leave a locked registration naming nothing, which prune never clears.
func TestFailedAddKeepsDirectoryWhenRegistrationCannotBeCleared(t *testing.T) {
	root, _ := heavyRepo(t)
	dir := filepath.Join(scratchUnderDurable(t), "replay")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "partial")
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	unlockAfterFailedAdd = func(context.Context, string, string, string) (string, time.Time, bool, error) {
		return "", time.Time{}, false, errors.New("unlock refused")
	}
	t.Cleanup(func() { unlockAfterFailedAdd = unlockRegisteredWorktree })

	(&ProcessSteps{Root: root}).clearFailedAdd(context.Background(), dir)

	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the directory was removed under a registration that could not be cleared: %v", err)
	}
}

// With the registration unlocked, a failed add's directory is removed as before.
func TestFailedAddRemovesDirectoryWhenRegistrationUnlocks(t *testing.T) {
	root, _ := heavyRepo(t)
	dir := filepath.Join(scratchUnderDurable(t), "replay")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	(&ProcessSteps{Root: root}).clearFailedAdd(context.Background(), dir)

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the failed add's directory survived a clean unlock: %v", err)
	}
}
