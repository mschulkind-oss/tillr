package lanepool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// WarmPoolConfig configures a durable Tier-2 warm lane worktree pool for one repository.
type WarmPoolConfig struct {
	RepoRoot      string
	LaneRoot      string
	Tier2Dir      string
	MaxSlots      int
	PreservePaths []string
	Lockfiles     []string
	DepsSyncCmd   []string

	// Getenv optionally overrides os.Getenv.
	Getenv func(key string) string

	// GitEnv optionally appends environment variables to git subprocesses.
	GitEnv []string

	// SyncEnv optionally sets the base environment for deps_sync_cmd subprocesses.
	// When nil, the host environment (subprocenv.FromHost) is used.
	SyncEnv []string

	// WithRegistryLock optionally serializes git worktree registry mutations.
	WithRegistryLock func(ctx context.Context, repo string, fn func() error) error

	// AuthorizeRoot optionally validates RepoRoot before adding a worktree.
	AuthorizeRoot func(repo string) error

	// UnlockWorktree optionally unlocks a stale worktree registration before removal.
	UnlockWorktree func(ctx context.Context, repo, common, work string) (string, time.Time, bool, error)

	// ReclaimInterval optionally overrides how often claimSlot rechecks for
	// orphaned slots while waiting for a full pool. Defaults to 1s.
	ReclaimInterval time.Duration
}

// DefaultMaxSlots returns the bounded warm lane pool size: ordinary + express + 2.
func DefaultMaxSlots(ordinary, express int) int {
	if ordinary < 0 {
		ordinary = 0
	}
	if express < 0 {
		express = 0
	}
	n := ordinary + express + 2
	if n < 1 {
		n = 1
	}
	return n
}

var errSlotReferenced = errors.New("warm lane slot is referenced by another live worktree")

// IsSlotReferenced reports whether err means a warm lane slot is still referenced by another
// live worktree symlink, so ReuseSlot refused to reset it.
func IsSlotReferenced(err error) bool {
	return errors.Is(err, errSlotReferenced)
}

// WarmPool manages a bounded set of durable Tier-2 warm lane worktrees
// (slot-0..slot-N) with selective clean exclusions and lockfile-hash-gated
// dependency sync.
//
// Meaningful in-progress lane work ALWAYS lives on Tier 2 (TILLR_SCRATCH_DIR,
// [pool] tier2_dir, or <lane-root>/.pool-lanes) — NEVER Tier 1 tmpfs.
type WarmPool struct {
	cfg       WarmPoolConfig
	mu        sync.Mutex
	maxSlots  int
	idle      []string
	inUse     map[string]bool
	preparing map[string]bool
	detaching map[string]bool
	removing  map[string]bool
	linked    map[string]bool
	slotLocks map[string]*os.File
	leaseGen  map[string]uint64
	nextGen   uint64
	// epoch advances under mu on every slot lease transition (claim, release,
	// reclaim, link note). lockWithReferrers uses it to detect that a directory walk
	// raced a lease change and must repeat.
	epoch   uint64
	closed  bool
	notify  chan struct{}
	created atomic.Int64
	synced  atomic.Int64
	retried atomic.Int64

	canonMu       sync.RWMutex
	canonCache    map[string]string
	slotRefs      map[string][]string
	lastRefWalk   time.Time
	refWalkNeeded bool
	nowFn         func() time.Time
	walkCount     atomic.Int64
}

// NewWarmPool constructs a WarmPool for cfg.
func NewWarmPool(cfg WarmPoolConfig) *WarmPool {
	maxSlots := cfg.MaxSlots
	if maxSlots <= 0 {
		maxSlots = DefaultMaxSlots(2, 0)
	}
	return &WarmPool{
		cfg:       cfg,
		maxSlots:  maxSlots,
		inUse:     map[string]bool{},
		preparing: map[string]bool{},
		detaching: map[string]bool{},
		removing:  map[string]bool{},
		linked:    map[string]bool{},
		slotLocks: map[string]*os.File{},
		leaseGen:  map[string]uint64{},
		notify:    make(chan struct{}),
	}
}

// SetMaxSlots updates the pool's slot bound to ordinary + express + 2.
func (p *WarmPool) SetMaxSlots(ordinary, express int) {
	if p == nil {
		return
	}
	target := DefaultMaxSlots(ordinary, express)
	p.mu.Lock()
	p.maxSlots = target
	p.broadcastWaiterLocked()
	p.mu.Unlock()
}

// NoteLinked records that slotPath has been symlinked into a lane worktree under
// LaneRoot. If that symlink is later removed without calling Release, claimSlot
// can detect the orphan and reclaim the slot cleanly instead of deadlocking.
func (p *WarmPool) NoteLinked(slotPath string) {
	if p == nil || slotPath == "" {
		return
	}
	clean := p.canonicalPath(slotPath)
	p.mu.Lock()
	p.epoch++
	if p.inUse[clean] {
		p.linked[clean] = true
		p.refWalkNeeded = true
	}
	p.mu.Unlock()
}

// MaxSlots returns the pool's current slot bound.
func (p *WarmPool) MaxSlots() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxSlots
}

// CreatedCount returns the number of times this pool ran `git worktree add`.
func (p *WarmPool) CreatedCount() int64 {
	if p == nil {
		return 0
	}
	return p.created.Load()
}

// SyncCount returns the number of times deps_sync_cmd executed (excluding skipped hits).
func (p *WarmPool) SyncCount() int64 {
	if p == nil {
		return 0
	}
	return p.synced.Load()
}

// RetryCount returns the number of times deps_sync_cmd auto-wiped preserve_paths and retried.
func (p *WarmPool) RetryCount() int64 {
	if p == nil {
		return 0
	}
	return p.retried.Load()
}

// WalkCount returns the number of full lane-root directory walks performed by slotReferrers.
func (p *WarmPool) WalkCount() int64 {
	if p == nil {
		return 0
	}
	return p.walkCount.Load()
}

func (p *WarmPool) now() time.Time {
	if p != nil && p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *WarmPool) reconcileInterval() time.Duration {
	return 10 * p.reclaimInterval()
}

func (p *WarmPool) getenv(key string) string {
	if p != nil && p.cfg.Getenv != nil {
		return p.cfg.Getenv(key)
	}
	return os.Getenv(key)
}

// Tier2Root returns this pool's durable Tier-2 root directory.
func (p *WarmPool) Tier2Root() string {
	if p == nil {
		return ""
	}
	repoKey := p.cfg.RepoRoot
	if repoKey == "" {
		repoKey = p.cfg.LaneRoot
	}
	return detachedpool.Tier2LanePoolRoot(repoKey, p.cfg.LaneRoot, p.cfg.Tier2Dir, p.getenv(detachedpool.ScratchDirEnv))
}

// Owns reports whether wt is currently held in-use or idle in this pool, or
// resides as a slot-* directory under this pool's Tier-2 root.
func (p *WarmPool) Owns(wt string) bool {
	if p == nil || wt == "" {
		return false
	}
	clean := canonicalSlotPath(wt)
	p.mu.Lock()
	if p.inUse[clean] {
		p.mu.Unlock()
		return true
	}
	for _, dir := range p.idle {
		if canonicalSlotPath(dir) == clean {
			p.mu.Unlock()
			return true
		}
	}
	p.mu.Unlock()
	root := p.Tier2Root()
	if root == "" {
		return false
	}
	return filepath.Dir(clean) == canonicalSlotPath(root) && strings.HasPrefix(filepath.Base(clean), "slot-")
}

