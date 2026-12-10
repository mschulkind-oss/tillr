package dirgc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultCacheMaxAge is the default retention age for cache directory entries.
	DefaultCacheMaxAge = 7 * 24 * time.Hour
	// DefaultCacheMaxBytes is the default total byte cap per cache directory (512 MiB).
	DefaultCacheMaxBytes int64 = 512 << 20

	// DefaultBinCacheMaxAge is the default retention age for cache/tillr/bin entries.
	DefaultBinCacheMaxAge = 7 * 24 * time.Hour
	// DefaultBinCacheMaxBytes is the default byte cap for cache/tillr/bin (512 MiB).
	DefaultBinCacheMaxBytes int64 = 512 << 20

	// DefaultRepoGateCacheMaxAge is the default retention age for cache/tillr/repo-gate entries.
	DefaultRepoGateCacheMaxAge = 7 * 24 * time.Hour
	// DefaultRepoGateCacheMaxBytes is the default byte cap for cache/tillr/repo-gate (512 MiB).
	DefaultRepoGateCacheMaxBytes int64 = 512 << 20

	// DefaultShardDirMaxAge is the default retention age for stale sibling-cache
	// and go-shards temporary directories.
	DefaultShardDirMaxAge = 24 * time.Hour
	// DefaultShardDirMaxBytes is the default total byte cap across retained
	// sibling-cache and go-shards temporary directories (1 GiB).
	DefaultShardDirMaxBytes int64 = 1 << 30
)

// CacheDirBudget configures bounded age and size retention for one cache
// directory (such as cache/tillr/bin or cache/tillr/repo-gate).
type CacheDirBudget struct {
	Name        string
	Dir         string
	MaxAge      time.Duration
	MaxAgeSet   bool
	MaxBytes    int64
	MaxBytesSet bool
}

// CacheSweepOptions configures one bounded GC sweep over cache directories.
type CacheSweepOptions struct {
	Dirs            []CacheDirBudget
	CacheHome       string
	IncludeDefaults bool
	MaxItemsPerPass int
	DryRun          bool
	Now             time.Time
	HasLiveProcess  func(path string) bool
	RemovePath      func(path string) error
}

// CacheSweepReport summarizes one cache directory GC pass.
type CacheSweepReport struct {
	Pruned        []Entry  `json:"pruned,omitempty"`
	Skipped       []Entry  `json:"skipped,omitempty"`
	KeptCount     int      `json:"kept_count"`
	KeptBytes     int64    `json:"kept_bytes"`
	DeferredCount int      `json:"deferred_count,omitempty"`
	FreedBytes    int64    `json:"freed_bytes"`
	Errors        []string `json:"errors,omitempty"`
}

// ResolveCacheHome returns the cache home directory from override,
// $XDG_CACHE_HOME, or os.UserCacheDir().
func ResolveCacheHome(override string) string {
	if s := strings.TrimSpace(override); s != "" {
		return filepath.Clean(s)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Clean(xdg)
	}
	if dir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(dir) != "" {
		return filepath.Clean(dir)
	}
	return ""
}

// DefaultCacheDirBudgets returns the default bounded GC budgets for
// <cacheHome>/tillr/bin and <cacheHome>/tillr/repo-gate.
func DefaultCacheDirBudgets(cacheHome string) []CacheDirBudget {
	home := ResolveCacheHome(cacheHome)
	if home == "" {
		return nil
	}
	return []CacheDirBudget{
		{
			Name:     "tillr-bin",
			Dir:      filepath.Join(home, "tillr", "bin"),
			MaxAge:   DefaultBinCacheMaxAge,
			MaxBytes: DefaultBinCacheMaxBytes,
		},
		{
			Name:     "tillr-repo-gate",
			Dir:      filepath.Join(home, "tillr", "repo-gate"),
			MaxAge:   DefaultRepoGateCacheMaxAge,
			MaxBytes: DefaultRepoGateCacheMaxBytes,
		},
	}
}

type cacheCandidate struct {
	budgetName string
	name       string
	path       string
	modTime    time.Time
	bytes      int64
}

