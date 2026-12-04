package boundary

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
)

// runningLoops counts drain loops running in this process. The loop takes neither writer
// lock for its life (heavy runs and landings hold them only around their own work), so a
// running loop is itself an authorized refs/tillr/* writer.
var runningLoops atomic.Int64

// EnterLoop records that a drain loop is running in this process and returns the function
// that records it stopped.
func EnterLoop() func() {
	runningLoops.Add(1)
	return func() { runningLoops.Add(-1) }
}

// AuthorityDirs lists the directories under a git common directory that the loop pre-creates
// (design D-LS8): a per-run mount namespace bind-mounts each of them read-only, and a bind
// mount needs an existing target.
var AuthorityDirs = []string{
	filepath.Join("refs", "tillr"),
	filepath.Join("refs", "heads", "patch"),
	"tillr-gate",
}

// EnsureAuthorityDirs creates every AuthorityDirs entry under commonDir. It is idempotent.
func EnsureAuthorityDirs(commonDir string) error {
	if commonDir == "" {
		return errors.New("authority directories need a git common directory")
	}
	for _, rel := range AuthorityDirs {
		if err := os.MkdirAll(filepath.Join(commonDir, rel), 0o755); err != nil {
			return fmt.Errorf("creating %s: %w", rel, err)
		}
	}
	return nil
}

// writerLockFiles are the two locks whose holder may write refs/tillr/*.
var writerLockFiles = []string{"tillr-loop.lock", "land.lock"}

// IsRefsTillrWrite reports whether git arguments are an update-ref that sets or deletes a
// refs/tillr/ name.
func IsRefsTillrWrite(args []string) bool {
	update := false
	for _, a := range args {
		if a == "update-ref" {
			update = true
			continue
		}
		if update && strings.HasPrefix(a, "refs/tillr/") {
			return true
		}
	}
	return false
}

// RequireRefsTillrWriterLock refuses a refs/tillr/* write when the repository has been run
// by a loop or lander (one of its lock files exists) and no process holds either lock. A
// repository where neither file exists has no authority to check against.
func RequireRefsTillrWriterLock(commonDir string) error {
	if runningLoops.Load() > 0 {
		return nil
	}
	seen := false
	for _, name := range writerLockFiles {
		f, err := os.OpenFile(filepath.Join(commonDir, name), os.O_RDWR, 0)
		if err != nil {
			continue
		}
		seen = true
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		}
		f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil // held by someone
		}
	}
	if !seen {
		return nil
	}
	return errors.New("refs/tillr/* write refused: neither tillr-loop.lock nor land.lock is held")
}

// CheckRefsTillrWrite is the check every drain writer of refs/tillr/* runs before it issues
// git: when args are an update-ref of a refs/tillr/ name, the repository at dir must have its
// loop or land lock held. Any other command passes without touching git.
func CheckRefsTillrWrite(dir string, args []string) error {
	if !IsRefsTillrWrite(args) {
		return nil
	}
	return CheckRefsTillrWriteIn(dir)
}

// CheckRefsTillrWriteIn is CheckRefsTillrWrite for a caller that already knows it is about to
// write refs/tillr/ names (a batched update-ref --stdin).
func CheckRefsTillrWriteIn(dir string) error {
	if commonDir, ok := GitCommonDirFast(dir); ok {
		return RequireRefsTillrWriterLock(commonDir)
	}
	if commonDir, ok := resolveGitCommonDirFast(dir); ok {
		return RequireRefsTillrWriterLock(commonDir)
	}
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return nil // not a repository: there is no authority to check against
	}
	return RequireRefsTillrWriterLock(strings.TrimSpace(string(out)))
}

func resolveGitCommonDirFast(dir string) (string, bool) {
	if dir == "" {
		return "", false
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	dotGit := filepath.Join(absDir, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		if _, cerr := os.Stat(filepath.Join(dotGit, "commondir")); !errors.Is(cerr, os.ErrNotExist) {
			return "", false
		}
		if _, herr := os.Stat(filepath.Join(dotGit, "HEAD")); herr != nil {
			return "", false
		}
		return dotGit, true
	}
	raw, err := os.ReadFile(dotGit)
	if err != nil {
		return "", false
	}
	line := strings.TrimSpace(string(raw))
	gitDir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return "", false
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(absDir, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	commonRaw, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if errors.Is(err, os.ErrNotExist) {
		return gitDir, true
	}
	if err != nil {
		return "", false
	}
	common := strings.TrimSpace(string(commonRaw))
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	return filepath.Clean(common), true
}
