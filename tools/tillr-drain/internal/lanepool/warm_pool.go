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
	// When nil, os.Environ() is used.
	SyncEnv []string

	// WithRegistryLock optionally serializes git worktree registry mutations.
	WithRegistryLock func(ctx context.Context, repo string, fn func() error) error

	// AuthorizeRoot optionally validates RepoRoot before adding a worktree.
	AuthorizeRoot func(repo string) error

	// UnlockWorktree optionally unlocks a stale worktree registration before removal.
	UnlockWorktree func(ctx context.Context, repo, common, work string) (string, time.Time, bool, error)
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

// WarmPool manages a bounded set of durable Tier-2 warm lane worktrees
// (slot-0..slot-N) with selective clean exclusions and lockfile-hash-gated
// dependency sync.
//
// Meaningful in-progress lane work ALWAYS lives on Tier 2 (TILLR_SCRATCH_DIR,
// [pool] tier2_dir, or <lane-root>/.pool-lanes) — NEVER Tier 1 tmpfs.
type WarmPool struct {
	cfg      WarmPoolConfig
	mu       sync.Mutex
	maxSlots int
	idle     []string
	inUse    map[string]bool
	closed   bool
	notify   chan struct{}
	created  atomic.Int64
	synced   atomic.Int64
	retried  atomic.Int64
}

// NewWarmPool constructs a WarmPool for cfg.
func NewWarmPool(cfg WarmPoolConfig) *WarmPool {
	maxSlots := cfg.MaxSlots
	if maxSlots <= 0 {
		maxSlots = DefaultMaxSlots(2, 0)
	}
	return &WarmPool{
		cfg:      cfg,
		maxSlots: maxSlots,
		inUse:    map[string]bool{},
		notify:   make(chan struct{}, 1),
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
	p.mu.Unlock()
	p.signalWaiter()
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

	slotPath, fromIdle, err := p.claimSlot(ctx, tier2Root)
	if err != nil {
		return "", func() {}, err
	}

	if err := p.prepareSlot(ctx, tier2Root, slotPath, branch, wantRev, fromIdle); err != nil {
		p.unclaimOnError(ctx, slotPath, fromIdle)
		return "", func() {}, err
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			p.Release(context.Background(), slotPath)
		})
	}
	return slotPath, release, nil
}

// ReuseSlot resets, selectively cleans, and dependency-syncs an already-leased
// slot in place without releasing it back to the pool.
func (p *WarmPool) ReuseSlot(ctx context.Context, slotPath, branch, rev string) error {
	if p == nil || p.cfg.RepoRoot == "" {
		return fmt.Errorf("cannot reuse warm lane slot: no repository configured")
	}
	wantRev, err := p.gitOutput(ctx, p.cfg.RepoRoot, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return fmt.Errorf("resolving commit %s: %w", rev, err)
	}
	return p.prepareSlot(ctx, p.Tier2Root(), canonicalSlotPath(slotPath), branch, wantRev, true)
}

// Release detaches HEAD on slotPath (releasing any checked-out lane branch) and
// returns the slot to the idle list for reuse.
func (p *WarmPool) Release(ctx context.Context, slotPath string) {
	if p == nil || slotPath == "" {
		return
	}
	clean := canonicalSlotPath(slotPath)
	detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := os.Stat(filepath.Join(clean, ".git")); err == nil {
		_, _ = p.gitOutput(detachCtx, clean, "checkout", "--detach", "--force", "HEAD")
	}

	p.mu.Lock()
	delete(p.inUse, clean)
	if p.closed || len(p.idle)+len(p.inUse) >= p.maxSlots {
		closed := p.closed
		p.mu.Unlock()
		if !closed {
			p.removeWorktree(detachCtx, clean)
		}
		p.signalWaiter()
		return
	}
	if !slices.Contains(p.idle, clean) {
		p.idle = append(p.idle, clean)
	}
	p.mu.Unlock()
	p.signalWaiter()
}

// Close marks the pool closed and wakes any waiting callers. Tier-2 slot
// directories are left intact on disk so preserved dependencies survive restarts.
func (p *WarmPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.signalWaiter()
}

// DestroyIdle removes all currently idle warm slots from disk and git's worktree
// registry (used by tests or explicit teardown).
func (p *WarmPool) DestroyIdle(ctx context.Context) {
	if p == nil {
		return
	}
	p.mu.Lock()
	idle := append([]string(nil), p.idle...)
	p.idle = nil
	p.mu.Unlock()
	for _, dir := range idle {
		p.removeWorktree(ctx, dir)
	}
}