// SweepCacheDirs prunes expired and over-budget entries in configured cache
// directories while preserving current-* symlinks, their targets, current-*.tree
// metadata files, dotfiles, and entries with live processes.
func SweepCacheDirs(ctx context.Context, opts CacheSweepOptions) (CacheSweepReport, error) {
	var rep CacheSweepReport

	budgets := make([]CacheDirBudget, 0, len(opts.Dirs)+2)
	seenDirs := make(map[string]bool)
	addBudget := func(b CacheDirBudget) {
		dir := strings.TrimSpace(b.Dir)
		if dir == "" {
			return
		}
		if abs, err := filepath.Abs(dir); err == nil {
			dir = abs
		}
		dir = filepath.Clean(dir)
		if seenDirs[dir] {
			return
		}
		seenDirs[dir] = true
		b.Dir = dir
		if strings.TrimSpace(b.Name) == "" {
			b.Name = filepath.Base(dir)
		}
		budgets = append(budgets, b)
	}
	for _, b := range opts.Dirs {
		addBudget(b)
	}
	if opts.IncludeDefaults || strings.TrimSpace(opts.CacheHome) != "" {
		for _, b := range DefaultCacheDirBudgets(opts.CacheHome) {
			addBudget(b)
		}
	}
	if len(budgets) == 0 {
		return rep, nil
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	removePath := opts.RemovePath
	if removePath == nil {
		removePath = os.RemoveAll
	}

	type markedCacheCandidate struct {
		cacheCandidate
		reason string
	}
	var toPrune []markedCacheCandidate

	for _, b := range budgets {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		maxAge := b.MaxAge
		if !b.MaxAgeSet && maxAge <= 0 {
			maxAge = DefaultCacheMaxAge
		}
		if maxAge < 0 {
			return rep, fmt.Errorf("dirgc: cache %s max age must be >= 0, got %s", b.Name, maxAge)
		}
		maxBytes := b.MaxBytes
		if !b.MaxBytesSet && maxBytes <= 0 {
			maxBytes = DefaultCacheMaxBytes
		}
		if maxBytes < 0 {
			return rep, fmt.Errorf("dirgc: cache %s max bytes must be >= 0, got %d", b.Name, maxBytes)
		}

		info, err := os.Lstat(b.Dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("stat %s: %v", b.Dir, err))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}

		entries, err := os.ReadDir(b.Dir)
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("reading %s: %v", b.Dir, err))
			continue
		}

		pinnedTargets := collectPinnedCacheTargets(b.Dir, entries)

		var cutoff time.Time
		if maxAge > 0 {
			cutoff = now.Add(-maxAge)
		}

		var kept []cacheCandidate
		for _, ent := range entries {
			name := ent.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			fullPath := filepath.Join(b.Dir, name)
			if strings.HasPrefix(name, "current-") {
				rep.Skipped = append(rep.Skipped, Entry{
					Kind:   "cache",
					Name:   b.Name + "/" + name,
					Path:   fullPath,
					Reason: "current-pin",
				})
				continue
			}
			if pinnedTargets[filepath.Clean(fullPath)] {
				rep.Skipped = append(rep.Skipped, Entry{
					Kind:   "cache",
					Name:   b.Name + "/" + name,
					Path:   fullPath,
					Reason: "pinned-by-current",
				})
				continue
			}
			if opts.HasLiveProcess != nil && opts.HasLiveProcess(fullPath) {
				rep.Skipped = append(rep.Skipped, Entry{
					Kind:   "cache",
					Name:   b.Name + "/" + name,
					Path:   fullPath,
					Reason: "live-process",
				})
				continue
			}

			fi, err := os.Lstat(fullPath)
			if err != nil {
				continue
			}
			modTime := fi.ModTime().UTC()
			var size int64
			if fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() {
				size = dirBytes(fullPath)
			} else {
				size = fi.Size()
			}

			c := cacheCandidate{
				budgetName: b.Name,
				name:       name,
				path:       fullPath,
				modTime:    modTime,
				bytes:      size,
			}
			if !cutoff.IsZero() && !modTime.After(cutoff) {
				toPrune = append(toPrune, markedCacheCandidate{cacheCandidate: c, reason: "expired-age"})
				continue
			}
			kept = append(kept, c)
		}

		// Enforce per-cache-dir byte cap, evicting oldest entries first.
		var keptBytes int64
		for _, c := range kept {
			keptBytes += c.bytes
		}
		if maxBytes > 0 && keptBytes > maxBytes {
			sort.Slice(kept, func(i, j int) bool {
				if !kept[i].modTime.Equal(kept[j].modTime) {
					return kept[i].modTime.Before(kept[j].modTime)
				}
				return kept[i].path < kept[j].path
			})
			evictIdx := 0
			for evictIdx < len(kept) && keptBytes > maxBytes {
				c := kept[evictIdx]
				keptBytes -= c.bytes
				toPrune = append(toPrune, markedCacheCandidate{cacheCandidate: c, reason: "exceeds-byte-cap"})
				evictIdx++
			}
			kept = kept[evictIdx:]
		}

		rep.KeptCount += len(kept)
		rep.KeptBytes += keptBytes
	}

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
			if err := removePath(c.path); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("removing cache entry %s: %v", c.path, err))
				continue
			}
		}
		pruned++
		rep.FreedBytes += c.bytes
		rep.Pruned = append(rep.Pruned, Entry{
			Kind:    "cache",
			Name:    c.budgetName + "/" + c.name,
			Path:    c.path,
			Reason:  c.reason,
			Bytes:   c.bytes,
			ModTime: c.modTime,
		})
	}

	return rep, nil
}

