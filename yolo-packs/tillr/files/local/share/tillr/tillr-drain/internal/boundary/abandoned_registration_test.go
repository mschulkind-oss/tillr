package boundary

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// lockedWorktree registers a worktree beside a fresh repository and locks it with reason, the
// state an interrupted `git worktree add` leaves when reason is "initializing".
func lockedWorktree(t *testing.T, reason string) (root, wt string) {
	t.Helper()
	root, tip := heavyRepo(t)
	wt = filepath.Join(scratchUnderDurable(t), "lane", "worktree")
	runGit(t, root, "worktree", "add", "--detach", wt, tip)
	runGit(t, root, "worktree", "lock", "--reason", reason, wt)
	return root, wt
}

func lockLine(t *testing.T, root, wt string) string {
	t.Helper()
	for _, block := range strings.Split(runGit(t, root, "worktree", "list", "--porcelain"), "\n\n") {
		path, rest, _ := strings.Cut(strings.TrimPrefix(block, "worktree "), "\n")
		if resolved, err := filepath.EvalSymlinks(wt); err == nil && (path == wt || path == resolved) {
			for _, line := range strings.Split(rest, "\n") {
				if strings.HasPrefix(line, "locked") {
					return line
				}
			}
			return "unlocked"
		}
	}
	return "unregistered"
}

func TestAnAbandonedInitializingLockIsReleased(t *testing.T) {
	t.Parallel()
	root, wt := lockedWorktree(t, InitializingLockReason)
	if err := ReleaseAbandonedRegistration(context.Background(), root, wt); err != nil {
		t.Fatalf("releasing an abandoned initializing lock: %v", err)
	}
	if got := lockLine(t, root, wt); got != "unlocked" {
		t.Fatalf("the registration is %q after release, want unlocked", got)
	}
}

func TestAnInitializingLockALiveProcessHoldsIsLeftAlone(t *testing.T) {
	t.Parallel()
	root, wt := lockedWorktree(t, InitializingLockReason)
	holder := exec.Command("sleep", "600")
	holder.Dir = wt
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Process.Kill(); _ = holder.Wait() })
	err := ReleaseAbandonedRegistration(context.Background(), root, wt)
	if err == nil || !strings.Contains(err.Error(), "live process") {
		t.Fatalf("releasing a lock a live process holds = %v, want a refusal naming it", err)
	}
	if got := lockLine(t, root, wt); got != "locked initializing" {
		t.Fatalf("the registration is %q, want it still locked initializing", got)
	}
}

func TestALockWithAnotherReasonIsLeftAlone(t *testing.T) {
	t.Parallel()
	root, wt := lockedWorktree(t, "kept on purpose")
	if err := ReleaseAbandonedRegistration(context.Background(), root, wt); err == nil {
		t.Fatal("releasing a lock taken on purpose succeeded, want a refusal")
	}
	if got := lockLine(t, root, wt); got != "locked kept on purpose" {
		t.Fatalf("the registration is %q, want it still locked", got)
	}
}

func TestHoldersOfWorktreeComparesPathComponents(t *testing.T) {
	t.Parallel()
	proc := scratchUnderDurable(t)
	write := func(pid, name, body string) {
		writeForkFile(t, filepath.Join(proc, pid, name), body)
	}
	write("101", "cmdline", "git\x00-C\x00/lanes/lane-1-other\x00status\x00")
	write("102", "cmdline", "git\x00worktree\x00add\x00/lanes/lane-1/worktree\x00")
	write("103", "environ", "HOME=/home\x00GIT_WORK_TREE=/lanes/lane-1/worktree\x00")
	write("104", "environ", "GIT_WORK_TREE=/lanes/lane-1/worktree-other\x00")
	if err := os.MkdirAll(filepath.Join(proc, "105"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/lanes/lane-1/worktree/sub", filepath.Join(proc, "105", "cwd")); err != nil {
		t.Fatal(err)
	}
	write("self", "cmdline", "/lanes/lane-1/worktree\x00")
	old := ProcRoot
	ProcRoot = proc
	t.Cleanup(func() { ProcRoot = old })
	got, err := HoldersOfWorktree("/lanes/lane-1/worktree")
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{102, 103, 105}; !reflect.DeepEqual(got, want) {
		t.Fatalf("holders = %v, want %v", got, want)
	}
}

func TestAbandonedInitializingLocksUnderADirectoryAreReleased(t *testing.T) {
	t.Parallel()
	root, wt := lockedWorktree(t, InitializingLockReason)
	parent := filepath.Dir(wt)
	other := filepath.Join(scratchUnderDurable(t), "elsewhere", "worktree")
	runGit(t, root, "worktree", "add", "--detach", other, "HEAD")
	runGit(t, root, "worktree", "lock", "--reason", InitializingLockReason, other)

	got, err := ReleaseAbandonedUnder(context.Background(), root, parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("released %v, want exactly the one under %s", got, parent)
	}
	if line := lockLine(t, root, wt); line != "unlocked" {
		t.Fatalf("the registration under the directory is %q, want unlocked", line)
	}
	if line := lockLine(t, root, other); line != "locked initializing" {
		t.Fatalf("the registration outside the directory is %q, want it untouched", line)
	}
}
