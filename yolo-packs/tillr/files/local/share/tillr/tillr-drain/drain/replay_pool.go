package drain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

const defaultReplayPoolMaxIdle = 4

// replayWorktreePool holds a small bounded set of warm detached replay worktrees
// under the repository's ephemeral replay directory so sequential and concurrent
// base replays reuse existing checkouts instead of repeatedly running
// `git worktree add` + `git worktree remove --force` on the workspace filesystem.
type replayWorktreePool struct {
	mu      sync.Mutex
	idle    []string
	inUse   map[string]bool
	cleaned map[string]bool
	closed  bool
	maxIdle int
}

// ReplayWorktreeRoot returns the per-repo directory where ephemeral replay
// worktrees are placed. It honors TILLR_EPHEMERAL_DIR (from ProcessSteps's
// ChildEnv/BaseEnv or the process environment) and otherwise defaults to a
// per-repo directory under os.TempDir().
func (s *ProcessSteps) ReplayWorktreeRoot() string {
	envVal := s.childEnvValue(EphemeralDirEnv)
	key := s.Root
	if key == "" {
		key = s.LaneRoot
	}
	return EphemeralReplayRoot(key, envVal)
}

// CloseReplayPool removes all idle warm replay worktrees owned by this
// ProcessSteps and marks the pool closed so any in-flight replay destroys its
// worktree upon completion instead of returning it to the pool.
func (s *ProcessSteps) CloseReplayPool() {
	if s == nil {
		return
	}
	s.replayPool.mu.Lock()
	s.replayPool.closed = true
	idle := s.replayPool.idle
	s.replayPool.idle = nil
	s.replayPool.mu.Unlock()

	if len(idle) == 0 || s.Root == "" {
		return
	}
	if err := withWorktreeRegistryLock(context.Background(), s.Root, func() error {
		for _, dir := range idle {
			_ = exec.Command("git", "-C", s.Root, "worktree", "unlock", dir).Run()
			_ = exec.Command("git", "-C", s.Root, "worktree", "remove", "--force", dir).Run()
			_ = os.RemoveAll(dir)
		}
		_ = exec.Command("git", "-C", s.Root, "worktree", "prune").Run()
		return nil
	}); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-drain: closing replay worktree pool: %v\n", err)
	}
	// Remove the parent dir only if empty (os.Remove is a no-op if non-empty).
	_ = os.Remove(s.ReplayWorktreeRoot())
}

// ownsReplayWorktree reports whether wt is currently held in-use or idle in
// this ProcessSteps's replay pool.
func (s *ProcessSteps) ownsReplayWorktree(wt string) bool {
	if s == nil || wt == "" {
		return false
	}
	clean := filepath.Clean(wt)
	s.replayPool.mu.Lock()
	defer s.replayPool.mu.Unlock()
	if s.replayPool.inUse[clean] {
		return true
	}
	for _, dir := range s.replayPool.idle {
		if filepath.Clean(dir) == clean {
			return true
		}
	}
	return false
}

// replayWorktree acquires a detached worktree checked out at rev from the warm
// replay pool under s.ReplayWorktreeRoot() (defaulting to os.TempDir(), or
// TILLR_EPHEMERAL_DIR). When no warm worktree is idle or a warm worktree is
// missing/corrupted, it creates a fresh worktree under the ephemeral directory.
// The returned cleanup returns the worktree to the pool on normal completion,
// or removes it if ctx was cancelled, the pool is closed, or the pool is full.
func (s *ProcessSteps) replayWorktree(ctx context.Context, rev string) (string, func(), error) {
	if s.Root == "" {
		return "", func() {}, Usagef("the loop cannot check out %s: it was given no repository", shortSHA(rev))
	}
	if err := authorizeWorktreeRoot(s.Root); err != nil {
		return "", func() {}, err
	}
	wantRev, err := replayGitOutput(ctx, s.Root, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return "", func() {}, Externalf("checking out %s: %v", shortSHA(rev), err)
	}
	parent := s.ReplayWorktreeRoot()

	for {
		dir, ok := s.popIdleReplayWorktree(parent)
		if !ok {
			break
		}
		if s.reuseReplayWorktree(ctx, dir, wantRev) {
			return dir, s.makeReplayRelease(ctx, dir), nil
		}
		s.untrackReplayWorktree(dir)
		s.destroyReplayWorktree(dir)
		if err := ctx.Err(); err != nil {
			return "", func() {}, err
		}
	}

	dir, err := s.createReplayWorktree(ctx, parent, wantRev)
	if err != nil {
		return "", func() {}, err
	}
	s.replayPool.mu.Lock()
	if s.replayPool.inUse == nil {
		s.replayPool.inUse = map[string]bool{}
	}
	s.replayPool.inUse[dir] = true
	s.replayPool.mu.Unlock()
	return dir, s.makeReplayRelease(ctx, dir), nil
}

func (s *ProcessSteps) popIdleReplayWorktree(parent string) (string, bool) {
	for {
		s.replayPool.mu.Lock()
		n := len(s.replayPool.idle)
		if n == 0 || s.replayPool.closed {
			s.replayPool.mu.Unlock()
			return "", false
		}
		dir := s.replayPool.idle[n-1]
		s.replayPool.idle = s.replayPool.idle[:n-1]
		if filepath.Dir(dir) != parent {
			s.replayPool.mu.Unlock()
			s.destroyReplayWorktree(dir)
			continue
		}
		if s.replayPool.inUse == nil {
			s.replayPool.inUse = map[string]bool{}
		}
		s.replayPool.inUse[dir] = true
		s.replayPool.mu.Unlock()
		return dir, true
	}
}

