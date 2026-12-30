package detachedpool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/sharedlanedeps"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const (
	// EphemeralDirEnv overrides the Tier-1 base directory for warm detached worktrees.
	// When unset or empty, EphemeralDetachedRoot defaults to <os.TempDir()>/tillr-ephemeral.
	EphemeralDirEnv = "TILLR_EPHEMERAL_DIR"

	// ScratchDirEnv overrides the Tier-2 fast local scratch directory used when Tier 1
	// lacks conservative free-space headroom.
	ScratchDirEnv = "TILLR_SCRATCH_DIR"

	// Tier1MinFreeBytesEnv overrides the minimum free bytes required on Tier 1 before
	// spilling new slots to Tier 2 (default 2 GiB).
	Tier1MinFreeBytesEnv = "TILLR_TIER1_MIN_FREE_BYTES"

	// Tier1MinFreePctEnv overrides the minimum free percentage of filesystem capacity
	// required on Tier 1 before spilling new slots to Tier 2 (default 25).
	Tier1MinFreePctEnv = "TILLR_TIER1_MIN_FREE_PCT"

	// DefaultTier1MinFreeBytes is the default absolute free-space floor for Tier 1 (2 GiB).
	DefaultTier1MinFreeBytes uint64 = 2 << 30

	// DefaultTier1MinFreePct is the default percentage free-space floor for Tier 1 (25%).
	DefaultTier1MinFreePct uint64 = 25

	// DefaultMaxIdle bounds the number of warm detached slots retained in the pool.
	DefaultMaxIdle = 8

	// FallbackScratchSubdir is the directory name under LaneRoot used when Tier 1 spills
	// to Tier 2 and TILLR_SCRATCH_DIR is unset.
	FallbackScratchSubdir = ".pool-detached"

	// FallbackLanePoolSubdir is the directory name under LaneRoot used for the Tier-2
	// warm lane worktree pool when neither TILLR_SCRATCH_DIR is set.
	FallbackLanePoolSubdir = ".pool-lanes"
)

// Config configures a shared warm detached-worktree pool for one repository.
type Config struct {
	RepoRoot string
	LaneRoot string
	MaxIdle  int

	// Getenv optionally overrides os.Getenv (e.g., to honor ProcessSteps.ChildEnv).
	Getenv func(key string) string

	// WithRegistryLock optionally serializes git worktree registry mutations.
	WithRegistryLock func(ctx context.Context, repo string, fn func() error) error

	// AuthorizeRoot optionally validates RepoRoot before adding a worktree.
	AuthorizeRoot func(repo string) error

	// UnlockWorktree optionally unlocks a stale worktree registration before removal.
	UnlockWorktree func(ctx context.Context, repo, common, work string) (string, time.Time, bool, error)

	// ClearAbandoned optionally cleans abandoned registrations under parent once per pool.
	ClearAbandoned func(ctx context.Context, repo, parent string)

	// GitEnv optionally appends environment variables to git subprocesses.
	GitEnv []string

	// Statfs optionally overrides syscall.Statfs probing for tests.
	Statfs func(path string) (totalBytes, availBytes uint64, err error)
}

// Pool manages a bounded set of warm detached git worktrees placed on Tier 1
// (tmpfs / TILLR_EPHEMERAL_DIR) with conservative spillover to Tier 2
// (TILLR_SCRATCH_DIR or <lane-root>/.pool-detached).
type Pool struct {
	cfg     Config
	mu      sync.Mutex
	idle    []string
	inUse   map[string]bool
	cleaned map[string]bool
	parents map[string]bool
	// slotLocks holds the per-slot owner lease (flock on the sibling
	// .<slot>.owner.lock file) for every slot this pool created, keyed by
	// filepath.Clean(slot dir). See docs/design/detached-slot-orphan-recovery.md.
	slotLocks map[string]*os.File
	closed    bool
	created   atomic.Int64
}

// New constructs a Pool for cfg.
func New(cfg Config) *Pool {
	return &Pool{
		cfg:       cfg,
		inUse:     map[string]bool{},
		cleaned:   map[string]bool{},
		parents:   map[string]bool{},
		slotLocks: map[string]*os.File{},
	}
}