func (p *WarmPool) claimSlot(ctx context.Context, tier2Root string) (slotPath string, fromIdle bool, err error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return "", false, fmt.Errorf("warm lane pool is closed")
		}
		if n := len(p.idle); n > 0 {
			dir := p.idle[n-1]
			p.idle = p.idle[:n-1]
			p.inUse[dir] = true
			p.mu.Unlock()
			return dir, true, nil
		}
		if len(p.inUse) < p.maxSlots {
			dir := p.pickFreeSlotPathLocked(tier2Root)
			p.inUse[dir] = true
			p.mu.Unlock()
			return dir, false, nil
		}
		waitCh := p.notify
		p.mu.Unlock()

		select {
		case <-ctx.Done():
			return "", false, ctx.Err()
		case <-waitCh:
		}
	}
}

func (p *WarmPool) pickFreeSlotPathLocked(tier2Root string) string {
	for i := 0; ; i++ {
		cand := canonicalSlotPath(filepath.Join(tier2Root, fmt.Sprintf("slot-%d", i)))
		if !p.inUse[cand] && !slices.Contains(p.idle, cand) {
			return cand
		}
	}
}

func (p *WarmPool) unclaimOnError(ctx context.Context, slotPath string, fromIdle bool) {
	clean := canonicalSlotPath(slotPath)
	p.mu.Lock()
	delete(p.inUse, clean)
	p.mu.Unlock()
	if !fromIdle {
		// If we failed before the slot was usable, remove any half-created worktree.
		if _, err := os.Stat(filepath.Join(clean, ".git")); err != nil {
			p.removeWorktree(context.WithoutCancel(ctx), clean)
		}
	}
	p.signalWaiter()
}

func (p *WarmPool) signalWaiter() {
	select {
	case p.notify <- struct{}{}:
	default:
	}
}

func (p *WarmPool) prepareSlot(ctx context.Context, tier2Root, slotPath, branch, rev string, fromIdle bool) error {
	if err := os.MkdirAll(tier2Root, 0o755); err != nil {
		return fmt.Errorf("creating Tier-2 lane pool root %s: %w", tier2Root, err)
	}
	// If the slot already has a .git file (either from idle pool or surviving a
	// restart on Tier 2), try resetting it in place first.
	reused := false
	if info, err := os.Stat(filepath.Join(slotPath, ".git")); err == nil && !info.IsDir() {
		if err := p.resetSlotInPlace(ctx, slotPath, branch, rev); err == nil {
			reused = true
		}
	}
	if !reused {
		if err := p.createSlotWorktree(ctx, slotPath, branch, rev); err != nil {
			return err
		}
	}
	if err := SelectiveClean(ctx, slotPath, p.cfg.PreservePaths, p.cfg.GitEnv); err != nil {
		return fmt.Errorf("selective clean in %s: %w", slotPath, err)
	}
	if len(p.cfg.DepsSyncCmd) > 0 {
		stateFile := slotStateFilePath(tier2Root, filepath.Base(slotPath))
		baseEnv := p.cfg.SyncEnv
		if baseEnv == nil {
			baseEnv = os.Environ()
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
	gitDirOut, err := p.gitOutput(ctx, slotPath, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return err
	}
	gitDir := strings.TrimSpace(gitDirOut)
	if _, err := os.Stat(filepath.Join(gitDir, "locked")); err == nil {
		return fmt.Errorf("slot worktree %s is locked", slotPath)
	}
	for _, marker := range []string{"MERGE_HEAD", "REBASE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gitDir, marker)); err == nil {
			for _, sub := range [][]string{{"merge", "--abort"}, {"rebase", "--abort"}, {"cherry-pick", "--abort"}, {"revert", "--abort"}} {
				_, _ = p.gitOutput(ctx, slotPath, sub...)
			}
			break
		}
	}
	if branch != "" {
		if _, err := p.gitOutput(ctx, slotPath, "checkout", "--force", "-B", branch, rev); err != nil {
			return err
		}
	} else {
		if _, err := p.gitOutput(ctx, slotPath, "checkout", "--detach", "--force", rev); err != nil {
			return err
		}
	}
	if _, err := p.gitOutput(ctx, slotPath, "reset", "--hard", rev); err != nil {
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
	args := []string{"-C", worktree, "clean", "-ffdx"}
	for _, raw := range preservePaths {
		clean := normalizePreservePath(raw)
		if clean == "" {
			continue
		}
		args = append(args, "-e", clean)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	if len(gitEnv) > 0 {
		cmd.Env = append(os.Environ(), gitEnv...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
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
	if len(env) > 0 {
		cmd.Env = env
	}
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

func canonicalSlotPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(parent, filepath.Base(path))
	}
	return filepath.Clean(path)
}

func (p *WarmPool) withRegistryLock(ctx context.Context, fn func() error) error {
	if p.cfg.WithRegistryLock != nil {
		return p.cfg.WithRegistryLock(ctx, p.cfg.RepoRoot, fn)
	}
	return fn()
}

func (p *WarmPool) gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if len(p.cfg.GitEnv) > 0 {
		cmd.Env = append(os.Environ(), p.cfg.GitEnv...)
	}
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
