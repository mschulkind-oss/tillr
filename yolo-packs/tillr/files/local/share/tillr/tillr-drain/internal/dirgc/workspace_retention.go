package dirgc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
)

const (
	// DefaultRollDirMaxAge is the retention age for orphaned tillr-roll-* and
	// tillr-build-* staging directories (24h).
	DefaultRollDirMaxAge = 24 * time.Hour
	// DefaultRollDirMaxBytes is the total byte cap on retained roll directories (1 GiB).
	DefaultRollDirMaxBytes int64 = 1 << 30

	// DefaultDurableWorktreeMaxAge is the retention age for finished durable
	// linked worktrees (24h).
	DefaultDurableWorktreeMaxAge = 24 * time.Hour
	// DefaultDurableWorktreeMaxCount caps how many durable worktrees are retained.
	DefaultDurableWorktreeMaxCount = 20
	// DefaultDurableWorktreeMaxBytes caps the bytes of retained durable worktrees (2 GiB).
	DefaultDurableWorktreeMaxBytes int64 = 2 << 30

	rollLockName = "tillr-roll.lock"
)

// RollSweepOptions configures one bounded pass over orphaned roll directories.
type RollSweepOptions struct {
	Roots           []string
	MaxAge          time.Duration
	MaxAgeSet       bool
	MaxBytes        int64
	MaxBytesSet     bool
	MaxItemsPerPass int
	DryRun          bool
	Now             time.Time
	HasLiveProcess  func(path string) bool
	RemoveDir       func(path string) error
}

// RollSweepReport summarizes one roll-directory sweep.
type RollSweepReport struct {
	nextExpiry    time.Time
	Pruned        []Entry  `json:"pruned,omitempty"`
	Skipped       []Entry  `json:"skipped,omitempty"`
	KeptCount     int      `json:"kept_count"`
	KeptBytes     int64    `json:"kept_bytes"`
	DeferredCount int      `json:"deferred_count,omitempty"`
	FreedBytes    int64    `json:"freed_bytes"`
	Errors        []string `json:"errors,omitempty"`
}

// IsStaleRollDirName reports whether a direct-child basename is a roll or build
// staging directory. Dotfiles, lock/stamp files, and bin/ never match.
func IsStaleRollDirName(name string) bool {
	if strings.HasPrefix(name, ".") {
		return false
	}
	return strings.HasPrefix(name, "tillr-roll-") || strings.HasPrefix(name, "tillr-build-")
}

// DefaultRollScanRoots returns the durable parent root named by YOLO_DURABLE_DIR,
// or nil when it is unset so non-jail installs scan only explicit roots.
func DefaultRollScanRoots() []string {
	if d := strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR")); d != "" {
		return dedupeCleanDirs([]string{d})
	}
	return nil
}