// Acquire leases a Tier-2 warm lane worktree slot checked out to branch at rev,
// selectively cleaned (preserving PreservePaths), and dependency-synced when
// configured. Calling release detaches HEAD and returns the slot to the pool.
func (p *WarmPool) Acquire(ctx context.Context, branch, rev string) (string, func(), error) {
	if p == nil || p.cfg.RepoRoot == "" {
		return "", func() {}, fmt.Errorf("cannot acquire warm lane slot: no repository configured")
	}
	if p.cfg.AuthorizeRoot != nil {
		if err := p.cfg.AuthorizeRoot(p.cfg.RepoRoot); err != nil {
			return "", func() {}, err
		}
	}
	wantRev, err := p.gitOutput(ctx, p.cfg.RepoRoot, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return "", func() {}, fmt.Errorf("resolving commit %s: %w", rev, err)
	}
	tier2Root := p.Tier2Root()
	if tier2Root == "" {
		return "", func() {}, fmt.Errorf("cannot acquire warm lane slot: no Tier-2 directory configured")
	}

	const maxAcquireAttempts = 16
	for attempt := 0; attempt < maxAcquireAttempts; attempt++ {
		slotPath, fromIdle, gen, err := p.claimSlot(ctx, tier2Root)
		if err != nil {
			return "", func() {}, err
		}

		if err := p.detachIdleBranchHolders(ctx, branch, slotPath); err != nil {
			p.unclaimOnError(ctx, slotPath, fromIdle, gen)
			return "", func() {}, err
		}

		err = p.prepareSlot(ctx, tier2Root, slotPath, branch, wantRev, fromIdle, false)
		if err != nil {
			p.unclaimOnError(ctx, slotPath, fromIdle, gen)
			if errors.Is(err, errSlotReferenced) {
				continue
			}
			return "", func() {}, err
		}
		p.mu.Lock()
		delete(p.preparing, slotPath)
		p.mu.Unlock()

		var once sync.Once
		release := func() {
			once.Do(func() {
				p.releaseWithGen(context.Background(), slotPath, gen)
			})
		}
		return slotPath, release, nil
	}
	return "", func() {}, fmt.Errorf("failed to acquire unreferenced warm lane slot after %d attempts", maxAcquireAttempts)
}

// ReuseSlot resets, selectively cleans, and dependency-syncs an already-leased
// slot in place without releasing it back to the pool. It pins the slot in
// inUse (removing it from idle if present) and acquires its advisory flock so
// no concurrent Acquire or Release can reclaim or overwrite the slot.
func (p *WarmPool) ReuseSlot(ctx context.Context, slotPath, branch, rev string) error {
	if p == nil || p.cfg.RepoRoot == "" {
		return fmt.Errorf("cannot reuse warm lane slot: no repository configured")
	}
	wantRev, err := p.gitOutput(ctx, p.cfg.RepoRoot, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return fmt.Errorf("resolving commit %s: %w", rev, err)
	}
	tier2Root := p.Tier2Root()
	clean := p.canonicalPath(slotPath)

	referrers, scanOK := p.lockWithReferrers()
	if p.closed {
		p.mu.Unlock()
		return fmt.Errorf("warm lane pool is closed")
	}
	if p.removing[clean] || p.preparing[clean] || p.detaching[clean] {
		p.mu.Unlock()
		return fmt.Errorf("warm lane slot %s is currently busy", clean)
	}
	if !scanOK {
		p.mu.Unlock()
		return fmt.Errorf("cannot verify warm lane slot %s referrers: lane root scan failed", clean)
	}
	if refs := referrers[clean]; len(refs) > 1 {
		p.mu.Unlock()
		return fmt.Errorf("%w: warm lane slot %s is referenced by multiple live worktree symlinks: %s", errSlotReferenced, clean, strings.Join(refs, ", "))
	}
	locked, lockErr := p.ensureSlotLockLocked(tier2Root, clean)
	if lockErr != nil {
		p.mu.Unlock()
		return fmt.Errorf("locking warm lane slot %s: %w", clean, lockErr)
	}
	if !locked {
		p.mu.Unlock()
		return fmt.Errorf("warm lane slot %s is locked by another process", clean)
	}
	p.idle = slices.DeleteFunc(p.idle, func(dir string) bool {
		return canonicalSlotPath(dir) == clean
	})
	p.nextGen++
	p.epoch++
	gen := p.nextGen
	p.leaseGen[clean] = gen
	p.inUse[clean] = true
	p.preparing[clean] = true
	if len(referrers[clean]) > 0 {
		p.linked[clean] = true
	}
	p.mu.Unlock()

	err = p.prepareSlot(ctx, tier2Root, clean, branch, wantRev, true, true)
	if err != nil {
		p.unclaimOnError(ctx, clean, true, gen)
		return err
	}
	p.mu.Lock()
	delete(p.preparing, clean)
	p.mu.Unlock()
	return nil
}

// Release detaches HEAD on slotPath (releasing any checked-out lane branch) and
// returns the slot to the idle list for reuse. If any live lane symlink under
// any lane root still points at slotPath, Release leaves the slot intact and pinned.
func (p *WarmPool) Release(ctx context.Context, slotPath string) {
	p.releaseInternal(ctx, slotPath, 0, false)
}

func (p *WarmPool) releaseWithGen(ctx context.Context, slotPath string, gen uint64) {
	p.releaseInternal(ctx, slotPath, gen, true)
}

func (p *WarmPool) releaseInternal(ctx context.Context, slotPath string, gen uint64, checkGen bool) {
	if p == nil || slotPath == "" {
		return
	}
	clean := p.canonicalPath(slotPath)

	referrers, scanOK := p.lockWithReferrers()
	if checkGen && p.leaseGen[clean] != gen {
		p.mu.Unlock()
		return
	}
	if p.preparing[clean] || p.removing[clean] || p.detaching[clean] {
		p.mu.Unlock()
		return
	}
	if !scanOK || len(referrers[clean]) > 0 {
		p.inUse[clean] = true
		p.epoch++
		if len(referrers[clean]) > 0 {
			p.linked[clean] = true
		}
		p.mu.Unlock()
		return
	}
	if !checkGen && p.inUse[clean] && !p.linked[clean] {
		p.mu.Unlock()
		return
	}
	// Keep clean pinned in inUse/detaching while detaching HEAD so no concurrent
	// Acquire can claim, reclaim, or remove it mid-detach.
	activeGen := p.leaseGen[clean]
	p.inUse[clean] = true
	p.epoch++
	p.detaching[clean] = true
	p.mu.Unlock()

	detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	hasGit := false
	var branchRef string
	if _, err := verifyLinkedWorktree(detachCtx, clean, p.cfg.RepoRoot, p.cfg.GitEnv); err == nil {
		hasGit = true
		if out, err := p.slotGitOutput(detachCtx, clean, "symbolic-ref", "-q", "HEAD"); err == nil {
			branchRef = strings.TrimSpace(out)
		}
		if _, err := p.slotGitOutput(detachCtx, clean, "checkout", "--detach", "--force", "HEAD"); err == nil && strings.HasPrefix(branchRef, "refs/heads/tillr/") {
			_, _ = p.gitOutput(detachCtx, p.cfg.RepoRoot, "update-ref", "-d", branchRef)
		}
	}

	referrers, scanOK = p.lockWithReferrers()
	delete(p.detaching, clean)
	if p.leaseGen[clean] != activeGen {
		p.mu.Unlock()
		return
	}
	if !scanOK || len(referrers[clean]) > 0 {
		p.inUse[clean] = true
		p.epoch++
		if len(referrers[clean]) > 0 {
			p.linked[clean] = true
		}
		p.mu.Unlock()
		return
	}
	if p.closed {
		delete(p.inUse, clean)
		p.epoch++
		delete(p.linked, clean)
		delete(p.leaseGen, clean)
		delete(p.slotRefs, clean)
		p.unlockSlotLocked(clean)
		p.broadcastWaiterLocked()
		p.mu.Unlock()
		return
	}
	otherInUse := len(p.inUse) - 1
	if otherInUse < 0 {
		otherInUse = 0
	}
	if len(p.idle)+otherInUse >= p.maxSlots {
		delete(p.inUse, clean)
		p.epoch++
		delete(p.linked, clean)
		delete(p.leaseGen, clean)
		delete(p.slotRefs, clean)
		p.removing[clean] = true
		p.mu.Unlock()

		p.removeWorktree(detachCtx, clean)

		p.mu.Lock()
		delete(p.removing, clean)
		p.unlockSlotLocked(clean)
		p.broadcastWaiterLocked()
		p.mu.Unlock()
		return
	}
	delete(p.inUse, clean)
	p.epoch++
	delete(p.linked, clean)
	delete(p.leaseGen, clean)
	delete(p.slotRefs, clean)
	p.unlockSlotLocked(clean)
	if hasGit && !slices.Contains(p.idle, clean) {
		p.idle = append(p.idle, clean)
	}
	p.broadcastWaiterLocked()
	p.mu.Unlock()
}