// EphemeralDetachedRoot returns the Tier-1 per-repo directory for warm detached
// worktrees: <base>/<repo-scope>/detached, where base is ephemeralEnvVal or
// <os.TempDir()>/tillr-ephemeral.
func EphemeralDetachedRoot(repoRoot, ephemeralEnvVal string) string {
	base := strings.TrimSpace(ephemeralEnvVal)
	if base == "" {
		base = filepath.Join(os.TempDir(), "tillr-ephemeral")
	}
	base = canonicalBasePath(base)
	return filepath.Join(base, repoScope(repoRoot), "detached")
}

// ScratchDetachedRoot returns the Tier-2 spillover directory for warm detached
// worktrees: <TILLR_SCRATCH_DIR>/<repo-scope>/detached when scratchEnvVal is set,
// otherwise <laneRoot>/.pool-detached when laneRoot is non-empty, or "" if neither
// is configured.
func ScratchDetachedRoot(repoRoot, laneRoot, scratchEnvVal string) string {
	if scratch := strings.TrimSpace(scratchEnvVal); scratch != "" {
		return filepath.Join(canonicalBasePath(scratch), repoScope(repoRoot), "detached")
	}
	if lane := strings.TrimSpace(laneRoot); lane != "" {
		return filepath.Join(canonicalBasePath(lane), FallbackScratchSubdir)
	}
	return ""
}

// Tier2LanePoolRoot returns the durable Tier-2 directory for the warm lane
// worktree pool (NEVER Tier 1 tmpfs):
//  1. <tier2DirOverride>/<repo-scope>/lanes when tier2DirOverride is set;
//  2. <TILLR_SCRATCH_DIR>/<repo-scope>/lanes when scratchEnvVal is set;
//  3. <laneRoot>/.pool-lanes when laneRoot is non-empty;
//  4. "" otherwise.
func Tier2LanePoolRoot(repoRoot, laneRoot, tier2DirOverride, scratchEnvVal string) string {
	if override := strings.TrimSpace(tier2DirOverride); override != "" {
		base := override
		if !filepath.IsAbs(base) && strings.TrimSpace(repoRoot) != "" {
			base = filepath.Join(repoRoot, base)
		}
		return filepath.Join(canonicalBasePath(base), repoScope(repoRoot), "lanes")
	}
	if scratch := strings.TrimSpace(scratchEnvVal); scratch != "" {
		return filepath.Join(canonicalBasePath(scratch), repoScope(repoRoot), "lanes")
	}
	if lane := strings.TrimSpace(laneRoot); lane != "" {
		return filepath.Join(canonicalBasePath(lane), FallbackLanePoolSubdir)
	}
	return ""
}

// HasTier1Headroom reports whether dir's filesystem has at least
// max(minFreePct% of total, minFreeBytes) available bytes.
func HasTier1Headroom(dir string, getenv func(string) string, statfsFn func(string) (uint64, uint64, error)) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	if statfsFn == nil {
		statfsFn = statfsBytes
	}
	probeDir := nearestExistingDir(dir)
	if probeDir == "" {
		return false
	}
	total, avail, err := statfsFn(probeDir)
	if err != nil || total == 0 {
		return false
	}
	minBytes := parseEnvUint64(getenv, Tier1MinFreeBytesEnv, DefaultTier1MinFreeBytes)
	minPct := parseEnvUint64(getenv, Tier1MinFreePctEnv, DefaultTier1MinFreePct)
	if minPct > 100 {
		return false
	}
	pctBytes := (total/100)*minPct + ((total%100)*minPct)/100
	required := minBytes
	if pctBytes > required {
		required = pctBytes
	}
	return avail >= required
}

// ResolveDetachedRoot chooses Tier 1 when conservative free-space headroom is met,
// and otherwise spills safely to Tier 2. Environment values override [storage].
func ResolveDetachedRoot(repoRoot, laneRoot string, getenv func(string) string, statfsFn func(string) (uint64, uint64, error)) (string, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	ephemeral := getenv(EphemeralDirEnv)
	if ephemeral == "" {
		if configured, err := settings.ResolveEphemeralDir(repoRoot, getenv); err == nil {
			ephemeral = configured
		}
	}
	scratch := getenv(ScratchDirEnv)
	if scratch == "" {
		if configured, err := settings.ResolveScratchDir(repoRoot, getenv); err == nil {
			scratch = configured
		}
	}
	tier1 := EphemeralDetachedRoot(repoRoot, ephemeral)
	if HasTier1Headroom(tier1, getenv, statfsFn) {
		return tier1, false
	}
	if tier2 := ScratchDetachedRoot(repoRoot, laneRoot, scratch); tier2 != "" {
		return tier2, true
	}
	return tier1, true
}