// rollLockHeld probes <dir>/tillr-roll.lock without creating it. Any failure
// other than a clean acquisition is treated as held (fail closed).
func rollLockHeld(dir string) bool {
	lock := filepath.Join(dir, rollLockName)
	if _, err := os.Lstat(lock); os.IsNotExist(err) {
		return false
	}
	f, err := os.OpenFile(lock, os.O_RDONLY, 0)
	if err != nil {
		return true
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

type rollCandidate struct {
	name    string
	path    string
	modTime time.Time
	bytes   int64
	reason  string
}

// SweepStaleRollDirs prunes expired and over-budget orphaned roll directories.
// It fails closed: a root whose tillr-roll.lock is held skips every candidate.
func SweepStaleRollDirs(ctx context.Context, opts RollSweepOptions) (RollSweepReport, error) {
	var rep RollSweepReport
	roots := dedupeCleanDirs(opts.Roots)
	if len(roots) == 0 {
		return rep, nil
	}
	maxAge := opts.MaxAge
	if !opts.MaxAgeSet && maxAge <= 0 {
		maxAge = DefaultRollDirMaxAge
	}
	if maxAge < 0 {
		return rep, fmt.Errorf("dirgc: roll max age must be >= 0, got %s", maxAge)
	}
	maxBytes := opts.MaxBytes
	if !opts.MaxBytesSet && maxBytes <= 0 {
		maxBytes = DefaultRollDirMaxBytes
	}
	if maxBytes < 0 {
		return rep, fmt.Errorf("dirgc: roll max bytes must be >= 0, got %d", maxBytes)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var cutoff time.Time
	if maxAge > 0 {
		cutoff = now.Add(-maxAge)
	}
	removeDir := opts.RemoveDir
	if removeDir == nil {
		removeDir = os.RemoveAll
	}

	var toPrune []rollCandidate
	var kept []rollCandidate
	for _, root := range roots {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		info, err := os.Lstat(root)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("stat %s: %v", root, err))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("reading %s: %v", root, err))
			continue
		}
		locked := rollLockHeld(root)
		for _, ent := range entries {
			name := ent.Name()
			if !IsStaleRollDirName(name) {
				continue
			}
			fullPath := filepath.Join(root, name)
			skip := func(reason string) {
				rep.Skipped = append(rep.Skipped, Entry{Kind: "roll-dir", Name: name, Path: fullPath, Reason: reason})
			}
			if ent.Type()&os.ModeSymlink != 0 {
				skip("symlink")
				continue
			}
			if !ent.IsDir() {
				continue
			}
			if locked {
				skip("active-roll-lock")
				continue
			}
			if opts.HasLiveProcess != nil && opts.HasLiveProcess(fullPath) {
				skip("live-process")
				continue
			}
			var modTime time.Time
			if fi, err := ent.Info(); err == nil {
				modTime = fi.ModTime().UTC()
			}
			c := rollCandidate{name: name, path: fullPath, modTime: modTime, bytes: dirBytes(fullPath)}
			if !cutoff.IsZero() && !modTime.After(cutoff) {
				c.reason = "expired-age"
				toPrune = append(toPrune, c)
				continue
			}
			if !cutoff.IsZero() {
				noteNextExpiry(&rep.nextExpiry, modTime.Add(maxAge))
			}
			kept = append(kept, c)
		}
	}

	var totalKept int64
	for _, c := range kept {
		totalKept += c.bytes
	}
	if maxBytes > 0 && totalKept > maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].modTime.Equal(kept[j].modTime) {
				return kept[i].modTime.Before(kept[j].modTime)
			}
			return kept[i].path < kept[j].path
		})
		evict := 0
		for evict < len(kept) && totalKept > maxBytes {
			c := kept[evict]
			totalKept -= c.bytes
			c.reason = "exceeds-byte-cap"
			toPrune = append(toPrune, c)
			evict++
		}
		kept = kept[evict:]
	}
	rep.KeptCount = len(kept)
	rep.KeptBytes = totalKept

	sort.Slice(toPrune, func(i, j int) bool {
		if !toPrune[i].modTime.Equal(toPrune[j].modTime) {
			return toPrune[i].modTime.Before(toPrune[j].modTime)
		}
		return toPrune[i].path < toPrune[j].path
	})
	pruned := 0
	for _, c := range toPrune {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		if opts.MaxItemsPerPass > 0 && pruned >= opts.MaxItemsPerPass {
			rep.DeferredCount++
			continue
		}
		if !opts.DryRun {
			if err := removeDir(c.path); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("removing roll dir %s: %v", c.path, err))
				continue
			}
		}
		pruned++
		rep.FreedBytes += c.bytes
		rep.Pruned = append(rep.Pruned, Entry{
			Kind: "roll-dir", Name: c.name, Path: c.path, Reason: c.reason, Bytes: c.bytes, ModTime: c.modTime,
		})
	}
	return rep, nil
}

// DurableWorktreeSweepOptions configures one bounded pass over durable linked worktrees.
type DurableWorktreeSweepOptions struct {
	RepoRoot        string
	Roots           []string
	ActivePaths     map[string]bool
	MaxAge          time.Duration
	MaxAgeSet       bool
	MaxCount        int
	MaxCountSet     bool
	MaxBytes        int64
	MaxBytesSet     bool
	MaxItemsPerPass int
	DryRun          bool
	Now             time.Time
	HasLiveProcess  func(path string) bool
	GitEnv          []string
	AsyncRemove     func(trashRoot, batchDir string)
}