// Close marks the pool closed, releases held advisory slot flocks, and wakes
// any waiting callers. Tier-2 slot directories are left intact on disk so
// preserved dependencies survive restarts.
func (p *WarmPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	for clean := range p.slotLocks {
		p.unlockSlotLocked(clean)
	}
	p.broadcastWaiterLocked()
	p.mu.Unlock()
}

// DestroyIdle removes all currently idle, unreferenced, unlocked warm slots
// from disk and git's worktree registry (used by tests or explicit teardown).
func (p *WarmPool) DestroyIdle(ctx context.Context) {
	if p == nil {
		return
	}
	referrers, scanOK := p.lockWithReferrers()
	if !scanOK {
		p.mu.Unlock()
		return
	}
	tier2Root := p.Tier2Root()
	var toRemove []string
	var kept []string
	for _, dir := range p.idle {
		if len(referrers[dir]) > 0 || p.inUse[dir] || p.preparing[dir] || p.detaching[dir] || p.removing[dir] || p.slotLocks[dir] != nil {
			if len(referrers[dir]) > 0 {
				p.inUse[dir] = true
				p.linked[dir] = true
			}
			continue
		}
		locked, lockErr := p.tryAcquireNewSlotLockLocked(tier2Root, dir)
		if lockErr != nil || !locked {
			kept = append(kept, dir)
			continue
		}
		p.removing[dir] = true
		toRemove = append(toRemove, dir)
	}
	if len(kept) != len(p.idle) {
		p.epoch++
	}
	p.idle = kept
	p.mu.Unlock()
	for _, dir := range toRemove {
		p.removeWorktree(ctx, dir)
		p.mu.Lock()
		delete(p.removing, dir)
		p.unlockSlotLocked(dir)
		p.broadcastWaiterLocked()
		p.mu.Unlock()
	}
}

// IsLeased reports whether slotPath is currently leased in this pool,
// referenced by a live lane symlink under any lane root, or locked by another process.
func (p *WarmPool) IsLeased(slotPath string) bool {
	if p == nil || slotPath == "" {
		return false
	}
	clean := p.canonicalPath(slotPath)
	p.mu.Lock()
	if p.inUse[clean] || p.slotLocks[clean] != nil {
		p.mu.Unlock()
		return true
	}
	p.mu.Unlock()
	referrers, scanOK := p.lockWithTrackedReferrers()
	defer p.mu.Unlock()
	if p.inUse[clean] || p.slotLocks[clean] != nil {
		return true
	}
	if !scanOK || len(referrers[clean]) > 0 {
		return true
	}
	tier2Root := p.Tier2Root()
	if tier2Root == "" {
		return false
	}
	lockPath := slotLockFilePath(tier2Root, filepath.Base(clean))
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func (p *WarmPool) reclaimInterval() time.Duration {
	if p != nil && p.cfg.ReclaimInterval > 0 {
		return p.cfg.ReclaimInterval
	}
	return time.Second
}

func (p *WarmPool) claimSlot(ctx context.Context, tier2Root string) (slotPath string, fromIdle bool, gen uint64, err error) {
	if err := ctx.Err(); err != nil {
		return "", false, 0, err
	}
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		referrers, scanOK := p.lockWithTrackedReferrers()
		if p.closed {
			p.mu.Unlock()
			return "", false, 0, fmt.Errorf("warm lane pool is closed")
		}
		if err := ctx.Err(); err != nil {
			p.mu.Unlock()
			return "", false, 0, err
		}
		for dir, refs := range referrers {
			if len(refs) > 0 {
				p.linked[dir] = true
			}
		}
		p.reclaimOrphanedSlotsLocked(referrers, scanOK)

		for len(p.idle) > 0 {
			dir := p.idle[len(p.idle)-1]
			p.idle = p.idle[:len(p.idle)-1]
			p.epoch++
			if len(referrers[dir]) > 0 || p.inUse[dir] || p.preparing[dir] || p.detaching[dir] || p.removing[dir] || p.slotLocks[dir] != nil {
				if len(referrers[dir]) > 0 {
					p.inUse[dir] = true
					p.linked[dir] = true
				}
				continue
			}
			locked, lockErr := p.tryAcquireNewSlotLockLocked(tier2Root, dir)
			if lockErr != nil {
				p.mu.Unlock()
				return "", false, 0, lockErr
			}
			if !locked {
				continue
			}
			p.nextGen++
			p.epoch++
			gen = p.nextGen
			p.leaseGen[dir] = gen
			p.inUse[dir] = true
			p.preparing[dir] = true
			delete(p.linked, dir)
			p.mu.Unlock()
			return dir, true, gen, nil
		}
		if len(p.inUse) < p.maxSlots {
			dir, pickErr := p.pickFreeSlotPathLocked(tier2Root, referrers)
			if pickErr != nil {
				p.mu.Unlock()
				return "", false, 0, pickErr
			}
			p.nextGen++
			p.epoch++
			gen = p.nextGen
			p.leaseGen[dir] = gen
			p.inUse[dir] = true
			p.preparing[dir] = true
			delete(p.linked, dir)
			p.mu.Unlock()
			return dir, false, gen, nil
		}
		waitCh := p.notify
		p.mu.Unlock()

		if ticker == nil {
			ticker = time.NewTicker(p.reclaimInterval())
		}
		select {
		case <-ctx.Done():
			return "", false, 0, ctx.Err()
		case <-waitCh:
		case <-ticker.C:
		}
	}
}

// ReclaimOrphaned immediately reclaims any in-process held slots or advisory
// locks that have no live lane symlink or git worktree checkout on disk,
// returning the number of reclaimed entries.
func (p *WarmPool) ReclaimOrphaned() int {
	if p == nil {
		return 0
	}
	referrers, scanOK := p.lockWithTrackedReferrers()
	defer p.mu.Unlock()
	for dir, refs := range referrers {
		if len(refs) > 0 {
			p.linked[dir] = true
		}
	}
	return p.reclaimOrphanedSlotsLocked(referrers, scanOK)
}

