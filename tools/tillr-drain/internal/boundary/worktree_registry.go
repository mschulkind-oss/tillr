package boundary

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-land/land"
)

// TimeHandoffPhase is an optional phase-timing hook wired by drain.
var TimeHandoffPhase = func(context.Context, string) func() { return func() {} }

// Git publishes a worktree's registration before it finishes writing commondir.
// Drain writers keep the lander's existing exclusion, then lock the registry while
// mutating it. A boundary listing needs only the second lock: landing reads the
// registry and moves refs, but does not create or remove registrations. Take land.lock
// first so a writer queued behind a landing never holds up a boundary listing.
func WithWorktreeRegistryLock(ctx context.Context, repo string, fn func() error) error {
	if err := AuthorizeWorktreeRoot(repo); err != nil {
		return err
	}
	return withRegistryLocks(ctx, repo, true, fn)
}

func withWorktreeSnapshotLock(ctx context.Context, repo string, fn func() error) error {
	return withRegistryLocks(ctx, repo, false, fn)
}

func withRegistryLocks(ctx context.Context, repo string, writer bool, fn func() error) error {
	common, err := BoundaryGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	common = strings.TrimSpace(common)
	if writer {
		endLandWait := TimeHandoffPhase(ctx, "land_lock_wait")
		unlock, err := AcquireRegistryLock(ctx, filepath.Join(common, "land.lock"))
		endLandWait()
		if err != nil {
			return err
		}
		defer unlock()
	}
	endWait := TimeHandoffPhase(ctx, "registry_lock_wait")
	unlock, err := AcquireRegistryLock(ctx, filepath.Join(common, "worktree-registry.lock"))
	endWait()
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}

// worktreeRegistryLockName is the registry lock that staging and collection wait on.
const worktreeRegistryLockName = "worktree-registry.lock"

// worktreeRegistryLockWait bounds one wait on worktree-registry.lock so contention fails
// the caller fast instead of holding it until its context ends. It is a variable so
// tests can shorten it.
var worktreeRegistryLockWait = 2 * time.Minute

// registryLockBound names the wait for path: worktree-registry.lock is bounded, and every
// other lock (land.lock) keeps waiting until its context ends.
func registryLockBound(path string) time.Duration {
	if filepath.Base(path) == worktreeRegistryLockName {
		return worktreeRegistryLockWait
	}
	return 0
}

// RegistryLockWaitError marks a bounded wait on worktree-registry.lock. Contention on
// this coordination file is retryable infrastructure contention, not a defect in the
// item whose worktree happened to be staged while the lock was busy.
type RegistryLockWaitError struct {
	err   error
	cause error
}

func (e *RegistryLockWaitError) Error() string   { return e.err.Error() }
func (e *RegistryLockWaitError) Unwrap() []error { return []error{e.err, e.cause} }

// IsRegistryLockWaitError reports a registry coordination wait that the drain may
// retry without holding the staging item.
func IsRegistryLockWaitError(err error) bool {
	var target *RegistryLockWaitError
	return errors.As(err, &target)
}

func registryLockWaitError(path string, cause error) error {
	return &RegistryLockWaitError{
		err:   drainmodel.Externalf("waiting for worktree registry coordination at %s: %v", path, cause),
		cause: cause,
	}
}

func AcquireRegistryLock(ctx context.Context, path string) (func(), error) {
	lock, err := land.OpenLock(path)
	if err != nil {
		return nil, drainmodel.Externalf("opening worktree registry coordination: %v", err)
	}
	bound := registryLockBound(path)
	started := time.Now()
	for {
		acquired, err := lock.TryAcquire()
		if err != nil {
			return nil, drainmodel.Externalf("waiting for worktree registry coordination: %v", err)
		}
		if acquired {
			return lock.Release, nil
		}
		waited := time.Since(started)
		if bound > 0 && waited >= bound {
			return nil, registryLockWaitError(path, fmt.Errorf("timed out after %s", waited.Round(time.Millisecond)))
		}
		pause := 25 * time.Millisecond
		if bound > 0 && pause > bound-waited {
			pause = bound - waited
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			if bound > 0 {
				return nil, registryLockWaitError(path, ctx.Err())
			}
			return nil, drainmodel.Externalf("waiting for worktree registry coordination at %s: %v", path, ctx.Err())
		case <-timer.C:
		}
	}
}

// UnlockRegisteredWorktree runs under the worktree registry lock. Git can still
// hold a locked registration (for example an `initializing` lock left when a
// previous `git worktree add` was killed mid-checkout) even when the checkout's
// directory or `.git` file is gone, so find it by the administrative directory's
// backpointer rather than through the checkout.
func UnlockRegisteredWorktree(ctx context.Context, repo, common, work string) (string, time.Time, bool, error) {
	reg, found, err := findLockedRegistration(ctx, repo, common, work)
	if err != nil || !found {
		return "", time.Time{}, false, err
	}
	reason, err := os.ReadFile(filepath.Join(reg.admin, "locked"))
	if err != nil {
		return "", time.Time{}, false, err
	}
	if _, err := heavy.GitOutput(ctx, repo, "worktree", "unlock", reg.worktree); err != nil {
		return "", time.Time{}, false, err
	}
	return strings.TrimSpace(string(reason)), reg.lock.ModTime(), true, nil
}
