package liverun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/settings"
)

// ErrLeaseBusy is returned when another live runner already holds the exclusive
// lease for the requested environment.
var ErrLeaseBusy = errors.New("live environment lease is busy")

// EnvLease holds an exclusive advisory flock on <root>/.tillr/loop/live/<env>/lease.lock.
type EnvLease struct {
	Environment string
	LockPath    string
	file        *os.File
}

// LeasePath returns <root>/.tillr/loop/live/<env>/lease.lock.
func LeasePath(root, env string) string {
	return filepath.Join(settings.EffectiveLoopDir(root), "live", sanitizeFilenamePart(env), "lease.lock")
}

// WorktreePath returns <lane-root>/.live/<env>/worktree.
func WorktreePath(root, laneRoot, env string) string {
	if strings.TrimSpace(laneRoot) == "" {
		laneRoot = filepath.Join(root, ".tillr", "lanes")
	}
	return filepath.Join(laneRoot, ".live", sanitizeFilenamePart(env), "worktree")
}

// TryAcquireLease attempts a non-blocking exclusive flock on
// <root>/.tillr/loop/live/<env>/lease.lock.
func TryAcquireLease(root, env string) (*EnvLease, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("liverun: root is required to acquire lease")
	}
	if strings.TrimSpace(env) == "" {
		return nil, fmt.Errorf("liverun: environment is required to acquire lease")
	}
	lockPath := LeasePath(root, env)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, fmt.Errorf("creating live lease dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening live lease %q: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrLeaseBusy
		}
		return nil, fmt.Errorf("locking live lease %q: %w", lockPath, err)
	}
	return &EnvLease{
		Environment: env,
		LockPath:    lockPath,
		file:        f,
	}, nil
}

// Release unlocks and closes the lease file.
func (l *EnvLease) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	f := l.file
	l.file = nil
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return f.Close()
}

// EnsureWorktree checks out targetSHA in detached <lane-root>/.live/<env>/worktree.
func EnsureWorktree(ctx context.Context, root, laneRoot, env, targetSHA string) (string, error) {
	wt := WorktreePath(root, laneRoot, env)
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		return "", fmt.Errorf("creating live worktree parent: %w", err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".git")); err == nil {
		if out, err := runGit(ctx, wt, "checkout", "--detach", "--force", targetSHA); err != nil {
			return "", fmt.Errorf("checking out %s in %s: %w (%s)", targetSHA, wt, err, strings.TrimSpace(out))
		}
		if out, err := runGit(ctx, wt, "clean", "-fd"); err != nil {
			return "", fmt.Errorf("cleaning %s: %w (%s)", wt, err, strings.TrimSpace(out))
		}
		return wt, nil
	}
	if out, err := runGit(ctx, root, "worktree", "add", "--detach", wt, targetSHA); err != nil {
		return "", fmt.Errorf("adding live worktree %s at %s: %w (%s)", wt, targetSHA, err, strings.TrimSpace(out))
	}
	return wt, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