// HeldCount returns the number of slots currently tracked in inUse or holding
// an in-process advisory flock.
func (p *WarmPool) HeldCount() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.slotLocks) == 0 {
		return len(p.inUse)
	}
	seen := make(map[string]struct{}, len(p.inUse)+len(p.slotLocks))
	for dir := range p.inUse {
		seen[dir] = struct{}{}
	}
	for dir := range p.slotLocks {
		seen[dir] = struct{}{}
	}
	return len(seen)
}

// HeldSlotReferrers returns a map from canonical slot path to its sorted live
// worktree symlink paths for every slot currently held in inUse or slotLocks
// that is not mid-prepare, mid-detach, or mid-remove.
func (p *WarmPool) HeldSlotReferrers() map[string][]string {
	out := map[string][]string{}
	if p == nil {
		return out
	}
	p.mu.Lock()
	if len(p.inUse) == 0 && len(p.slotLocks) == 0 {
		p.mu.Unlock()
		return out
	}
	p.mu.Unlock()
	referrers, scanOK := p.lockWithTrackedReferrers()
	defer p.mu.Unlock()
	if len(p.inUse) == 0 && len(p.slotLocks) == 0 {
		return out
	}
	if !scanOK {
		return out
	}
	addSlot := func(dir string) {
		if p.preparing[dir] || p.detaching[dir] || p.removing[dir] {
			return
		}
		if _, exists := out[dir]; exists {
			return
		}
		if refs := referrers[dir]; len(refs) > 0 {
			out[dir] = append([]string(nil), refs...)
		} else {
			out[dir] = nil
		}
	}
	for dir := range p.inUse {
		addSlot(dir)
	}
	for dir := range p.slotLocks {
		addSlot(dir)
	}
	return out
}

// reclaimOrphanedSlotsLocked detects and reclaims leaked inUse slots and
// orphaned advisory locks that have no live owner or git worktree checkout.
// When scanOK is false (a lane root could not be read), no inUse slots are
// reclaimed so a transient I/O error can never cause a live slot collision.
func (p *WarmPool) reclaimOrphanedSlotsLocked(referrers map[string][]string, scanOK bool) int {
	reclaimed := 0
	if scanOK {
		for dir := range p.inUse {
			if p.preparing[dir] || p.removing[dir] || p.detaching[dir] || len(referrers[dir]) > 0 {
				continue
			}
			_, gitErr := os.Stat(filepath.Join(dir, ".git"))
			missingGit := errors.Is(gitErr, os.ErrNotExist) || errors.Is(gitErr, syscall.ENOTDIR)
			if !p.linked[dir] && !missingGit {
				continue
			}
			delete(p.inUse, dir)
			delete(p.linked, dir)
			delete(p.leaseGen, dir)
			p.unlockSlotLocked(dir)
			if !missingGit && !slices.Contains(p.idle, dir) {
				p.idle = append(p.idle, dir)
			}
			reclaimed++
		}
	}
	for dir := range p.slotLocks {
		if p.inUse[dir] || p.removing[dir] || p.preparing[dir] || p.detaching[dir] || len(referrers[dir]) > 0 {
			continue
		}
		p.unlockSlotLocked(dir)
		reclaimed++
	}
	if reclaimed > 0 {
		p.epoch++
		p.broadcastWaiterLocked()
	}
	return reclaimed
}

func (p *WarmPool) pickFreeSlotPathLocked(tier2Root string, referrers map[string][]string) (string, error) {
	for i := 0; ; i++ {
		cand := p.canonicalPath(filepath.Join(tier2Root, fmt.Sprintf("slot-%d", i)))
		if p.inUse[cand] || p.preparing[cand] || p.detaching[cand] || p.removing[cand] || p.slotLocks[cand] != nil || len(referrers[cand]) > 0 || slices.Contains(p.idle, cand) {
			continue
		}
		locked, err := p.tryAcquireNewSlotLockLocked(tier2Root, cand)
		if err != nil {
			return "", err
		}
		if !locked {
			continue
		}
		return cand, nil
	}
}

func (p *WarmPool) unclaimOnError(ctx context.Context, slotPath string, fromIdle bool, gen uint64) {
	clean := p.canonicalPath(slotPath)
	referrers, scanOK := p.lockWithReferrers()
	delete(p.preparing, clean)
	if gen != 0 && p.leaseGen[clean] != gen {
		p.mu.Unlock()
		return
	}
	if !scanOK || len(referrers[clean]) > 0 {
		p.inUse[clean] = true
		p.epoch++
		if len(referrers[clean]) > 0 {
			p.linked[clean] = true
		}
		// Release this failed Acquire's flock so the live symlink owner can
		// still ReuseSlot or Release the slot cleanly, while keeping it pinned
		// in inUse so this pool will not re-pick it.
		p.unlockSlotLocked(clean)
		p.mu.Unlock()
		return
	}
	shouldRemove := false
	if !fromIdle {
		// If we failed before the slot was usable, remove any half-created worktree.
		if _, err := os.Stat(filepath.Join(clean, ".git")); err != nil {
			shouldRemove = true
			p.epoch++
			delete(p.inUse, clean)
			delete(p.linked, clean)
			delete(p.leaseGen, clean)
			p.removing[clean] = true
		}
	}
	if !shouldRemove {
		p.epoch++
		delete(p.inUse, clean)
		delete(p.linked, clean)
		delete(p.leaseGen, clean)
		p.unlockSlotLocked(clean)
		p.broadcastWaiterLocked()
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	p.removeWorktree(context.WithoutCancel(ctx), clean)

	p.mu.Lock()
	delete(p.removing, clean)
	p.unlockSlotLocked(clean)
	p.broadcastWaiterLocked()
	p.mu.Unlock()
}

func (p *WarmPool) candidateLaneRoots(tier2Root string) []string {
	seen := map[string]bool{}
	var roots []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := canonicalSlotPath(dir)
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		roots = append(roots, clean)
	}
	if strings.TrimSpace(p.cfg.RepoRoot) != "" {
		for _, r := range CollectLaneRoots(p.cfg.RepoRoot, p.cfg.LaneRoot) {
			add(r)
		}
	}
	if strings.TrimSpace(p.cfg.LaneRoot) != "" {
		if !filepath.IsAbs(p.cfg.LaneRoot) && strings.TrimSpace(p.cfg.RepoRoot) != "" {
			add(filepath.Join(p.cfg.RepoRoot, p.cfg.LaneRoot))
		} else {
			add(p.cfg.LaneRoot)
		}
	}
	if tier2Root != "" && filepath.Base(tier2Root) == detachedpool.FallbackLanePoolSubdir {
		add(filepath.Dir(tier2Root))
	}
	return roots
}

// maxUnlockedReferrerScans bounds the unlocked lane-root walks lockWithReferrers
// runs before it falls back to walking under p.mu.
const maxUnlockedReferrerScans = 8

// lockWithReferrers acquires p.mu and returns the lane-symlink referrers
// consistent with the lease state seen under that lock. The directory walk runs
// without p.mu, so steady-state callers never walk item dirs while holding it.
// If a lease claim or link note advanced epoch during an unlocked walk, the walk
// is repeated. After maxUnlockedReferrerScans such retries the final walk runs
// with p.mu held, so sustained epoch churn cannot livelock the caller.
func (p *WarmPool) lockWithReferrers() (map[string][]string, bool) {
	for attempt := 1; attempt < maxUnlockedReferrerScans; attempt++ {
		p.mu.Lock()
		epoch := p.epoch
		p.mu.Unlock()
		walkedAt := p.now()
		referrers, scanOK := p.slotReferrers()
		p.mu.Lock()
		if p.epoch == epoch {
			if scanOK {
				p.slotRefs = cloneReferrers(referrers)
				p.lastRefWalk = walkedAt
				p.refWalkNeeded = false
			}
			return referrers, scanOK
		}
		p.mu.Unlock()
	}
	p.mu.Lock()
	walkedAt := p.now()
	referrers, scanOK := p.slotReferrers()
	if scanOK {
		p.slotRefs = cloneReferrers(referrers)
		p.lastRefWalk = walkedAt
		p.refWalkNeeded = false
	}
	return referrers, scanOK
}