// DurableWorktreeSweepReport summarizes one durable-worktree sweep.
type DurableWorktreeSweepReport struct {
	nextExpiry    time.Time
	Pruned        []Entry  `json:"pruned,omitempty"`
	Skipped       []Entry  `json:"skipped,omitempty"`
	KeptCount     int      `json:"kept_count"`
	KeptBytes     int64    `json:"kept_bytes"`
	DeferredCount int      `json:"deferred_count,omitempty"`
	FreedBytes    int64    `json:"freed_bytes"`
	Errors        []string `json:"errors,omitempty"`
}

// DefaultDurableWorktreeRoots returns <$YOLO_DURABLE_DIR>/worktrees when that
// directory exists, else nil.
func DefaultDurableWorktreeRoots(repoRoot string) []string {
	d := strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR"))
	if d == "" {
		return nil
	}
	wt := filepath.Join(d, "worktrees")
	if fi, err := os.Stat(wt); err != nil || !fi.IsDir() {
		return nil
	}
	return dedupeCleanDirs([]string{wt})
}

// gitCommonDir resolves the absolute common git directory of repoRoot.
func gitCommonDir(ctx context.Context, repoRoot string, gitEnv []string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "rev-parse", "--path-format=absolute", "--git-common-dir")
	gitSpec(gitEnv).Apply(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	dir := strings.TrimSpace(string(out))
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir), nil
}

// linkedWorktreeGitdir returns the worktree admin dir named by <dir>/.git when
// that is a regular "gitdir:" file pointing inside commonDir/worktrees/.
func linkedWorktreeGitdir(dir, commonDir string) (string, bool) {
	gitFile := filepath.Join(dir, ".git")
	fi, err := os.Lstat(gitFile)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	raw, err := os.ReadFile(gitFile)
	if err != nil {
		return "", false
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", false
	}
	target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	target = filepath.Clean(target)
	if !strings.HasPrefix(target, filepath.Join(commonDir, "worktrees")+string(filepath.Separator)) {
		return "", false
	}
	return target, true
}

// walkOwnedDurableWorktrees applies the same discovery scope to retention and its fingerprint.
func walkOwnedDurableWorktrees(ctx context.Context, root, repoRoot, commonDir string, visit func(path, gitdir string) error) error {
	var collect func(string, bool) error
	collect = func(dir string, allowGroup bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("reading %s: %w", dir, err)
		}
		var walkErr error
		for _, ent := range entries {
			if err := ctx.Err(); err != nil {
				return errors.Join(walkErr, err)
			}
			name := ent.Name()
			if strings.HasPrefix(name, ".") || !ent.IsDir() {
				continue
			}
			path := filepath.Join(dir, name)
			if path == repoRoot || strings.HasPrefix(path, filepath.Join(repoRoot, ".tillr")) {
				continue
			}
			if gitdir, owned := linkedWorktreeGitdir(path, commonDir); owned {
				walkErr = errors.Join(walkErr, visit(path, gitdir))
			} else if allowGroup {
				// Grouping directories without their own .git may hold worktrees one level down.
				if _, err := os.Lstat(filepath.Join(path, ".git")); os.IsNotExist(err) {
					walkErr = errors.Join(walkErr, collect(path, false))
				}
			}
		}
		return walkErr
	}
	return collect(root, true)
}