func (p *Pool) getenv(key string) string {
	if p != nil && p.cfg.Getenv != nil {
		return p.cfg.Getenv(key)
	}
	return os.Getenv(key)
}

func (p *Pool) repoKey() string {
	if p.cfg.RepoRoot != "" {
		return p.cfg.RepoRoot
	}
	return p.cfg.LaneRoot
}

// Tier1Root returns this pool's Tier-1 detached worktree directory.
func (p *Pool) Tier1Root() string {
	dir := p.getenv(EphemeralDirEnv)
	if dir == "" {
		dir, _ = settings.ResolveEphemeralDir(p.repoKey(), p.getenv)
	}
	return EphemeralDetachedRoot(p.repoKey(), dir)
}

// ScratchRoot returns this pool's Tier-2 spillover detached worktree directory.
func (p *Pool) ScratchRoot() string {
	dir := p.getenv(ScratchDirEnv)
	if dir == "" {
		dir, _ = settings.ResolveScratchDir(p.repoKey(), p.getenv)
	}
	return ScratchDetachedRoot(p.repoKey(), p.cfg.LaneRoot, dir)
}

// ResolveRoot returns the directory new slots will be allocated in and whether
// Tier 1 spilled over to Tier 2.
func (p *Pool) ResolveRoot() (string, bool) {
	return ResolveDetachedRoot(p.repoKey(), p.cfg.LaneRoot, p.getenv, p.cfg.Statfs)
}

// CreatedCount returns the number of times this pool ran `git worktree add`.
func (p *Pool) CreatedCount() int64 {
	if p == nil {
		return 0
	}
	return p.created.Load()
}

// Owns reports whether wt is currently held in-use or idle in this pool.
func (p *Pool) Owns(wt string) bool {
	if p == nil || wt == "" {
		return false
	}
	clean := filepath.Clean(wt)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inUse[clean] {
		return true
	}
	for _, dir := range p.idle {
		if filepath.Clean(dir) == clean {
			return true
		}
	}
	return false
}

// Acquire returns a detached worktree checked out at rev and a release callback.
// When an idle warm slot is available, it is reset in place via
// `git checkout --detach --force <rev>` + `git reset --hard <rev>` + `git clean -ffdx`.
// Otherwise a new slot is allocated in Tier 1 (or spilled to Tier 2 if Tier 1 headroom
// is insufficient). Calling release returns the slot to the pool on normal completion,
// or destroys it if ctx was cancelled, the pool is closed, or the idle cap is full.
func (p *Pool) Acquire(ctx context.Context, rev string) (string, func(), error) {
	if p == nil || p.cfg.RepoRoot == "" {
		return "", func() {}, fmt.Errorf("cannot check out %s: no repository configured", shortSHA(rev))
	}
	if p.cfg.AuthorizeRoot != nil {
		if err := p.cfg.AuthorizeRoot(p.cfg.RepoRoot); err != nil {
			return "", func() {}, err
		}
	}
	wantRev, err := p.gitOutput(ctx, p.cfg.RepoRoot, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return "", func() {}, fmt.Errorf("checking out %s: %w", shortSHA(rev), err)
	}
	tier1 := p.Tier1Root()
	tier2 := p.ScratchRoot()

	for {
		dir, ok := p.popIdle(tier1, tier2)
		if !ok {
			break
		}
		if p.reuseSlot(ctx, dir, wantRev) {
			if err := p.reconcileSharedDeps(ctx, dir); err != nil {
				p.makeRelease(ctx, dir)()
				return "", func() {}, err
			}
			return dir, p.makeRelease(ctx, dir), nil
		}
		p.untrack(dir)
		p.destroySlot(dir)
		if err := ctx.Err(); err != nil {
			return "", func() {}, err
		}
	}

	parent, _ := p.ResolveRoot()
	dir, err := p.createSlot(ctx, parent, wantRev)
	if err != nil {
		return "", func() {}, err
	}
	p.mu.Lock()
	if p.inUse == nil {
		p.inUse = map[string]bool{}
	}
	if p.parents == nil {
		p.parents = map[string]bool{}
	}
	p.inUse[dir] = true
	p.parents[parent] = true
	p.mu.Unlock()
	if err := p.reconcileSharedDeps(ctx, dir); err != nil {
		p.makeRelease(ctx, dir)()
		return "", func() {}, err
	}
	return dir, p.makeRelease(ctx, dir), nil
}