// lockWithTrackedReferrers acquires p.mu and returns live slot referrers using
// in-memory tracked symlink paths between bounded periodic full-directory
// reconciliations. Known symlink paths are re-stat'd without holding p.mu.
func (p *WarmPool) lockWithTrackedReferrers() (map[string][]string, bool) {
	for attempt := 1; attempt < maxUnlockedReferrerScans; attempt++ {
		p.mu.Lock()
		if p.lastRefWalk.IsZero() || p.refWalkNeeded || p.now().Sub(p.lastRefWalk) >= p.reconcileInterval() {
			p.mu.Unlock()
			return p.lockWithReferrers()
		}
		tracked := cloneReferrers(p.slotRefs)
		epoch := p.epoch
		p.mu.Unlock()

		verified := p.verifyTrackedReferrers(tracked)

		p.mu.Lock()
		if p.epoch == epoch && !p.refWalkNeeded {
			p.slotRefs = cloneReferrers(verified)
			return verified, true
		}
		p.mu.Unlock()
	}
	return p.lockWithReferrers()
}

func (p *WarmPool) verifyTrackedReferrers(tracked map[string][]string) map[string][]string {
	out := make(map[string][]string, len(tracked))
	for slot, links := range tracked {
		for _, linkPath := range links {
			info, err := os.Lstat(linkPath)
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			target, err := os.Readlink(linkPath)
			if err != nil || target == "" {
				continue
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(linkPath), target)
			}
			if p.canonicalPath(target) == slot {
				out[slot] = append(out[slot], linkPath)
			}
		}
	}
	return out
}

func cloneReferrers(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for k, v := range in {
		if len(v) > 0 {
			out[k] = append([]string(nil), v...)
		}
	}
	return out
}

// slotReferrers scans all candidate lane roots (.tillr/lanes, .tillr/items,
// explicit LaneRoot, and the parent directory of .pool-lanes) for any
// <item>/worktree or <item>/nodes/<node>/worktree symlinks pointing into this
// pool's Tier-2 root. It returns the sorted list of symlink paths per canonical
// slot path and scanOK=false if any existing lane root could not be read.
// It reads only immutable config and the filesystem, so it must run without p.mu
// held; callers that decide on lease state use lockWithReferrers.
func (p *WarmPool) slotReferrers() (map[string][]string, bool) {
	out := map[string][]string{}
	if p == nil {
		return out, true
	}
	p.walkCount.Add(1)
	tier2Root := p.canonicalPath(p.Tier2Root())
	if tier2Root == "" {
		return out, true
	}
	roots := p.candidateLaneRoots(tier2Root)
	if len(roots) == 0 {
		return out, true
	}
	seenLinks := map[string]bool{}
	checkLink := func(wtPath string) {
		info, err := os.Lstat(wtPath)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return
		}
		target, err := os.Readlink(wtPath)
		if err != nil || target == "" {
			return
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(wtPath), target)
		}
		clean := p.canonicalPath(target)
		if filepath.Dir(clean) == tier2Root && strings.HasPrefix(filepath.Base(clean), "slot-") {
			linkKey := filepath.Join(p.canonicalPath(filepath.Dir(wtPath)), filepath.Base(wtPath))
			if !seenLinks[linkKey] {
				seenLinks[linkKey] = true
				out[clean] = append(out[clean], linkKey)
			}
		}
	}
	scanOK := true
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				scanOK = false
			}
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() {
				continue
			}
			if strings.HasPrefix(name, ".") && name != ".order-record" {
				continue
			}
			laneDir := filepath.Join(root, name)
			checkLink(filepath.Join(laneDir, "worktree"))
			if name == ".order-record" {
				if recEntries, err := os.ReadDir(laneDir); err == nil {
					for _, re := range recEntries {
						if !re.IsDir() || strings.HasPrefix(re.Name(), ".") {
							continue
						}
						checkLink(filepath.Join(laneDir, re.Name(), "worktree"))
					}
				}
				continue
			}
			nodesDir := filepath.Join(laneDir, "nodes")
			if nodeEntries, err := os.ReadDir(nodesDir); err == nil {
				for _, ne := range nodeEntries {
					if !ne.IsDir() || strings.HasPrefix(ne.Name(), ".") {
						continue
					}
					checkLink(filepath.Join(nodesDir, ne.Name(), "worktree"))
				}
			}
		}
	}
	for slot := range out {
		sort.Strings(out[slot])
	}
	return out, scanOK
}

func slotLockFilePath(tier2Root, slotName string) string {
	return filepath.Join(tier2Root, ".slot-locks", slotName+".lock")
}

func writeSlotLockMetadata(f *os.File, cleanSlot string) {
	if f == nil {
		return
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, io.SeekStart)
	_, _ = fmt.Fprintf(f, "pid=%d slot=%s acquired_at=%s\n", os.Getpid(), cleanSlot, time.Now().UTC().Format(time.RFC3339Nano))
}

// tryAcquireNewSlotLockLocked acquires a fresh exclusive non-blocking flock for
// cleanSlot. If this WarmPool already holds a lock for cleanSlot, it returns
// (false, nil) so Acquire can never double-assign an already-locked slot.
func (p *WarmPool) tryAcquireNewSlotLockLocked(tier2Root, cleanSlot string) (bool, error) {
	if p.slotLocks[cleanSlot] != nil {
		return false, nil
	}
	return p.acquireSlotFlockLocked(tier2Root, cleanSlot)
}

// ensureSlotLockLocked ensures this WarmPool holds the exclusive flock for
// cleanSlot, reusing an already-held lock owned by this pool (used by ReuseSlot).
func (p *WarmPool) ensureSlotLockLocked(tier2Root, cleanSlot string) (bool, error) {
	if p.slotLocks[cleanSlot] != nil {
		return true, nil
	}
	return p.acquireSlotFlockLocked(tier2Root, cleanSlot)
}

func (p *WarmPool) acquireSlotFlockLocked(tier2Root, cleanSlot string) (bool, error) {
	if tier2Root == "" {
		return true, nil
	}
	// Defensive invariant: never overwrite an already-open slot lock descriptor.
	if p.slotLocks[cleanSlot] != nil {
		p.unlockSlotLocked(cleanSlot)
	}
	lockPath := slotLockFilePath(tier2Root, filepath.Base(cleanSlot))
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return false, fmt.Errorf("creating slot lock dir %s: %w", filepath.Dir(lockPath), err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return false, fmt.Errorf("opening slot lock %s: %w", lockPath, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return false, nil
		}
		return false, fmt.Errorf("locking slot %s: %w", lockPath, err)
	}
	writeSlotLockMetadata(f, cleanSlot)
	p.slotLocks[cleanSlot] = f
	return true, nil
}

func (p *WarmPool) unlockSlotLocked(cleanSlot string) {
	if f := p.slotLocks[cleanSlot]; f != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		delete(p.slotLocks, cleanSlot)
	}
}

