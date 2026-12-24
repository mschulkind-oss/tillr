package detachedpool

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// DefaultMaxRecoverPerPass bounds how many abandoned slots one recovery pass reclaims.
const DefaultMaxRecoverPerPass = 32

// Closed retention reasons recorded by RecoverAbandoned.
const (
	ReasonLivePoolOwner        = "live-pool-owner"
	ReasonLiveProcessHolder    = "live-process-holder"
	ReasonMissingOwnerLock     = "missing-owner-lock"
	ReasonInspectionFailed     = "ownership-inspection-failed"
	ReasonNonOwnedRegistration = "non-owned-registration"
	ReasonLockedWorktree       = "locked-worktree"
	ReasonAttachedBranch       = "attached-branch"
	ReasonDirtyWorktree        = "dirty-worktree"
	ReasonDirtyCheckFailed     = "dirty-check-failed"
	ReasonDeferredPassCap      = "deferred-pass-cap"
	ReasonRemoveFailed         = "remove-failed"
	ReasonAbandonedSlot        = "abandoned-detached-slot"
)

const ownerLockSuffix = ".owner.lock"

// ownerLockPath returns the sibling owner lease for slot dir:
// <parent>/.<slot-name>.owner.lock. It sits outside the worktree so git status
// never sees it and git clean inside the slot never removes it.
func ownerLockPath(dir string) string {
	return filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+ownerLockSuffix)
}

// acquireOwnerLock creates the owner lease for dir and takes a non-blocking
// exclusive flock on it. The returned descriptor holds the lease until closed.
func acquireOwnerLock(dir string) (*os.File, error) {
	path := ownerLockPath(dir)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening owner lease %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("locking owner lease %s: %w", path, err)
	}
	return f, nil
}

// releaseOwnerLock unlinks the lease of dir while still holding the flock, then
// unlocks and closes it. Callers invoke it only after dir is gone (or never created).
func releaseOwnerLock(dir string, f *os.File) {
	if f == nil {
		return
	}
	_ = os.Remove(ownerLockPath(dir))
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

// CandidateDetachedRoots returns the finite, deduplicated, repository-scoped set
// of detached-slot roots for repoRoot: the current Tier-1 and Tier-2 roots, the
// lane-root spillover fallback, the legacy default ephemeral root, the explicit
// /tmp/tillr-ephemeral root when the temp dir differs, and extraRoots. Nothing
// else is scanned.
func CandidateDetachedRoots(repoRoot, laneRoot, legacyTmpDir string, getenv func(string) string, extraRoots ...string) []string {
	if getenv == nil {
		getenv = os.Getenv
	}
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if strings.TrimSpace(p) == "" {
			return
		}
		c := canonicalBasePath(p)
		if seen[c] {
			return
		}
		seen[c] = true
		out = append(out, c)
	}
	ephemeral := getenv(EphemeralDirEnv)
	if ephemeral == "" {
		ephemeral, _ = settings.ResolveEphemeralDir(repoRoot, getenv)
	}
	scratch := getenv(ScratchDirEnv)
	if scratch == "" {
		scratch, _ = settings.ResolveScratchDir(repoRoot, getenv)
	}
	add(EphemeralDetachedRoot(repoRoot, ephemeral))
	add(ScratchDetachedRoot(repoRoot, laneRoot, scratch))
	if lane := strings.TrimSpace(laneRoot); lane != "" {
		add(filepath.Join(canonicalBasePath(lane), FallbackScratchSubdir))
	}
	add(EphemeralDetachedRoot(repoRoot, ""))
	if legacyTmpDir != "" {
		add(EphemeralDetachedRoot(repoRoot, filepath.Join(legacyTmpDir, "tillr-ephemeral")))
	} else if filepath.Clean(os.TempDir()) != "/tmp" {
		add(EphemeralDetachedRoot(repoRoot, filepath.Join("/tmp", "tillr-ephemeral")))
	}
	for _, extra := range extraRoots {
		add(extra)
	}
	return out
}