// SweepStaleDurableWorktrees prunes stale, clean, unlocked linked worktrees of
// the current repository under the configured durable roots.
func SweepStaleDurableWorktrees(ctx context.Context, opts DurableWorktreeSweepOptions) (DurableWorktreeSweepReport, error) {
	var rep DurableWorktreeSweepReport
	roots := dedupeCleanDirs(opts.Roots)
	if len(roots) == 0 {
		return rep, nil
	}
	if strings.TrimSpace(opts.RepoRoot) == "" {
		return rep, fmt.Errorf("dirgc: durable worktree sweep requires a repo root")
	}
	repoRoot, err := filepath.Abs(opts.RepoRoot)
	if err != nil {
		return rep, fmt.Errorf("dirgc: resolving repo root: %w", err)
	}
	commonDir, err := gitCommonDir(ctx, repoRoot, opts.GitEnv)
	if err != nil {
		// Not a git repository: fail closed and prune nothing.
		rep.Errors = append(rep.Errors, fmt.Sprintf("durable worktrees: %s is not a git repository: %v", repoRoot, err))
		return rep, nil
	}

	maxAge := opts.MaxAge
	if !opts.MaxAgeSet && maxAge <= 0 {
		maxAge = DefaultDurableWorktreeMaxAge
	}
	if maxAge < 0 {
		return rep, fmt.Errorf("dirgc: durable worktree max age must be >= 0, got %s", maxAge)
	}
	maxCount := opts.MaxCount
	if !opts.MaxCountSet && maxCount <= 0 {
		maxCount = DefaultDurableWorktreeMaxCount
	}
	if maxCount < 0 {
		return rep, fmt.Errorf("dirgc: durable worktree max count must be >= 0, got %d", maxCount)
	}
	maxBytes := opts.MaxBytes
	if !opts.MaxBytesSet && maxBytes <= 0 {
		maxBytes = DefaultDurableWorktreeMaxBytes
	}
	if maxBytes < 0 {
		return rep, fmt.Errorf("dirgc: durable worktree max bytes must be >= 0, got %d", maxBytes)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var cutoff time.Time
	if maxAge > 0 {
		cutoff = now.Add(-maxAge)
	}

	type wtCandidate struct {
		path    string
		root    string
		gitdir  string
		modTime time.Time
		bytes   int64
		reason  string
	}
	var found []wtCandidate
	skipped := func(path, reason string) {
		rep.Skipped = append(rep.Skipped, Entry{Kind: "durable-worktree", Name: filepath.Base(path), Path: path, Reason: reason})
	}

	if !opts.DryRun {
		for _, root := range roots {
			if opts.AsyncRemove != nil {
				opts.AsyncRemove(root, "")
			} else if err := scratchclean.SweepRemovingDir(ctx, root, nil); err != nil {
				rep.Errors = append(rep.Errors, err.Error())
			}
		}
	}
	for _, root := range roots {
		info, err := os.Lstat(root)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		if err := walkOwnedDurableWorktrees(ctx, root, repoRoot, commonDir, func(path, gitdir string) error {
			var modTime time.Time
			if fi, err := os.Lstat(path); err == nil {
				modTime = fi.ModTime().UTC()
			}
			found = append(found, wtCandidate{path: path, root: root, gitdir: gitdir, modTime: modTime, bytes: dirBytes(path)})
			return nil
		}); err != nil && ctx.Err() == nil {
			rep.Errors = append(rep.Errors, err.Error())
		}
	}

	var toPrune []wtCandidate
	var kept []wtCandidate
	for _, c := range found {
		if pathIsActive(c.path, opts.ActivePaths) {
			skipped(c.path, "active-worktree")
			continue
		}
		if _, err := os.Stat(filepath.Join(c.gitdir, "locked")); err == nil {
			skipped(c.path, "locked-worktree")
			continue
		}
		if opts.HasLiveProcess != nil && opts.HasLiveProcess(c.path) {
			skipped(c.path, "live-process")
			continue
		}
		dirty, err := isWorktreeDirty(ctx, c.path, opts.GitEnv)
		if err != nil {
			skipped(c.path, "git-status-error")
			continue
		}
		if dirty {
			skipped(c.path, "dirty-worktree")
			continue
		}
		if cutoff.IsZero() || c.modTime.After(cutoff) {
			if !cutoff.IsZero() {
				noteNextExpiry(&rep.nextExpiry, c.modTime.Add(maxAge))
			}
			kept = append(kept, c)
			continue
		}
		c.reason = "expired-age"
		toPrune = append(toPrune, c)
	}

	sortByAge := func(s []wtCandidate) {
		sort.Slice(s, func(i, j int) bool {
			if !s[i].modTime.Equal(s[j].modTime) {
				return s[i].modTime.Before(s[j].modTime)
			}
			return s[i].path < s[j].path
		})
	}
	sortByAge(kept)
	var keptBytes int64
	for _, c := range kept {
		keptBytes += c.bytes
	}
	evict := 0
	for evict < len(kept) && ((maxCount > 0 && len(kept)-evict > maxCount) || (maxBytes > 0 && keptBytes > maxBytes)) {
		c := kept[evict]
		keptBytes -= c.bytes
		if maxCount > 0 && len(kept)-evict > maxCount {
			c.reason = "exceeds-count-cap"
		} else {
			c.reason = "exceeds-byte-cap"
		}
		toPrune = append(toPrune, c)
		evict++
	}
	kept = kept[evict:]
	rep.KeptCount = len(kept)
	rep.KeptBytes = keptBytes

	sortByAge(toPrune)
	pruned := 0
	for _, c := range toPrune {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		if opts.MaxItemsPerPass > 0 && pruned >= opts.MaxItemsPerPass {
			rep.DeferredCount++
			continue
		}
		if !opts.DryRun {
			batch, err := scratchclean.StageRemoval(c.root, c.path)
			if err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("removing durable worktree %s: %v", c.path, err))
				continue
			}
			if opts.AsyncRemove != nil {
				opts.AsyncRemove(c.root, batch)
			} else if err := scratchclean.RemoveAllForce(batch); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("removing staged durable worktree %s: %v", c.path, err))
				continue
			}
		}
		pruned++
		rep.FreedBytes += c.bytes
		rep.Pruned = append(rep.Pruned, Entry{
			Kind: "durable-worktree", Name: filepath.Base(c.path), Path: c.path, Reason: c.reason, Bytes: c.bytes, ModTime: c.modTime,
		})
	}
	if !opts.DryRun && pruned > 0 {
		if err := runGit(ctx, repoRoot, opts.GitEnv, "worktree", "prune"); err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("pruning durable worktree registrations: %v", err))
		}
	}
	return rep, nil
}