func (p *WarmPool) broadcastWaiterLocked() {
	close(p.notify)
	p.notify = make(chan struct{})
}

func (p *WarmPool) verifySlotUncollided(slotPath string, allowSingleReferrer bool) error {
	clean := p.canonicalPath(slotPath)
	referrers, scanOK := p.slotReferrers()
	if !scanOK {
		return fmt.Errorf("%w: unable to scan lane roots before preparing %s", errSlotReferenced, clean)
	}
	refs := referrers[clean]
	if !allowSingleReferrer && len(refs) > 0 {
		return fmt.Errorf("%w: warm lane slot %s is already referenced by live worktree symlink(s): %s", errSlotReferenced, clean, strings.Join(refs, ", "))
	}
	if allowSingleReferrer && len(refs) > 1 {
		return fmt.Errorf("%w: warm lane slot %s is referenced by multiple live worktree symlinks: %s", errSlotReferenced, clean, strings.Join(refs, ", "))
	}
	return nil
}

// detachIdleBranchHolders detaches idle sibling slots whose HEAD still names
// refs/heads/<branch>, because git refuses to check that branch out in target
// while another worktree holds it. Only idle, unlinked slots are touched; a
// leased, linked, or mid-transition sibling is left alone.
func (p *WarmPool) detachIdleBranchHolders(ctx context.Context, branch, target string) error {
	if branch == "" {
		return nil
	}
	targetClean := canonicalSlotPath(target)
	ref := "refs/heads/" + branch
	referrers, scanOK := p.lockWithReferrers()
	var candidates []string
	if scanOK {
		for _, dir := range p.idle {
			clean := canonicalSlotPath(dir)
			if clean == targetClean || len(referrers[clean]) > 0 || p.inUse[clean] || p.preparing[clean] || p.detaching[clean] || p.removing[clean] || p.slotLocks[clean] != nil {
				continue
			}
			candidates = append(candidates, clean)
		}
	}
	p.mu.Unlock()
	for _, clean := range candidates {
		out, err := p.slotGitOutput(ctx, clean, "symbolic-ref", "-q", "HEAD")
		if err != nil || strings.TrimSpace(out) != ref {
			continue
		}
		if err := p.detachIdleSlot(ctx, clean); err != nil {
			return fmt.Errorf("detaching idle sibling warm lane slot %s from %s: %w", clean, ref, err)
		}
	}
	return nil
}

// detachIdleSlot detaches HEAD of one idle slot while holding it in inUse and
// detaching, then returns it to the idle list whether or not the detach worked.
func (p *WarmPool) detachIdleSlot(ctx context.Context, clean string) error {
	referrers, scanOK := p.lockWithReferrers()
	idleIdx := slices.IndexFunc(p.idle, func(dir string) bool { return canonicalSlotPath(dir) == clean })
	if !scanOK || idleIdx < 0 || len(referrers[clean]) > 0 || p.inUse[clean] || p.preparing[clean] || p.detaching[clean] || p.removing[clean] || p.slotLocks[clean] != nil {
		p.mu.Unlock()
		return nil
	}
	p.idle = slices.Delete(p.idle, idleIdx, idleIdx+1)
	p.inUse[clean] = true
	p.detaching[clean] = true
	p.epoch++
	p.mu.Unlock()

	detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_, detachErr := p.slotGitOutput(detachCtx, clean, "checkout", "--detach", "--force", "HEAD")

	p.mu.Lock()
	delete(p.detaching, clean)
	delete(p.inUse, clean)
	p.epoch++
	if !slices.ContainsFunc(p.idle, func(dir string) bool { return canonicalSlotPath(dir) == clean }) {
		p.idle = append(p.idle, clean)
	}
	p.broadcastWaiterLocked()
	p.mu.Unlock()
	return detachErr
}

func (p *WarmPool) prepareSlot(ctx context.Context, tier2Root, slotPath, branch, rev string, fromIdle, allowSingleReferrer bool) error {
	if err := p.verifySlotUncollided(slotPath, allowSingleReferrer); err != nil {
		return err
	}
	if err := os.MkdirAll(tier2Root, 0o755); err != nil {
		return fmt.Errorf("creating Tier-2 lane pool root %s: %w", tier2Root, err)
	}
	// If the slot already has a .git regular file (either from idle pool or
	// surviving a restart on Tier 2), try resetting it in place first.
	reused := false
	if info, err := os.Lstat(filepath.Join(slotPath, ".git")); err == nil && info.Mode().IsRegular() {
		if err := p.resetSlotInPlace(ctx, slotPath, branch, rev); err == nil {
			reused = true
		}
	}
	if !reused {
		if err := p.createSlotWorktree(ctx, slotPath, branch, rev); err != nil {
			return err
		}
	}
	if err := selectiveCleanSlot(ctx, slotPath, p.cfg.RepoRoot, p.cfg.PreservePaths, p.cfg.GitEnv); err != nil {
		return fmt.Errorf("selective clean in %s: %w", slotPath, err)
	}
	if len(p.cfg.DepsSyncCmd) > 0 {
		stateFile := slotStateFilePath(tier2Root, filepath.Base(slotPath))
		baseEnv := p.cfg.SyncEnv
		if baseEnv == nil {
			baseEnv = subprocenv.FromHost().Build()
		}
		syncEnv := SharedCacheEnv(baseEnv, p.getenv(detachedpool.ScratchDirEnv), p.cfg.LaneRoot, p.cfg.Tier2Dir)
		ran, retried, err := SyncDeps(ctx, slotPath, stateFile, p.cfg.PreservePaths, p.cfg.Lockfiles, p.cfg.DepsSyncCmd, syncEnv)
		if ran {
			p.synced.Add(1)
		}
		if retried {
			p.retried.Add(1)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *WarmPool) resetSlotInPlace(ctx context.Context, slotPath, branch, rev string) error {
	gitDir, err := verifyLinkedWorktree(ctx, slotPath, p.cfg.RepoRoot, p.cfg.GitEnv)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(gitDir, "locked")); err == nil {
		return fmt.Errorf("slot worktree %s is locked", slotPath)
	}
	for _, marker := range []string{"MERGE_HEAD", "REBASE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gitDir, marker)); err == nil {
			for _, sub := range [][]string{{"merge", "--abort"}, {"rebase", "--abort"}, {"cherry-pick", "--abort"}, {"revert", "--abort"}} {
				_, _ = p.slotGitOutput(ctx, slotPath, sub...)
			}
			break
		}
	}
	if branch != "" {
		if _, err := p.slotGitOutput(ctx, slotPath, "checkout", "--force", "-B", branch, rev); err != nil {
			return err
		}
	} else {
		if _, err := p.slotGitOutput(ctx, slotPath, "checkout", "--detach", "--force", rev); err != nil {
			return err
		}
	}
	if _, err := p.slotGitOutput(ctx, slotPath, "reset", "--hard", rev); err != nil {
		return err
	}
	return nil
}

func (p *WarmPool) createSlotWorktree(ctx context.Context, slotPath, branch, rev string) error {
	return p.withRegistryLock(ctx, func() error {
		_, _ = p.gitOutput(ctx, p.cfg.RepoRoot, "worktree", "remove", "--force", slotPath)
		_ = os.RemoveAll(slotPath)
		_, _ = p.gitOutput(ctx, p.cfg.RepoRoot, "worktree", "prune")
		args := []string{"worktree", "add", "--force"}
		if branch != "" {
			args = append(args, "-B", branch, slotPath, rev)
		} else {
			args = append(args, "--detach", slotPath, rev)
		}
		if _, err := p.gitOutput(ctx, p.cfg.RepoRoot, args...); err != nil {
			cleanup := context.WithoutCancel(ctx)
			_, _ = p.gitOutput(cleanup, p.cfg.RepoRoot, "worktree", "remove", "--force", slotPath)
			_ = os.RemoveAll(slotPath)
			_, _ = p.gitOutput(cleanup, p.cfg.RepoRoot, "worktree", "prune")
			return fmt.Errorf("creating warm lane slot %s at %s: %w", slotPath, rev, err)
		}
		p.created.Add(1)
		return nil
	})
}

