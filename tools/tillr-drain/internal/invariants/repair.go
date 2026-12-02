package invariants

import (
	"context"
	"errors"
	"os"
	"strconv"
)

// DeadLockRepair describes one stale drain-owned missing worktree registration with a
// dead owning PID that was unlocked and removed on startup.
type DeadLockRepair struct {
	Path   string
	Lock   string
	PID    int
	ItemID string
}

// RepairEnv provides the repository context and callbacks for startup dead-lock repair.
type RepairEnv struct {
	Root     string
	Owned    []string
	Git      func(ctx context.Context, dir string, args ...string) (string, error)
	WithLock func(ctx context.Context, repo string, fn func() error) error
	PidAlive func(pid int) bool
}

// RepairStartupDeadWorktreeLocks unlocks and removes missing Git worktree registrations
// owned by the drain whose lock names a dead owning PID. Registrations with a live PID,
// no PID in the lock reason (such as external-tool locks), or outside Owned are left
// untouched.
func RepairStartupDeadWorktreeLocks(ctx context.Context, env RepairEnv) ([]DeadLockRepair, error) {
	if env.Git == nil || env.Root == "" {
		return nil, nil
	}
	porcelain, err := env.Git(ctx, env.Root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, nil
	}
	alive := env.PidAlive
	if alive == nil {
		alive = pidAlive
	}
	ownership := Env{Owned: env.Owned}
	var candidates []DeadLockRepair
	for _, reg := range parseWorktrees(porcelain) {
		if !ownership.owned(reg.path) || !reg.locked {
			continue
		}
		if _, err := os.Stat(reg.path); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		m := lockPID.FindStringSubmatch(reg.lock)
		if m == nil {
			continue
		}
		pid, _ := strconv.Atoi(m[1])
		if alive(pid) {
			continue
		}
		candidates = append(candidates, DeadLockRepair{
			Path:   reg.path,
			Lock:   reg.lock,
			PID:    pid,
			ItemID: ownership.ownerItem(reg.path),
		})
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	var repaired []DeadLockRepair
	run := func() error {
		for _, c := range candidates {
			if _, err := os.Stat(c.Path); !errors.Is(err, os.ErrNotExist) {
				continue
			}
			if _, err := env.Git(ctx, env.Root, "worktree", "unlock", c.Path); err != nil {
				return err
			}
			if _, err := env.Git(ctx, env.Root, "worktree", "remove", "--force", c.Path); err != nil {
				return err
			}
			repaired = append(repaired, c)
		}
		return nil
	}
	if env.WithLock != nil {
		if err := env.WithLock(ctx, env.Root, run); err != nil {
			return repaired, err
		}
		return repaired, nil
	}
	if err := run(); err != nil {
		return repaired, err
	}
	return repaired, nil
}
