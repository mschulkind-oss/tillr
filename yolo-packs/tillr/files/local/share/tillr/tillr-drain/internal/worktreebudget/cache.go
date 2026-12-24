package worktreebudget

import (
	"encoding/binary"
	"errors"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultCacheTTL bounds how long a cached MeasureLaneRoot snapshot may be
// reused when the shallow lane-root directory fingerprint has not changed.
const DefaultCacheTTL = 30 * time.Second

const maxCacheEntries = 64

type cachedMeasurement struct {
	fingerprint    uint64
	measuredAt     time.Time
	snap           Snapshot
	worktreeCounts map[string]int
}

// Cache caches MeasureLaneRoot walks per lane root, bounded by a TTL and
// invalidated immediately whenever the shallow directory listing or entry
// timestamps under laneRoot change, or when Invalidate is called after a
// reclaim. Callers' inUse maps are re-projected on every hit without walking.
type Cache struct {
	ttl   time.Duration
	now   func() time.Time
	mu    sync.Mutex
	items map[string]cachedMeasurement
	walks atomic.Int64
}

// NewCache returns a Cache with the given TTL. A non-positive TTL disables caching.
func NewCache(ttl time.Duration) *Cache {
	return &Cache{
		ttl:   ttl,
		now:   time.Now,
		items: map[string]cachedMeasurement{},
	}
}

var defaultCache = NewCache(DefaultCacheTTL)

// MeasureLaneRootCached measures laneRoot using the package default Cache.
func MeasureLaneRootCached(laneRoot string, inUse map[string]bool, preservePaths ...string) (Snapshot, error) {
	return defaultCache.Measure(laneRoot, inUse, preservePaths...)
}

// MeasureLaneRootCachedAt measures laneRoot using the package default Cache
// with an explicit current timestamp.
func MeasureLaneRootCachedAt(now time.Time, laneRoot string, inUse map[string]bool, preservePaths ...string) (Snapshot, error) {
	return defaultCache.MeasureAt(now, laneRoot, inUse, preservePaths...)
}

// MeasureIndexedLaneRootCachedAt measures an active indexed lane set without
// enumerating laneRoot. The index changes the work bound; the count remains
// observable through DefaultCacheWalks for existing telemetry and tests.
func MeasureIndexedLaneRootCachedAt(now time.Time, laneRoot string, laneIDs []string, inUse map[string]bool, preservePaths ...string) (Snapshot, error) {
	key := filepath.Clean(laneRoot)
	fp, fpOK := indexedLaneFingerprint(key, laneIDs, preservePaths)
	if fpOK {
		defaultCache.mu.Lock()
		entry, ok := defaultCache.items[key]
		defaultCache.mu.Unlock()
		if ok && entry.fingerprint == fp && !now.Before(entry.measuredAt) && now.Sub(entry.measuredAt) < defaultCache.ttl {
			return projectInUse(entry.snap, entry.worktreeCounts, inUse), nil
		}
	}
	defaultCache.walks.Add(1)
	snap, counts, err := measureLaneRootWithCounts(laneRoot, laneIDs, inUse, preservePaths)
	if err != nil {
		return snap, err
	}
	if fpOK {
		defaultCache.mu.Lock()
		if defaultCache.items == nil {
			defaultCache.items = map[string]cachedMeasurement{}
		}
		defaultCache.items[key] = cachedMeasurement{fingerprint: fp, measuredAt: now, snap: projectInUse(snap, counts, nil), worktreeCounts: counts}
		defaultCache.mu.Unlock()
	}
	return snap, nil
}

// InvalidateLaneRoot drops any cached measurement for laneRoot (or all roots
// when laneRoot is empty) from the package default Cache.
func InvalidateLaneRoot(laneRoot string) {
	defaultCache.Invalidate(laneRoot)
}

// DefaultCacheWalks returns the number of full MeasureLaneRoot walks performed
// by the package default Cache (intended for tests and telemetry).
func DefaultCacheWalks() int64 {
	return defaultCache.Walks()
}

// Walks returns the number of full filepath.WalkDir measurements performed by c.
func (c *Cache) Walks() int64 {
	if c == nil {
		return 0
	}
	return c.walks.Load()
}

// Invalidate drops the cached measurement for laneRoot, or all entries when
// laneRoot is empty.
func (c *Cache) Invalidate(laneRoot string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if laneRoot == "" {
		clear(c.items)
		return
	}
	delete(c.items, filepath.Clean(laneRoot))
}

// Measure returns a cached or freshly walked Snapshot for laneRoot.
func (c *Cache) Measure(laneRoot string, inUse map[string]bool, preservePaths ...string) (Snapshot, error) {
	nowFn := time.Now
	if c != nil && c.now != nil {
		nowFn = c.now
	}
	return c.MeasureAt(nowFn(), laneRoot, inUse, preservePaths...)
}

// MeasureAt returns a cached or freshly walked Snapshot for laneRoot at now.
func (c *Cache) MeasureAt(now time.Time, laneRoot string, inUse map[string]bool, preservePaths ...string) (Snapshot, error) {
	if c == nil || c.ttl <= 0 || laneRoot == "" {
		if c != nil {
			c.walks.Add(1)
		}
		return MeasureLaneRoot(laneRoot, inUse, preservePaths...)
	}
	if now.IsZero() {
		if c.now != nil {
			now = c.now()
		} else {
			now = time.Now()
		}
	}
	key := filepath.Clean(laneRoot)
	fp, fpOK := laneRootFingerprint(key, preservePaths)
	if fpOK {
		c.mu.Lock()
		entry, ok := c.items[key]
		c.mu.Unlock()
		if ok && entry.fingerprint == fp && !now.Before(entry.measuredAt) && now.Sub(entry.measuredAt) < c.ttl {
			return projectInUse(entry.snap, entry.worktreeCounts, inUse), nil
		}
	}

	c.walks.Add(1)
	snap, counts, err := measureLaneRootWithCounts(laneRoot, nil, inUse, preservePaths)
	if err != nil {
		return snap, err
	}
	if fpOK {
		// Store an unmutated copy so subsequent caller mutations cannot alias cache state.
		stored := projectInUse(snap, counts, nil)
		c.mu.Lock()
		if c.items == nil {
			c.items = map[string]cachedMeasurement{}
		}
		if len(c.items) >= maxCacheEntries {
			for k, v := range c.items {
				if now.Sub(v.measuredAt) >= c.ttl || now.Before(v.measuredAt) {
					delete(c.items, k)
				}
			}
			if len(c.items) >= maxCacheEntries {
				clear(c.items)
			}
		}
		c.items[key] = cachedMeasurement{
			fingerprint:    fp,
			measuredAt:     now,
			snap:           stored,
			worktreeCounts: counts,
		}
		c.mu.Unlock()
	}
	return snap, nil
}

// projectInUse deep-clones snap's mutable map/slices and recomputes InUse/Idle
// flags and counts from inUse.
func projectInUse(base Snapshot, worktreeCounts map[string]int, inUse map[string]bool) Snapshot {
	out := base
	out.InUse = 0
	out.Idle = 0
	out.Items = make(map[string]ItemUsage, len(base.Items))
	for laneID, usage := range base.Items {
		u := usage
		u.InUse = inUse[laneID]
		if len(usage.ScratchDirs) > 0 {
			u.ScratchDirs = make([]DirBytes, len(usage.ScratchDirs))
			for i, sd := range usage.ScratchDirs {
				sd.InUse = u.InUse
				u.ScratchDirs[i] = sd
			}
		}
		out.Items[laneID] = u
		if wtCount := worktreeCounts[laneID]; wtCount > 0 {
			if u.InUse {
				out.InUse += wtCount
			} else {
				out.Idle += wtCount
			}
		}
	}
	if len(base.LargestWorktrees) > 0 {
		out.LargestWorktrees = make([]DirBytes, len(base.LargestWorktrees))
		for i, d := range base.LargestWorktrees {
			d.InUse = inUse[d.ItemID]
			out.LargestWorktrees[i] = d
		}
	}
	if len(base.LargestScratch) > 0 {
		out.LargestScratch = make([]DirBytes, len(base.LargestScratch))
		for i, d := range base.LargestScratch {
			d.InUse = inUse[d.ItemID]
			out.LargestScratch[i] = d
		}
	}
	return out
}

func indexedLaneFingerprint(laneRoot string, laneIDs, preservePaths []string) (uint64, bool) {
	h := fnv.New64a()
	var buf [8]byte
	writeInt64 := func(v int64) {
		binary.LittleEndian.PutUint64(buf[:], uint64(v))
		_, _ = h.Write(buf[:])
	}
	writeStr := func(s string) {
		writeInt64(int64(len(s)))
		_, _ = h.Write([]byte(s))
	}
	writeDir := func(path string) bool {
		entries, err := os.ReadDir(path)
		if err != nil {
			if os.IsNotExist(err) {
				writeInt64(-1)
				return true
			}
			return false
		}
		writeInt64(int64(len(entries)))
		for _, entry := range entries {
			writeStr(entry.Name())
			if info, err := entry.Info(); err == nil {
				writeInt64(info.ModTime().UnixNano())
				writeInt64(info.Size())
			}
		}
		return true
	}
	writeStr(laneRoot)
	ids := append([]string(nil), laneIDs...)
	sort.Strings(ids)
	writeInt64(int64(len(ids)))
	for _, laneID := range ids {
		laneDir := filepath.Join(laneRoot, laneID)
		writeStr(laneID)
		info, err := os.Stat(laneDir)
		if errors.Is(err, os.ErrNotExist) {
			writeInt64(-1)
			continue
		}
		if err != nil {
			return 0, false
		}
		writeInt64(info.ModTime().UnixNano())
		if st, err := os.Stat(filepath.Join(laneDir, "worktree")); err == nil {
			writeStr("worktree")
			writeInt64(st.ModTime().UnixNano())
		} else if !os.IsNotExist(err) {
			return 0, false
		} else {
			writeStr("worktree-missing")
		}
		for _, sub := range []string{"scratch", "durable", "nodes"} {
			writeStr(sub)
			if !writeDir(filepath.Join(laneDir, sub)) {
				return 0, false
			}
		}
	}
	writeInt64(int64(len(preservePaths)))
	for _, path := range preservePaths {
		writeStr(path)
	}
	return h.Sum64(), true
}

// laneRootFingerprint computes a shallow directory fingerprint of laneRoot
// without descending into worktree file trees. It hashes top-level lane dirs,
// their worktree/scratch/durable/nodes entry names and timestamps, and
// preservePaths.
func laneRootFingerprint(laneRoot string, preservePaths []string) (uint64, bool) {
	h := fnv.New64a()
	var buf [8]byte
	writeInt64 := func(v int64) {
		binary.LittleEndian.PutUint64(buf[:], uint64(v))
		_, _ = h.Write(buf[:])
	}
	writeStr := func(s string) {
		writeInt64(int64(len(s)))
		_, _ = h.Write([]byte(s))
	}

	writeStr(laneRoot)
	writeInt64(int64(len(preservePaths)))
	for _, p := range preservePaths {
		writeStr(p)
	}

	entries, err := os.ReadDir(laneRoot)
	if os.IsNotExist(err) {
		writeStr("missing")
		return h.Sum64(), true
	}
	if err != nil {
		return 0, false
	}
	writeStr("present")

	hashShallowSub := func(subPath string) {
		subEntries, err := os.ReadDir(subPath)
		if err != nil {
			writeInt64(-1)
			return
		}
		writeInt64(int64(len(subEntries)))
		for _, se := range subEntries {
			writeStr(se.Name())
			if se.IsDir() {
				writeInt64(1)
			} else {
				writeInt64(0)
			}
			if fi, err := se.Info(); err == nil {
				writeInt64(fi.ModTime().UnixNano())
				writeInt64(fi.Size())
			}
		}
	}

	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == ".pool-lanes" || entry.Name() == ".removing" {
			continue
		}
		name := entry.Name()
		writeStr(name)
		if info, err := entry.Info(); err == nil {
			writeInt64(info.ModTime().UnixNano())
		}
		if strings.HasPrefix(name, ".") {
			continue
		}
		laneDir := filepath.Join(laneRoot, name)
		if st, err := os.Stat(filepath.Join(laneDir, "worktree")); err == nil && st.IsDir() {
			writeInt64(1)
			writeInt64(st.ModTime().UnixNano())
		} else {
			writeInt64(0)
		}
		hashShallowSub(filepath.Join(laneDir, "scratch"))
		hashShallowSub(filepath.Join(laneDir, "durable"))

		if strings.HasPrefix(name, "item-") {
			if laneEntries, err := os.ReadDir(laneDir); err == nil {
				for _, le := range laneEntries {
					if le.IsDir() || !strings.HasSuffix(le.Name(), ".log") {
						continue
					}
					writeStr(le.Name())
					if fi, err := le.Info(); err == nil {
						writeInt64(fi.ModTime().UnixNano())
						writeInt64(fi.Size())
					}
				}
			}
		}

		if nodeEntries, err := os.ReadDir(filepath.Join(laneDir, "nodes")); err == nil {
			writeInt64(int64(len(nodeEntries)))
			for _, ne := range nodeEntries {
				if !ne.IsDir() || strings.HasPrefix(ne.Name(), ".") {
					continue
				}
				writeStr(ne.Name())
				if fi, err := ne.Info(); err == nil {
					writeInt64(fi.ModTime().UnixNano())
				}
				nodeDir := filepath.Join(laneDir, "nodes", ne.Name())
				if st, err := os.Stat(filepath.Join(nodeDir, "worktree")); err == nil && st.IsDir() {
					writeInt64(1)
					writeInt64(st.ModTime().UnixNano())
				} else {
					writeInt64(0)
				}
				hashShallowSub(filepath.Join(nodeDir, "scratch"))
				hashShallowSub(filepath.Join(nodeDir, "durable"))
			}
		} else {
			writeInt64(-1)
		}
	}
	return h.Sum64(), true
}