func (p *WarmPool) removeWorktree(ctx context.Context, slotPath string) {
	if slotPath == "" || p.cfg.RepoRoot == "" {
		return
	}
	_ = p.withRegistryLock(ctx, func() error {
		if p.cfg.UnlockWorktree != nil {
			_, _, _, _ = p.cfg.UnlockWorktree(ctx, p.cfg.RepoRoot, "", slotPath)
		}
		_, _ = p.gitOutput(ctx, p.cfg.RepoRoot, "worktree", "remove", "--force", slotPath)
		_ = os.RemoveAll(slotPath)
		_, _ = p.gitOutput(ctx, p.cfg.RepoRoot, "worktree", "prune")
		return nil
	})
}

// SelectiveClean runs `git clean -ffdx` in worktree while excluding every path
// in preservePaths via `-e <path>` so heavy dependency trees survive across runs.
func SelectiveClean(ctx context.Context, worktree string, preservePaths []string, gitEnv []string) error {
	return selectiveCleanSlot(ctx, worktree, "", preservePaths, gitEnv)
}

func selectiveCleanSlot(ctx context.Context, worktree, repoRoot string, preservePaths []string, gitEnv []string) error {
	if _, err := verifyLinkedWorktree(ctx, worktree, repoRoot, gitEnv); err != nil {
		return fmt.Errorf("refusing git clean in %s: %w", worktree, err)
	}
	args := []string{"clean", "-ffdx"}
	for _, raw := range preservePaths {
		clean := normalizePreservePath(raw)
		if clean == "" {
			continue
		}
		args = append(args, "-e", clean)
	}
	if _, err := runSlotGit(ctx, worktree, repoRoot, gitEnv, args...); err != nil {
		return fmt.Errorf("git -C %s %s: %w", worktree, strings.Join(args, " "), err)
	}
	return nil
}

type slotSyncState struct {
	LockfileHash  string   `json:"lockfile_hash,omitempty"`
	SyncedAt      string   `json:"synced_at,omitempty"`
	PreservePaths []string `json:"preserve_paths,omitempty"`
}

// SyncDeps runs lockfile-hash-gated dependency sync in worktree.
//
// When lockfiles are configured and their combined SHA-256 matches the last
// synced hash in stateFile (and all preservePaths exist on disk), depsSyncCmd is
// skipped (ran=false). Otherwise depsSyncCmd is executed. If the first attempt
// fails (corrupted preserved dependency tree), SyncDeps automatically wipes all
// preservePaths inside worktree and retries depsSyncCmd once (retried=true).
// If the retry also fails, the error is returned for normal escalation.
func SyncDeps(ctx context.Context, worktree, stateFile string, preservePaths, lockfiles, depsSyncCmd []string, env []string) (ran bool, retried bool, err error) {
	if len(depsSyncCmd) == 0 {
		return false, false, nil
	}
	currentHash, err := HashLockfiles(worktree, lockfiles)
	if err != nil {
		return false, false, fmt.Errorf("hashing lockfiles: %w", err)
	}
	if currentHash != "" && stateFile != "" && allPreservePathsExist(worktree, preservePaths) {
		if prev, err := readSlotSyncState(stateFile); err == nil && prev.LockfileHash == currentHash {
			return false, false, nil
		}
	}

	ran = true
	firstErr := runDepsSyncCmd(ctx, worktree, depsSyncCmd, env)
	if firstErr == nil {
		if stateFile != "" && currentHash != "" {
			_ = writeSlotSyncState(stateFile, slotSyncState{
				LockfileHash:  currentHash,
				SyncedAt:      time.Now().UTC().Format(time.RFC3339),
				PreservePaths: append([]string(nil), preservePaths...),
			})
		}
		return ran, false, nil
	}

	// Self-healing on corruption: wipe this slot's preserve_paths, clear saved
	// lockfile state, and retry deps_sync_cmd once.
	retried = true
	if stateFile != "" {
		_ = os.Remove(stateFile)
	}
	for _, raw := range preservePaths {
		clean := normalizePreservePath(raw)
		if clean == "" {
			continue
		}
		_ = os.RemoveAll(filepath.Join(worktree, filepath.FromSlash(clean)))
	}
	retryErr := runDepsSyncCmd(ctx, worktree, depsSyncCmd, env)
	if retryErr != nil {
		return ran, retried, fmt.Errorf("deps sync failed (%v); auto-wipe retry also failed: %w", firstErr, retryErr)
	}
	if stateFile != "" && currentHash != "" {
		_ = writeSlotSyncState(stateFile, slotSyncState{
			LockfileHash:  currentHash,
			SyncedAt:      time.Now().UTC().Format(time.RFC3339),
			PreservePaths: append([]string(nil), preservePaths...),
		})
	}
	return ran, retried, nil
}

// HashLockfiles computes a deterministic SHA-256 hex digest over the configured
// lockfiles in worktree. Returns "" when lockfiles is empty.
func HashLockfiles(worktree string, lockfiles []string) (string, error) {
	if len(lockfiles) == 0 {
		return "", nil
	}
	sorted := make([]string, 0, len(lockfiles))
	for _, raw := range lockfiles {
		clean := normalizePreservePath(raw)
		if clean != "" {
			sorted = append(sorted, clean)
		}
	}
	if len(sorted) == 0 {
		return "", nil
	}
	sort.Strings(sorted)
	h := sha256.New()
	for _, rel := range sorted {
		_, _ = io.WriteString(h, rel)
		_, _ = h.Write([]byte{0})
		p := filepath.Join(worktree, filepath.FromSlash(rel))
		data, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			_, _ = io.WriteString(h, "<missing>\x00")
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reading lockfile %s: %w", rel, err)
		}
		_, _ = fmt.Fprintf(h, "%d\x00", len(data))
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func allPreservePathsExist(worktree string, preservePaths []string) bool {
	for _, raw := range preservePaths {
		clean := normalizePreservePath(raw)
		if clean == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(worktree, filepath.FromSlash(clean))); err != nil {
			return false
		}
	}
	return true
}

func runDepsSyncCmd(ctx context.Context, worktree string, argv []string, env []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = worktree
	subprocenv.Tool(env).Apply(cmd)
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
		return fmt.Errorf("command %q failed: %w: %s", strings.Join(argv, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func slotStateFilePath(tier2Root, slotName string) string {
	return filepath.Join(tier2Root, ".slot-state", slotName+".json")
}

func readSlotSyncState(path string) (slotSyncState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return slotSyncState{}, err
	}
	var st slotSyncState
	if err := json.Unmarshal(raw, &st); err != nil {
		return slotSyncState{}, err
	}
	return st, nil
}

func writeSlotSyncState(path string, st slotSyncState) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".slot-state-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

func normalizePreservePath(raw string) string {
	trimmed := strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if trimmed == "" || trimmed == "." {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(trimmed))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") || clean == ".git" || strings.HasPrefix(clean, ".git/") {
		return ""
	}
	return clean
}

func (p *WarmPool) canonicalPath(path string) string {
	if path == "" {
		return ""
	}
	if p == nil {
		return canonicalSlotPath(path)
	}
	p.canonMu.RLock()
	if cached, ok := p.canonCache[path]; ok {
		p.canonMu.RUnlock()
		return cached
	}
	p.canonMu.RUnlock()

	resolved := canonicalSlotPath(path)
	p.canonMu.Lock()
	if p.canonCache == nil {
		p.canonCache = make(map[string]string, 64)
	} else if len(p.canonCache) >= 4096 {
		clear(p.canonCache)
	}
	p.canonCache[path] = resolved
	p.canonMu.Unlock()
	return resolved
}

func canonicalSlotPath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	var tail []string
	cur := path
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return path
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
	}
}

