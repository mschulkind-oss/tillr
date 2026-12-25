package scratchclean

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

const (
	RemovingDirName = ".removing"
	RemovingPrefix  = "rm-"
)

// stageRenameFn publishes a tree into a staging batch. Tests replace it to inject failures.
var stageRenameFn = os.Rename

// stageLockedHook runs once a staging batch is flock-held and before the tree is renamed in.
// Tests replace it to hold the staging window open deterministically.
var stageLockedHook = func() {}

// stageAttempts bounds how often StageRemoval retries when a sweeper races for a fresh batch.
const stageAttempts = 8

// StageRemoval moves target into a same-filesystem removal batch. Rename is O(1)
// even when the tree is large or contains read-only descendants.
//
// The batch is flock-held from the moment it becomes visible under .removing until
// the tree is renamed in, and the same lock covers failure cleanup. A sweeper that
// races for a batch therefore either skips it (held) or runs before it is published,
// and an interrupted or failed batch stays recoverable by SweepRemovingDir.
func StageRemoval(trashParent, target string) (string, error) {
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		return "", nil
	}
	removing := filepath.Join(trashParent, RemovingDirName)
	if err := os.MkdirAll(removing, 0o755); err != nil {
		return "", err
	}
	var lastErr error
	for attempt := 0; attempt < stageAttempts; attempt++ {
		batch, err := os.MkdirTemp(removing, RemovingPrefix)
		if err != nil {
			return "", err
		}
		f, err := os.OpenFile(filepath.Join(batch, LiveLockName), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			// A sweeper may have removed the empty batch between MkdirTemp and open.
			lastErr = err
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			// The sweeper owns this batch now and will remove it; never touch it here.
			_ = f.Close()
			lastErr = err
			continue
		}
		stageLockedHook()
		if err := stageRenameFn(target, filepath.Join(batch, removedTreeName)); err != nil {
			// Still holding the lock: the batch holds no tree, so remove it before unlocking.
			_ = os.RemoveAll(batch)
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
			return "", err
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return batch, nil
	}
	return "", lastErr
}

// removedTreeName is the fixed name of the detached tree inside a batch.
const removedTreeName = "tree"

// RemoveAllForceContext removes path postorder, relaxing permissions and
// stopping promptly when ctx is canceled.
func RemoveAllForceContext(ctx context.Context, path string) error {
	if path == "" {
		return nil
	}
	var remove func(string) error
	remove = func(current string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(current)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			if chmodErr := os.Chmod(current, 0o700); chmodErr != nil {
				return err
			}
			info, err = os.Lstat(current)
			if err != nil {
				return err
			}
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(current); err != nil && !os.IsNotExist(err) {
				_ = os.Chmod(current, 0o600)
				return os.Remove(current)
			}
			return nil
		}
		if err := os.Chmod(current, 0o700); err != nil && !os.IsNotExist(err) {
			return err
		}
		entries, err := os.ReadDir(current)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := remove(filepath.Join(current, entry.Name())); err != nil {
				return err
			}
		}
		if err := os.Remove(current); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return remove(path)
}

// ReaperOptions configures a serial removal worker.
type ReaperOptions struct {
	RemoveAll func(context.Context, string) error
	OnError   func(path string, err error)
	OnRemoved func(path string)
}

// Reaper drains durable rename-aside batches with one background goroutine.
type Reaper struct {
	ctx    context.Context
	cancel context.CancelFunc
	wake   chan struct{}
	done   chan struct{}

	mu    sync.Mutex
	roots map[string]bool
	opts  ReaperOptions
	once  sync.Once
}

// NewReaper starts a serial background worker. The caller must Close it.
func NewReaper(opts ReaperOptions) *Reaper {
	if opts.RemoveAll == nil {
		opts.RemoveAll = RemoveAllForceContext
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Reaper{
		ctx:    ctx,
		cancel: cancel,
		wake:   make(chan struct{}, 1),
		done:   make(chan struct{}),
		roots:  make(map[string]bool),
		opts:   opts,
	}
	go r.run()
	return r
}

// Notify registers a durable trash root and wakes the worker without waiting.
func (r *Reaper) Notify(root string) {
	if r == nil || strings.TrimSpace(root) == "" {
		return
	}
	root = filepath.Clean(root)
	r.mu.Lock()
	r.roots[root] = true
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Reaper) run() {
	defer close(r.done)
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.wake:
		}
		roots := r.rootSnapshot()
		for _, root := range roots {
			if r.ctx.Err() != nil {
				return
			}
			if err := r.sweep(root); err != nil && r.opts.OnError != nil {
				r.opts.OnError(root, err)
			}
		}
	}
}

func (r *Reaper) rootSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.roots))
	for root := range r.roots {
		out = append(out, root)
	}
	return out
}

func (r *Reaper) sweep(root string) error {
	return sweepRemovingDir(r.ctx, root, r.opts.RemoveAll, r.opts.OnRemoved, r.opts.OnError)
}

// Close cancels and joins the worker. It is safe to call more than once.
func (r *Reaper) Close() {
	if r == nil {
		return
	}
	r.once.Do(func() {
		r.cancel()
		<-r.done
	})
}

// SweepRemovingDir recovers unlocked staged removals synchronously.
func SweepRemovingDir(ctx context.Context, trashParent string, removeFn func(context.Context, string) error) error {
	if removeFn == nil {
		removeFn = RemoveAllForceContext
	}
	return sweepRemovingDir(ctx, trashParent, removeFn, nil, nil)
}

func sweepRemovingDir(ctx context.Context, trashParent string, removeFn func(context.Context, string) error, onRemoved func(string), onError func(string, error)) error {
	entries, err := os.ReadDir(filepath.Join(trashParent, RemovingDirName))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var errs []error
	for _, entry := range entries {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasPrefix(entry.Name(), RemovingPrefix) {
			continue
		}
		batch := filepath.Join(trashParent, RemovingDirName, entry.Name())
		f, err := os.OpenFile(filepath.Join(batch, LiveLockName), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = f.Close()
			continue
		}
		removeErr := removeFn(ctx, filepath.Join(batch, "tree"))
		if removeErr == nil {
			removeErr = RemoveAllForce(batch)
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		if removeErr != nil {
			if onError != nil {
				onError(batch, removeErr)
			} else {
				errs = append(errs, removeErr)
			}
			continue
		}
		if onRemoved != nil {
			onRemoved(batch)
		}
	}
	return errors.Join(errs...)
}