func (p *Pool) reconcileSharedDeps(ctx context.Context, worktree string) error {
	cfg, err := settings.Read(p.cfg.RepoRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(cfg.Pool.SharedDeps) == 0 {
		return nil
	}
	return sharedlanedeps.Reconcile(ctx, p.cfg.RepoRoot, worktree, cfg.Pool.SharedDeps, func(ctx context.Context, dir string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		subprocenv.Git(p.cfg.GitEnv, "").Apply(cmd)
		out, err := cmd.Output()
		return string(out), err
	})
}

// Close removes all idle warm worktrees owned by this pool, prunes git worktree
// metadata, and marks the pool closed so any in-flight checkouts destroy their
// worktrees on release instead of returning them to the pool.
func (p *Pool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	idle := p.idle
	p.idle = nil
	parents := make([]string, 0, len(p.parents)+2)
	for dir := range p.parents {
		parents = append(parents, dir)
	}
	p.mu.Unlock()

	if len(idle) > 0 && p.cfg.RepoRoot != "" {
		if err := p.withRegistryLock(context.Background(), func() error {
			for _, dir := range idle {
				_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "unlock", dir)
				_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "remove", "--force", dir)
				if err := os.RemoveAll(dir); err == nil {
					p.releaseSlotLock(dir)
				}
			}
			_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "prune")
			return nil
		}); err != nil {
			fmt.Fprintf(os.Stderr, "tillr-drain: closing detached worktree pool: %v\n", err)
		}
	}
	for _, parent := range parents {
		_ = os.Remove(parent)
	}
	if tier1 := p.Tier1Root(); tier1 != "" {
		_ = os.Remove(tier1)
	}
	if tier2 := p.ScratchRoot(); tier2 != "" {
		_ = os.Remove(tier2)
	}
}

func (p *Pool) popIdle(tier1, tier2 string) (string, bool) {
	for {
		p.mu.Lock()
		n := len(p.idle)
		if n == 0 || p.closed {
			p.mu.Unlock()
			return "", false
		}
		dir := p.idle[n-1]
		p.idle = p.idle[:n-1]
		parent := filepath.Dir(dir)
		if parent != tier1 && (tier2 == "" || parent != tier2) {
			p.mu.Unlock()
			p.destroySlot(dir)
			continue
		}
		if p.inUse == nil {
			p.inUse = map[string]bool{}
		}
		p.inUse[dir] = true
		p.mu.Unlock()
		return dir, true
	}
}

func (p *Pool) untrack(dir string) {
	p.mu.Lock()
	delete(p.inUse, dir)
	p.mu.Unlock()
}

func (p *Pool) makeRelease(ctx context.Context, dir string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			keep := ctx.Err() == nil
			p.mu.Lock()
			delete(p.inUse, dir)
			maxIdle := p.cfg.MaxIdle
			if maxIdle <= 0 {
				maxIdle = DefaultMaxIdle
			}
			if keep && !p.closed && len(p.idle) < maxIdle {
				p.idle = append(p.idle, dir)
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
			p.destroySlot(dir)
		})
	}
}

func (p *Pool) createSlot(ctx context.Context, parent, wantRev string) (string, error) {
	var dir string
	err := p.withRegistryLock(ctx, func() error {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("creating worktree directory %s: %w", parent, err)
		}
		p.mu.Lock()
		alreadyCleaned := p.cleaned[parent]
		if !alreadyCleaned {
			if p.cleaned == nil {
				p.cleaned = map[string]bool{}
			}
			p.cleaned[parent] = true
		}
		p.mu.Unlock()
		if !alreadyCleaned && p.cfg.ClearAbandoned != nil {
			p.cfg.ClearAbandoned(ctx, p.cfg.RepoRoot, parent)
		}
		var err error
		dir, err = os.MkdirTemp(parent, "slot-")
		if err != nil {
			return fmt.Errorf("creating detached worktree directory under %s: %w", parent, err)
		}
		// MkdirTemp makes the slot root 0700. Git gives the worktree contents
		// the usual 0755, so other users (a test runner) must be able to enter it.
		if err := os.Chmod(dir, 0o755); err != nil {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("making detached worktree directory %s readable: %w", dir, err)
		}
		lock, err := acquireOwnerLock(dir)
		if err != nil {
			_ = os.RemoveAll(dir)
			return err
		}
		cmd := p.gitCmd(ctx, p.cfg.RepoRoot, "worktree", "add", "--detach", "--force", dir, wantRev)
		cmd.WaitDelay = 30 * time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			releaseOwnerLock(dir, lock)
			if p.cfg.UnlockWorktree != nil {
				if _, _, _, uerr := p.cfg.UnlockWorktree(context.WithoutCancel(ctx), p.cfg.RepoRoot, "", dir); uerr == nil {
					_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "remove", "--force", dir)
				}
			} else {
				_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "unlock", dir)
				_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "remove", "--force", dir)
			}
			_ = os.RemoveAll(dir)
			_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "prune")
			return fmt.Errorf("checking out %s: %w: %s", shortSHA(wantRev), err, strings.TrimSpace(string(out)))
		}
		p.mu.Lock()
		if p.slotLocks == nil {
			p.slotLocks = map[string]*os.File{}
		}
		p.slotLocks[filepath.Clean(dir)] = lock
		p.mu.Unlock()
		p.created.Add(1)
		return nil
	})
	if err != nil {
		return "", err
	}
	return dir, nil
}