func (p *WarmPool) withRegistryLock(ctx context.Context, fn func() error) error {
	if p.cfg.WithRegistryLock != nil {
		return p.cfg.WithRegistryLock(ctx, p.cfg.RepoRoot, fn)
	}
	return fn()
}

func (p *WarmPool) slotGitOutput(ctx context.Context, slotPath string, args ...string) (string, error) {
	return runSlotGit(ctx, slotPath, p.cfg.RepoRoot, p.cfg.GitEnv, args...)
}

func (p *WarmPool) gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitCommand(ctx, dir, p.cfg.GitEnv, args...)
}

// slotGitSpec returns the Git profile for commands targeting slotPath, with
// GIT_CEILING_DIRECTORIES set so git can never ascend past slotPath into a parent
// repository (such as RepoRoot/.git when slots live under <repo>/.tillr/items/.pool-lanes).
func slotGitSpec(slotPath, repoRoot string, extraEnv []string) subprocenv.SubprocessEnvSpec {
	var ceilings []string
	seen := map[string]bool{}
	addCeiling := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		if !filepath.IsAbs(clean) {
			if abs, err := filepath.Abs(clean); err == nil {
				clean = filepath.Clean(abs)
			}
		}
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		ceilings = append(ceilings, clean)
	}
	if slotPath != "" {
		if abs, err := filepath.Abs(slotPath); err == nil {
			addCeiling(filepath.Dir(filepath.Clean(abs)))
		}
		if canon := canonicalSlotPath(slotPath); canon != "" {
			addCeiling(filepath.Dir(canon))
		}
	}
	if repoRoot != "" {
		if abs, err := filepath.Abs(repoRoot); err == nil {
			clean := filepath.Clean(abs)
			addCeiling(clean)
			addCeiling(filepath.Dir(clean))
		}
		if canon := canonicalSlotPath(repoRoot); canon != "" {
			addCeiling(canon)
			addCeiling(filepath.Dir(canon))
		}
	}

	spec := subprocenv.Git(nil, "").WithMergeRaw(extraEnv...)
	for _, kv := range spec.Build() {
		if val, ok := strings.CutPrefix(kv, "GIT_CEILING_DIRECTORIES="); ok {
			for _, existing := range filepath.SplitList(val) {
				addCeiling(existing)
			}
		}
	}
	return spec.WithGitCeiling(strings.Join(ceilings, string(os.PathListSeparator)))
}

// verifyLinkedWorktree fails closed unless slotPath is a real linked git worktree:
//   - <slotPath>/.git must exist as a regular file (never missing, never a .git dir),
//   - `git -C <slotPath> rev-parse --path-format=absolute --show-toplevel --git-dir --git-common-dir`
//     (run with GIT_CEILING_DIRECTORIES set) must resolve --show-toplevel to slotPath itself,
//   - --git-dir must be distinct from --git-common-dir (and distinct from <repoRoot>/.git).
func verifyLinkedWorktree(ctx context.Context, slotPath, repoRoot string, gitEnv []string) (string, error) {
	if strings.TrimSpace(slotPath) == "" {
		return "", fmt.Errorf("empty warm lane slot path")
	}
	absSlot, err := filepath.Abs(slotPath)
	if err != nil {
		return "", fmt.Errorf("resolving warm lane slot path %s: %w", slotPath, err)
	}
	resolvedSlot, err := filepath.EvalSymlinks(absSlot)
	if err != nil {
		return "", fmt.Errorf("warm lane slot %s does not resolve: %w", slotPath, err)
	}
	resolvedSlot = filepath.Clean(resolvedSlot)

	canonRepo := ""
	if strings.TrimSpace(repoRoot) != "" {
		canonRepo = canonicalSlotPath(repoRoot)
		if resolvedSlot == canonRepo {
			return "", fmt.Errorf("refusing to treat primary repository %s as a warm lane slot", resolvedSlot)
		}
	}

	gitFile := filepath.Join(resolvedSlot, ".git")
	info, err := os.Lstat(gitFile)
	if err != nil {
		return "", fmt.Errorf("warm lane slot %s is missing linked worktree .git file: %w", resolvedSlot, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("warm lane slot %s .git is not a regular file (mode=%s)", resolvedSlot, info.Mode())
	}

	out, err := runSlotGit(ctx, resolvedSlot, repoRoot, gitEnv, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("verifying linked worktree %s: %w", resolvedSlot, err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		return "", fmt.Errorf("verifying linked worktree %s: unexpected rev-parse output %q", resolvedSlot, out)
	}
	resolvedTop, err := filepath.EvalSymlinks(strings.TrimSpace(lines[0]))
	if err != nil {
		return "", fmt.Errorf("verifying linked worktree %s toplevel %q: %w", resolvedSlot, lines[0], err)
	}
	resolvedTop = filepath.Clean(resolvedTop)
	if resolvedTop != resolvedSlot {
		return "", fmt.Errorf("warm lane slot %s resolved to foreign git toplevel %s", resolvedSlot, resolvedTop)
	}
	if canonRepo != "" && resolvedTop == canonRepo {
		return "", fmt.Errorf("warm lane slot %s resolved to primary repository %s", resolvedSlot, canonRepo)
	}

	canonGitDir := canonicalSlotPath(strings.TrimSpace(lines[1]))
	canonCommonDir := canonicalSlotPath(strings.TrimSpace(lines[2]))
	if canonGitDir == "" || canonCommonDir == "" {
		return "", fmt.Errorf("verifying linked worktree %s: empty git-dir or git-common-dir", resolvedSlot)
	}
	if canonGitDir == canonCommonDir {
		return "", fmt.Errorf("warm lane slot %s git-dir %s equals git-common-dir %s (not a linked worktree)", resolvedSlot, canonGitDir, canonCommonDir)
	}
	if canonRepo != "" && canonGitDir == canonicalSlotPath(filepath.Join(canonRepo, ".git")) {
		return "", fmt.Errorf("warm lane slot %s git-dir %s points to primary repository .git", resolvedSlot, canonGitDir)
	}
	return canonGitDir, nil
}

func runSlotGit(ctx context.Context, slotPath, repoRoot string, gitEnv []string, args ...string) (string, error) {
	return runGitCommandWithSpec(ctx, slotPath, slotGitSpec(slotPath, repoRoot, gitEnv), args...)
}

func runGitCommand(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	return runGitCommandWithSpec(ctx, dir, subprocenv.Git(nil, "").WithMergeRaw(extraEnv...), args...)
}

// runGitCommandWithSpec runs git under spec, which must already be a Git
// profile. Its overrides are applied as built, so intentional entries survive.
func runGitCommandWithSpec(ctx context.Context, dir string, spec subprocenv.SubprocessEnvSpec, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	spec.Apply(cmd)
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
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