func (s *ProcessSteps) untrackReplayWorktree(dir string) {
	s.replayPool.mu.Lock()
	delete(s.replayPool.inUse, dir)
	s.replayPool.mu.Unlock()
}

func (s *ProcessSteps) makeReplayRelease(ctx context.Context, dir string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			keep := ctx.Err() == nil
			s.replayPool.mu.Lock()
			delete(s.replayPool.inUse, dir)
			maxIdle := s.replayPool.maxIdle
			if maxIdle <= 0 {
				maxIdle = defaultReplayPoolMaxIdle
			}
			if keep && !s.replayPool.closed && len(s.replayPool.idle) < maxIdle {
				s.replayPool.idle = append(s.replayPool.idle, dir)
				s.replayPool.mu.Unlock()
				return
			}
			s.replayPool.mu.Unlock()
			s.destroyReplayWorktree(dir)
		})
	}
}

func (s *ProcessSteps) createReplayWorktree(ctx context.Context, parent, wantRev string) (string, error) {
	var dir string
	err := withWorktreeRegistryLock(ctx, s.Root, func() error {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return Externalf("creating the worktree directory %s: %v", parent, err)
		}
		s.replayPool.mu.Lock()
		alreadyCleaned := s.replayPool.cleaned[parent]
		if !alreadyCleaned {
			if s.replayPool.cleaned == nil {
				s.replayPool.cleaned = map[string]bool{}
			}
			s.replayPool.cleaned[parent] = true
		}
		s.replayPool.mu.Unlock()
		if !alreadyCleaned {
			s.clearAbandonedReplays(ctx, parent)
		}
		var err error
		dir, err = os.MkdirTemp(parent, "slot-")
		if err != nil {
			return Externalf("creating a replay worktree directory under %s: %v", parent, err)
		}
		cmd := exec.CommandContext(ctx, "git", "-C", s.Root, "worktree", "add", "--detach", "--force", dir, wantRev)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return os.ErrProcessDone
			}
			err := procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM)
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			if err != nil {
				return cmd.Process.Signal(syscall.SIGTERM)
			}
			return nil
		}
		cmd.WaitDelay = 30 * time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			if _, _, _, uerr := unlockRegisteredWorktree(context.WithoutCancel(ctx), s.Root, "", dir); uerr == nil {
				_ = exec.Command("git", "-C", s.Root, "worktree", "remove", "--force", dir).Run()
			}
			_ = os.RemoveAll(dir)
			_ = exec.Command("git", "-C", s.Root, "worktree", "prune").Run()
			return Externalf("checking out %s: %v: %s", shortSHA(wantRev), err, strings.TrimSpace(string(out)))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return dir, nil
}

func (s *ProcessSteps) destroyReplayWorktree(dir string) {
	if dir == "" || s.Root == "" {
		return
	}
	if err := withWorktreeRegistryLock(context.Background(), s.Root, func() error {
		_ = exec.Command("git", "-C", s.Root, "worktree", "unlock", dir).Run()
		_ = exec.Command("git", "-C", s.Root, "worktree", "remove", "--force", dir).Run()
		return os.RemoveAll(dir)
	}); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-drain: cleaning replay worktree %s: %v\n", dir, err)
	}
}

// reuseReplayWorktree resets an existing warm replay worktree in place to a
// clean detached checkout of wantRev. Any error returns false so the caller
// discards the broken slot and falls back to a fresh `git worktree add`.
func (s *ProcessSteps) reuseReplayWorktree(ctx context.Context, dir, wantRev string) bool {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	if err != nil || info.IsDir() {
		return false
	}
	gitDir, err := replayGitOutput(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return false
	}
	if replayWorktreeInProgress(gitDir) {
		for _, sub := range [][]string{{"merge", "--abort"}, {"rebase", "--abort"}, {"cherry-pick", "--abort"}, {"revert", "--abort"}} {
			_, _ = replayGitOutput(ctx, dir, sub...)
		}
	}
	if _, err := replayGitOutput(ctx, dir, "clean", "-ffdx"); err != nil {
		return false
	}
	if _, err := replayGitOutput(ctx, dir, "checkout", "--force", "--detach", wantRev); err != nil {
		return false
	}
	if _, err := replayGitOutput(ctx, dir, "reset", "--hard", wantRev); err != nil {
		return false
	}
	if _, err := replayGitOutput(ctx, dir, "clean", "-ffdx"); err != nil {
		return false
	}
	head, err := replayGitOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil || head != wantRev {
		return false
	}
	branch, err := replayGitOutput(ctx, dir, "branch", "--show-current")
	if err != nil || branch != "" {
		return false
	}
	return true
}

func replayWorktreeInProgress(gitDir string) bool {
	for _, marker := range []string{"MERGE_HEAD", "REBASE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gitDir, marker)); err == nil {
			return true
		}
	}
	return false
}

func replayGitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err != nil {
			return cmd.Process.Signal(syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
