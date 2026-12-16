package storage

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultCacheMaxAge is how long a rebuildable gate cache file may go unmodified before
	// pruning removes it.
	DefaultCacheMaxAge = 7 * 24 * time.Hour
	// DefaultCacheMaxEntries caps the rebuildable files kept per gate cache root.
	DefaultCacheMaxEntries = 20000
	// DefaultPruneInterval is the minimum time between automatic prunes of one cache root.
	DefaultPruneInterval = time.Hour

	pruneStampName = "prune.stamp"
)

// PruneOptions bounds the retained gate cache files.
type PruneOptions struct {
	MaxAge     time.Duration // files older than this are removed; zero means DefaultCacheMaxAge
	MaxEntries int           // newest files kept across all pruned areas; zero means DefaultCacheMaxEntries
	Now        time.Time     // zero means time.Now()
}

// pruneAreas are the rebuildable subdirectories of a gate cache root.
var pruneAreas = []string{"results", "evidence", "test-verdicts"}

// protectedPath reports whether rel (slash-separated, relative to the cache root) must
// never be pruned: locks, heavy-gate state, green markers, tombstones, and pending
// contradiction outbox records that tillr-drain has not yet read and removed.
func protectedPath(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if part == "locks" {
			return true
		}
	}
	base := rel[strings.LastIndex(rel, "/")+1:]
	switch {
	case base == "heavy.running", base == "heavy.cleanup-pending", base == "heavy.json",
		base == pruneStampName,
		strings.HasSuffix(base, ".lock"),
		strings.HasPrefix(base, "green-") && strings.HasSuffix(base, ".json"),
		strings.Contains(base, ".forget."),
		strings.HasSuffix(base, ".contradiction.json"):
		return true
	}
	return false
}

type pruneEntry struct {
	path string
	mod  time.Time
	dir  bool
}

// PruneGateCache removes stale rebuildable files under the gate cache root: files in
// results/, evidence/ and test-verdicts/ and go-build-warm-* markers. It drops entries
// older than MaxAge, then the oldest beyond MaxEntries. Locks, heavy.* state, green-*.json
// and tombstones are never touched. It returns how many entries were removed.
func PruneGateCache(root string, opts PruneOptions) (int, error) {
	if opts.MaxAge <= 0 {
		opts.MaxAge = DefaultCacheMaxAge
	}
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = DefaultCacheMaxEntries
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	var entries []pruneEntry
	for _, area := range pruneAreas {
		base := filepath.Join(root, area)
		_ = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if protectedPath(rel) {
					return filepath.SkipDir
				}
				return nil
			}
			if protectedPath(rel) || !d.Type().IsRegular() {
				return nil
			}
			if info, ierr := d.Info(); ierr == nil {
				entries = append(entries, pruneEntry{path: p, mod: info.ModTime()})
			}
			return nil
		})
	}
	if top, err := os.ReadDir(root); err == nil {
		for _, d := range top {
			if !strings.HasPrefix(d.Name(), "go-build-warm-") || protectedPath(d.Name()) {
				continue
			}
			if info, ierr := d.Info(); ierr == nil {
				entries = append(entries, pruneEntry{path: filepath.Join(root, d.Name()), mod: info.ModTime(), dir: d.IsDir()})
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mod.After(entries[j].mod) })
	removed := 0
	var firstErr error
	for i, e := range entries {
		if i < opts.MaxEntries && now.Sub(e.mod) <= opts.MaxAge {
			continue
		}
		var err error
		if e.dir {
			err = os.RemoveAll(e.path)
		} else {
			err = os.Remove(e.path)
		}
		if err == nil {
			removed++
		} else if !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return removed, firstErr
}

// MaybePruneGateCache runs PruneGateCache at most once per DefaultPruneInterval for root,
// tracked by a stamp file in root. It does nothing when root does not exist. Errors are
// returned for logging but never matter to callers: a cache is rebuildable.
func MaybePruneGateCache(root string) (int, error) {
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return 0, nil
	}
	stamp := filepath.Join(root, pruneStampName)
	if info, err := os.Stat(stamp); err == nil && time.Since(info.ModTime()) < DefaultPruneInterval {
		return 0, nil
	}
	now := time.Now()
	if err := os.WriteFile(stamp, nil, 0o644); err != nil {
		return 0, err
	}
	_ = os.Chtimes(stamp, now, now)
	return PruneGateCache(root, PruneOptions{Now: now})
}