func collectPinnedCacheTargets(dir string, entries []os.DirEntry) map[string]bool {
	pinned := make(map[string]bool)
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, "current-") || ent.Type()&os.ModeSymlink == 0 {
			continue
		}
		linkPath := filepath.Join(dir, name)
		target, err := os.Readlink(linkPath)
		if err != nil || strings.TrimSpace(target) == "" {
			continue
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		pinned[filepath.Clean(target)] = true
	}
	return pinned
}

// ShardSweepOptions configures one bounded GC sweep over stale sibling-cache
// and go-shards temporary directories.
type ShardSweepOptions struct {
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

// ShardSweepReport summarizes one stale shard/sibling-cache directory sweep.
type ShardSweepReport struct {
	Pruned        []Entry  `json:"pruned,omitempty"`
	Skipped       []Entry  `json:"skipped,omitempty"`
	KeptCount     int      `json:"kept_count"`
	KeptBytes     int64    `json:"kept_bytes"`
	DeferredCount int      `json:"deferred_count,omitempty"`
	FreedBytes    int64    `json:"freed_bytes"`
	Errors        []string `json:"errors,omitempty"`
}

// IsStaleShardDirName reports whether a directory basename matches a temporary
// sibling-cache or go-shards directory that is eligible for stale GC.
// Persistent warm slot pool directories (go-shards-slots) are excluded.
func IsStaleShardDirName(name string) bool {
	if name == "go-shards-slots" {
		return false
	}
	return name == "sibling-cache" ||
		strings.HasPrefix(name, "sibling-cache-") ||
		name == "go-shards" ||
		strings.HasPrefix(name, "go-shards-") ||
		strings.HasPrefix(name, ".go-shards-bin-") ||
		strings.HasPrefix(name, ".go-bin-cache-") ||
		strings.HasPrefix(name, ".go-link-cache-")
}

// DefaultShardScanRoots returns the deduplicated set of standard roots where
// stale sibling-cache and go-shards temporary directories accumulate:
// <repoRoot>/.tillr/tmp, $YOLO_DURABLE_DIR, and $TILLR_EPHEMERAL_DIR.
func DefaultShardScanRoots(repoRoot string) []string {
	var raw []string
	if strings.TrimSpace(repoRoot) != "" {
		raw = append(raw, filepath.Join(repoRoot, ".tillr", "tmp"))
	}
	if d := strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR")); d != "" {
		raw = append(raw, d)
	}
	if d := strings.TrimSpace(os.Getenv("TILLR_EPHEMERAL_DIR")); d != "" {
		raw = append(raw, d)
	}
	return dedupeCleanDirs(raw)
}