// SlotRecoveryEntry is one reclaimed or retained detached slot.
type SlotRecoveryEntry struct {
	Root   string `json:"root"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Bytes  int64  `json:"bytes,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// RecoveryReport is the structured evidence of one RecoverAbandoned pass.
type RecoveryReport struct {
	DryRun        bool                `json:"dry_run,omitempty"`
	RootsScanned  []string            `json:"roots_scanned,omitempty"`
	Reclaimed     []SlotRecoveryEntry `json:"reclaimed,omitempty"`
	Retained      []SlotRecoveryEntry `json:"retained,omitempty"`
	DeferredCount int                 `json:"deferred_count,omitempty"`
	FreedBytes    int64               `json:"freed_bytes,omitempty"`
	Errors        []string            `json:"errors,omitempty"`
}

// RecoverOptions configures RecoverAbandoned. Every predicate fails closed:
// a nil or erroring inspector retains the slot.
type RecoverOptions struct {
	RepoRoot          string
	LaneRoot          string
	Getenv            func(string) string
	LegacyTmpDir      string   // optional override for /tmp in deterministic tests
	ExtraRoots        []string // optional additional detached roots
	LocalOwns         func(wt string) bool
	HoldersOfWorktree func(paths ...string) ([]int, error)
	WithRegistryLock  func(ctx context.Context, repo string, fn func() error) error
	GitEnv            []string
	MaxPerPass        int
	DryRun            bool
}

// RecoverAbandoned reclaims clean, unlocked, detached slots whose owner lease is
// free (no live pool, no live process holder) and that are registered to repoRoot.
// It never signals processes and never deletes with os.RemoveAll on a registered slot.
func RecoverAbandoned(ctx context.Context, opts RecoverOptions) (RecoveryReport, error) {
	rep := RecoveryReport{DryRun: opts.DryRun}
	if strings.TrimSpace(opts.RepoRoot) == "" {
		err := errors.New("detached recovery: no repository root; reclaiming nothing")
		rep.Errors = append(rep.Errors, err.Error())
		return rep, err
	}
	maxPer := opts.MaxPerPass
	if maxPer <= 0 {
		maxPer = DefaultMaxRecoverPerPass
	}
	roots := CandidateDetachedRoots(opts.RepoRoot, opts.LaneRoot, opts.LegacyTmpDir, opts.Getenv, opts.ExtraRoots...)
	type candidate struct{ root, dir string }
	var candidates []candidate
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		entries, err := os.ReadDir(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("reading %s: %v", root, err))
			continue
		}
		rep.RootsScanned = append(rep.RootsScanned, root)
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "slot-") {
				candidates = append(candidates, candidate{root, filepath.Join(root, entry.Name())})
			}
		}
	}
	// Git is consulted only once a candidate slot exists, so an empty or
	// non-git setup runs no git at all.
	if len(candidates) > 0 {
		commonDir, err := gitCommonDir(ctx, opts)
		if err != nil {
			err = fmt.Errorf("detached recovery: resolving git common dir: %w", err)
			rep.Errors = append(rep.Errors, err.Error())
			return rep, err
		}
		for _, c := range candidates {
			if err := ctx.Err(); err != nil {
				return rep, err
			}
			recoverSlot(ctx, opts, &rep, commonDir, maxPer, c.root, c.dir)
		}
	}
	if !opts.DryRun {
		if len(rep.Reclaimed) > 0 {
			_ = withLock(ctx, opts, func() error {
				_ = gitRunIn(ctx, opts, opts.RepoRoot, "worktree", "prune")
				return nil
			})
		}
		for _, root := range roots {
			CleanOrphanOwnerLocks(root)
		}
	}
	return rep, nil
}

func withLock(ctx context.Context, opts RecoverOptions, fn func() error) error {
	if opts.WithRegistryLock != nil {
		return opts.WithRegistryLock(ctx, opts.RepoRoot, fn)
	}
	return fn()
}

func gitCommonDir(ctx context.Context, opts RecoverOptions) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", "-C", opts.RepoRoot, "rev-parse", "--path-format=absolute", "--git-common-dir")
	subprocenv.Git(nil, "").WithMergeRaw(opts.GitEnv...).Apply(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return "", errors.New("empty git common dir")
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir), nil
}

func gitRunIn(ctx context.Context, opts RecoverOptions, dir string, args ...string) error {
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", append([]string{"-C", dir}, args...)...)
	subprocenv.Git(nil, "").WithMergeRaw(opts.GitEnv...).Apply(cmd)
	return cmd.Run()
}

