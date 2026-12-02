package boundary

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestEnsureAuthorityDirsBoundary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for i := 0; i < 2; i++ {
		if err := EnsureAuthorityDirs(dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range AuthorityDirs {
		if info, err := os.Stat(filepath.Join(dir, rel)); err != nil || !info.IsDir() {
			t.Fatalf("%s missing: %v", rel, err)
		}
	}
}

func TestRefsTillrWriterLockBoundary(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := RequireRefsTillrWriterLock(dir); err != nil {
		t.Fatalf("no lock files: %v", err)
	}
	path := filepath.Join(dir, "land.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := RequireRefsTillrWriterLock(dir); err == nil {
		t.Fatal("unheld lock file should refuse")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := RequireRefsTillrWriterLock(dir); err != nil {
		t.Fatalf("held lock should pass: %v", err)
	}
}

func TestIsRefsTillrWriteBoundary(t *testing.T) {
	t.Parallel()
	if !IsRefsTillrWrite([]string{"update-ref", "--no-deref", "refs/tillr/runs/x", "abc"}) {
		t.Fatal("want write")
	}
	if IsRefsTillrWrite([]string{"update-ref", "refs/heads/x", "abc"}) || IsRefsTillrWrite([]string{"rev-parse", "refs/tillr/x"}) {
		t.Fatal("want not write")
	}
}

func TestCheckRefsTillrWriteChecksTheRepositoryLock(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	common := filepath.Join(repo, ".git")
	write := []string{"update-ref", "refs/tillr/x", "abc"}
	if err := CheckRefsTillrWrite(repo, write); err != nil {
		t.Fatalf("a repository no loop has run in has nothing to check: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(common, "tillr-loop.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := CheckRefsTillrWrite(repo, write); err == nil {
		t.Fatal("a refs/tillr write with the loop lock unheld must be refused")
	}
	if err := CheckRefsTillrWrite(repo, []string{"update-ref", "refs/heads/x", "abc"}); err != nil {
		t.Fatalf("a write outside refs/tillr is not this check's: %v", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if err := CheckRefsTillrWrite(repo, write); err != nil {
		t.Fatalf("a held lock must pass: %v", err)
	}
}

func TestRunningLoopSettlePinAcceptedWhileOutsideWriterRefused(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	for _, name := range []string{"tillr-loop.lock", "land.lock"} {
		if err := os.WriteFile(filepath.Join(repo, ".git", name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pin := []string{"update-ref", "--no-deref", "refs/tillr/runs/run-a", "abc"}
	if err := CheckRefsTillrWrite(repo, pin); err == nil {
		t.Fatal("an unlocked outside writer must be refused")
	}
	leave := EnterLoop()
	if err := CheckRefsTillrWrite(repo, pin); err != nil {
		t.Fatalf("a running loop's settle pin must be accepted: %v", err)
	}
	leave()
	if err := CheckRefsTillrWrite(repo, pin); err == nil {
		t.Fatal("after the loop stops the writer is outside again")
	}
}