func (p *Pool) destroySlot(dir string) {
	if dir == "" || p.cfg.RepoRoot == "" {
		return
	}
	reapSlotProcessGroups(dir)
	if err := p.withRegistryLock(context.Background(), func() error {
		_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "unlock", dir)
		_ = p.gitRun(context.Background(), p.cfg.RepoRoot, "worktree", "remove", "--force", dir)
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		p.releaseSlotLock(dir)
		return nil
	}); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-drain: cleaning detached worktree %s: %v\n", dir, err)
	}
}

// releaseSlotLock unlinks the owner lease of dir (after the slot is gone) and
// drops the pool's descriptor, releasing the flock.
func (p *Pool) releaseSlotLock(dir string) {
	clean := filepath.Clean(dir)
	p.mu.Lock()
	lock := p.slotLocks[clean]
	delete(p.slotLocks, clean)
	p.mu.Unlock()
	if lock != nil {
		releaseOwnerLock(clean, lock)
	}
}

func (p *Pool) reuseSlot(ctx context.Context, dir, wantRev string) bool {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	if err != nil || info.IsDir() {
		return false
	}
	gitDir, err := p.gitOutput(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return false
	}
	if worktreeInProgress(gitDir) {
		for _, sub := range [][]string{{"merge", "--abort"}, {"rebase", "--abort"}, {"cherry-pick", "--abort"}, {"revert", "--abort"}} {
			_, _ = p.gitOutput(ctx, dir, sub...)
		}
	}
	if _, err := p.gitOutput(ctx, dir, "clean", "-ffdx"); err != nil {
		return false
	}
	if _, err := p.gitOutput(ctx, dir, "checkout", "--detach", "--force", wantRev); err != nil {
		return false
	}
	if _, err := p.gitOutput(ctx, dir, "reset", "--hard", wantRev); err != nil {
		return false
	}
	if _, err := p.gitOutput(ctx, dir, "clean", "-ffdx"); err != nil {
		return false
	}
	head, err := p.gitOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil || head != wantRev {
		return false
	}
	branch, err := p.gitOutput(ctx, dir, "branch", "--show-current")
	if err != nil || branch != "" {
		return false
	}
	return true
}

func (p *Pool) withRegistryLock(ctx context.Context, fn func() error) error {
	if p.cfg.WithRegistryLock != nil {
		return p.cfg.WithRegistryLock(ctx, p.cfg.RepoRoot, fn)
	}
	return fn()
}

func (p *Pool) gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	subprocenv.Git(nil, "").WithMergeRaw(p.cfg.GitEnv...).Apply(cmd)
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
	return cmd
}

func (p *Pool) gitRun(ctx context.Context, dir string, args ...string) error {
	return p.gitCmd(ctx, dir, args...).Run()
}

func (p *Pool) gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := p.gitCmd(ctx, dir, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func worktreeInProgress(gitDir string) bool {
	for _, marker := range []string{"MERGE_HEAD", "REBASE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gitDir, marker)); err == nil {
			return true
		}
	}
	return false
}

func repoScope(repoRoot string) string { return settings.RepoStorageScope(repoRoot) }

func canonicalBasePath(path string) string {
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

func parseEnvUint64(getenv func(string) string, key string, fallback uint64) uint64 {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return fallback
	}
	return v
}

func nearestExistingDir(dir string) string {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return ""
	}
	cur := clean
	for {
		if info, err := os.Stat(cur); err == nil && info.IsDir() {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