func retain(rep *RecoveryReport, root, slotDir, reason, detail string) {
	rep.Retained = append(rep.Retained, SlotRecoveryEntry{
		Root: root, Name: filepath.Base(slotDir), Path: slotDir, Reason: reason, Detail: detail,
	})
}

// recoverSlot runs the ordered fail-closed predicate pipeline for one slot.
func recoverSlot(ctx context.Context, opts RecoverOptions, rep *RecoveryReport, commonDir string, maxPer int, root, slotDir string) {
	info, err := os.Lstat(slotDir)
	if err != nil {
		retain(rep, root, slotDir, ReasonInspectionFailed, err.Error())
		return
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	if opts.LocalOwns != nil && opts.LocalOwns(slotDir) {
		retain(rep, root, slotDir, ReasonLivePoolOwner, "owned by local pool")
		return
	}

	// Owner lease probe: the flock is held (and so is ownership) until f closes.
	lockPath := ownerLockPath(slotDir)
	f, err := os.OpenFile(lockPath, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		retain(rep, root, slotDir, ReasonMissingOwnerLock, "no owner lease file")
		return
	}
	if err != nil {
		retain(rep, root, slotDir, ReasonInspectionFailed, err.Error())
		return
	}
	defer f.Close()
	fdStat, err := f.Stat()
	if err != nil || !fdStat.Mode().IsRegular() {
		retain(rep, root, slotDir, ReasonInspectionFailed, "owner lease is not a regular file")
		return
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			retain(rep, root, slotDir, ReasonLivePoolOwner, "owner lease held")
		} else {
			retain(rep, root, slotDir, ReasonInspectionFailed, err.Error())
		}
		return
	}
	pathStat, err := os.Lstat(lockPath)
	if err != nil || !os.SameFile(fdStat, pathStat) {
		retain(rep, root, slotDir, ReasonInspectionFailed, "owner lease changed during probe")
		return
	}

	if opts.HoldersOfWorktree == nil {
		retain(rep, root, slotDir, ReasonInspectionFailed, "no holder inspector")
		return
	}
	holders, err := opts.HoldersOfWorktree(slotDir)
	if err != nil {
		retain(rep, root, slotDir, ReasonInspectionFailed, err.Error())
		return
	}
	if len(holders) > 0 {
		retain(rep, root, slotDir, ReasonLiveProcessHolder, fmt.Sprintf("%d holder(s)", len(holders)))
		return
	}

	gitdir, reason, detail := registeredGitdir(slotDir, commonDir)
	if reason != "" {
		retain(rep, root, slotDir, reason, detail)
		return
	}
	if _, err := os.Lstat(filepath.Join(gitdir, "locked")); err == nil {
		retain(rep, root, slotDir, ReasonLockedWorktree, "git locked file present")
		return
	} else if !errors.Is(err, fs.ErrNotExist) {
		retain(rep, root, slotDir, ReasonInspectionFailed, err.Error())
		return
	}
	head, err := os.ReadFile(filepath.Join(gitdir, "HEAD"))
	if err != nil {
		retain(rep, root, slotDir, ReasonInspectionFailed, err.Error())
		return
	}
	if strings.HasPrefix(strings.TrimSpace(string(head)), "ref: ") {
		retain(rep, root, slotDir, ReasonAttachedBranch, "HEAD names a branch")
		return
	}

	if worktreeInProgress(gitdir) {
		retain(rep, root, slotDir, ReasonDirtyWorktree, "operation in progress")
		return
	}
	dirty, err := worktreeStatus(ctx, slotDir, opts.GitEnv)
	if err != nil {
		retain(rep, root, slotDir, ReasonDirtyCheckFailed, err.Error())
		return
	}
	if dirty != "" {
		retain(rep, root, slotDir, ReasonDirtyWorktree, "status not clean")
		return
	}

	slotBytes := dirSize(slotDir)
	if len(rep.Reclaimed) >= maxPer {
		rep.DeferredCount++
		retain(rep, root, slotDir, ReasonDeferredPassCap, "pass cap reached")
		return
	}
	entry := SlotRecoveryEntry{Root: root, Name: filepath.Base(slotDir), Path: slotDir, Reason: ReasonAbandonedSlot, Bytes: slotBytes}
	if opts.DryRun {
		rep.Reclaimed = append(rep.Reclaimed, entry)
		rep.FreedBytes += slotBytes
		return
	}
	err = withLock(ctx, opts, func() error {
		_ = gitRunIn(ctx, opts, opts.RepoRoot, "worktree", "unlock", slotDir)
		if err := gitRunIn(ctx, opts, opts.RepoRoot, "worktree", "remove", "--force", slotDir); err != nil {
			return fmt.Errorf("git worktree remove %s: %w", slotDir, err)
		}
		if err := os.Remove(slotDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("removing leftover %s: %w", slotDir, err)
		}
		_ = os.Remove(lockPath)
		return nil
	})
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
		retain(rep, root, slotDir, ReasonRemoveFailed, err.Error())
		return
	}
	rep.Reclaimed = append(rep.Reclaimed, entry)
	rep.FreedBytes += slotBytes
}