func dedupeCleanDirs(dirs []string) []string {
	seen := make(map[string]bool, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		s := strings.TrimSpace(d)
		if s == "" {
			continue
		}
		if abs, err := filepath.Abs(s); err == nil {
			s = abs
		}
		clean := filepath.Clean(s)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

type shardCandidate struct {
	name    string
	path    string
	modTime time.Time
	bytes   int64
}

// SweepStaleShardDirs prunes stale sibling-cache and go-shards temporary
// directories across the configured scan roots under bounded age and total byte
// caps while protecting symlinks, persistent go-shards-slots pools, and
// directories with live child processes.
func SweepStaleShardDirs(ctx context.Context, opts ShardSweepOptions) (ShardSweepReport, error) {
	var rep ShardSweepReport
	roots := dedupeCleanDirs(opts.Roots)
	if len(roots) == 0 {
		return rep, nil
	}

	maxAge := opts.MaxAge
	if !opts.MaxAgeSet && maxAge <= 0 {
		maxAge = DefaultShardDirMaxAge
	}
	if maxAge < 0 {
		return rep, fmt.Errorf("dirgc: shard max age must be >= 0, got %s", maxAge)
	}

	maxBytes := opts.MaxBytes
	if !opts.MaxBytesSet && maxBytes <= 0 {
		maxBytes = DefaultShardDirMaxBytes
	}
	if maxBytes < 0 {
		return rep, fmt.Errorf("dirgc: shard max bytes must be >= 0, got %d", maxBytes)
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

	type markedShardCandidate struct {
		shardCandidate
		reason string
	}
	var toPrune []markedShardCandidate
	var kept []shardCandidate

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

		for _, ent := range entries {
			name := ent.Name()
			if !IsStaleShardDirName(name) {
				continue
			}
			fullPath := filepath.Join(root, name)
			if ent.Type()&os.ModeSymlink != 0 {
				rep.Skipped = append(rep.Skipped, Entry{
					Kind:   "shard-dir",
					Name:   name,
					Path:   fullPath,
					Reason: "symlink",
				})
				continue
			}
			if !ent.IsDir() {
				continue
			}
			if opts.HasLiveProcess != nil && opts.HasLiveProcess(fullPath) {
				rep.Skipped = append(rep.Skipped, Entry{
					Kind:   "shard-dir",
					Name:   name,
					Path:   fullPath,
					Reason: "live-process",
				})
				continue
			}
			var modTime time.Time
			if fi, err := ent.Info(); err == nil {
				modTime = fi.ModTime().UTC()
			}
			c := shardCandidate{
				name:    name,
				path:    fullPath,
				modTime: modTime,
				bytes:   dirBytes(fullPath),
			}
			if !cutoff.IsZero() && !modTime.After(cutoff) {
				toPrune = append(toPrune, markedShardCandidate{shardCandidate: c, reason: "expired-age"})
				continue
			}
			kept = append(kept, c)
		}
	}

	var totalKeptBytes int64
	for _, c := range kept {
		totalKeptBytes += c.bytes
	}
	if maxBytes > 0 && totalKeptBytes > maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].modTime.Equal(kept[j].modTime) {
				return kept[i].modTime.Before(kept[j].modTime)
			}
			return kept[i].path < kept[j].path
		})
		evictIdx := 0
		for evictIdx < len(kept) && totalKeptBytes > maxBytes {
			c := kept[evictIdx]
			totalKeptBytes -= c.bytes
			toPrune = append(toPrune, markedShardCandidate{shardCandidate: c, reason: "exceeds-byte-cap"})
			evictIdx++
		}
		kept = kept[evictIdx:]
	}

	rep.KeptCount = len(kept)
	rep.KeptBytes = totalKeptBytes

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
				rep.Errors = append(rep.Errors, fmt.Sprintf("removing shard dir %s: %v", c.path, err))
				continue
			}
		}
		pruned++
		rep.FreedBytes += c.bytes
		rep.Pruned = append(rep.Pruned, Entry{
			Kind:    "shard-dir",
			Name:    c.name,
			Path:    c.path,
			Reason:  c.reason,
			Bytes:   c.bytes,
			ModTime: c.modTime,
		})
	}

	return rep, nil
}