// pathIsActive reports whether p, or the target its symlink resolves to, is
// listed in active (fail closed: an unresolvable path is compared literally).
func pathIsActive(p string, active map[string]bool) bool {
	if active[filepath.Clean(p)] {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil && active[filepath.Clean(resolved)] {
		return true
	}
	return false
}

// durableActivePaths returns every path that must never be pruned as a durable
// worktree: each active lane directory and its worktree, plus the symlink
// targets of every warm-pool slot (<laneRoot>/<name>/worktree, and
// <laneRoot>/.pool-*/<slot>/worktree), whether or not the slot is active.
func durableActivePaths(laneRoots []string, activeLanes map[string]bool) map[string]bool {
	out := make(map[string]bool)
	add := func(p string) {
		out[filepath.Clean(p)] = true
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			out[filepath.Clean(resolved)] = true
		}
	}
	for _, laneRoot := range laneRoots {
		for name := range activeLanes {
			add(filepath.Join(laneRoot, name))
			add(filepath.Join(laneRoot, name, "worktree"))
		}
		entries, err := os.ReadDir(laneRoot)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			name := ent.Name()
			if name == scratchclean.RemovingDirName {
				continue
			}
			if strings.HasPrefix(name, ".") {
				// Warm-pool directories (.pool-lanes, .pool-detached) hold slots one level down.
				slots, err := os.ReadDir(filepath.Join(laneRoot, name))
				if err != nil {
					continue
				}
				for _, slot := range slots {
					addSlotWorktree(filepath.Join(laneRoot, name, slot.Name(), "worktree"), add)
				}
				continue
			}
			addSlotWorktree(filepath.Join(laneRoot, name, "worktree"), add)
		}
	}
	return out
}

// addSlotWorktree protects a worktree path that is a symlink (warm-pool slot)
// by adding its resolved target; plain directories are covered by add's literal entry.
func addSlotWorktree(p string, add func(string)) {
	fi, err := os.Lstat(p)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return
	}
	add(p)
}