// registeredGitdir proves slotDir is a linked worktree of commonDir whose
// registration points back at slotDir. It returns the resolved gitdir, or a
// retention reason when the proof fails.
func registeredGitdir(slotDir, commonDir string) (string, string, string) {
	raw, err := os.Lstat(filepath.Join(slotDir, ".git"))
	if err != nil {
		return "", ReasonInspectionFailed, err.Error()
	}
	if !raw.Mode().IsRegular() {
		return "", ReasonNonOwnedRegistration, ".git is not a regular file"
	}
	body, err := os.ReadFile(filepath.Join(slotDir, ".git"))
	if err != nil {
		return "", ReasonInspectionFailed, err.Error()
	}
	line := strings.TrimSpace(string(body))
	if !strings.HasPrefix(line, "gitdir: ") {
		return "", ReasonNonOwnedRegistration, "no gitdir pointer"
	}
	gitdir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir: "))
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(slotDir, gitdir)
	}
	resolved, err := filepath.EvalSymlinks(gitdir)
	if err != nil {
		return "", ReasonInspectionFailed, err.Error()
	}
	if filepath.Dir(resolved) != filepath.Join(commonDir, "worktrees") {
		return "", ReasonNonOwnedRegistration, "gitdir is not a registration of this repository"
	}
	back, err := os.ReadFile(filepath.Join(resolved, "gitdir"))
	if err != nil {
		return "", ReasonNonOwnedRegistration, "registration has no back-pointer"
	}
	backPath := strings.TrimSpace(string(back))
	if resolvedBack, err := filepath.EvalSymlinks(backPath); err == nil {
		backPath = resolvedBack
	}
	want := filepath.Join(slotDir, ".git")
	if resolvedWant, err := filepath.EvalSymlinks(want); err == nil {
		want = resolvedWant
	}
	if filepath.Clean(backPath) != filepath.Clean(want) {
		return "", ReasonNonOwnedRegistration, "registration points at another checkout"
	}
	return resolved, "", ""
}

// worktreeStatus returns the porcelain status of slotDir, bounded in time.
func worktreeStatus(ctx context.Context, slotDir string, gitEnv []string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", "-C", slotDir, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	subprocenv.Git(nil, "").WithMergeRaw(gitEnv...).Apply(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// CleanOrphanOwnerLocks removes owner leases under root whose slot directory is
// gone and whose flock is free. A held lease belongs to a live pool and is left alone.
func CleanOrphanOwnerLocks(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	names := make([]string, 0)
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, ".slot-") && strings.HasSuffix(n, ownerLockSuffix) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		slotName := strings.TrimSuffix(strings.TrimPrefix(n, "."), ownerLockSuffix)
		lockPath := filepath.Join(root, n)
		if _, err := os.Lstat(filepath.Join(root, slotName)); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		f, err := os.OpenFile(lockPath, os.O_RDWR|syscall.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			fdStat, ferr := f.Stat()
			pathStat, perr := os.Lstat(lockPath)
			if ferr == nil && perr == nil && fdStat.Mode().IsRegular() && os.SameFile(fdStat, pathStat) {
				if _, err := os.Lstat(filepath.Join(root, slotName)); errors.Is(err, fs.ErrNotExist) {
					_ = os.Remove(lockPath)
				}
			}
		}
		_ = f.Close()
	}
}
