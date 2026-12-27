package worktreebudget

import (
	"encoding/binary"
	"errors"
	"hash/fnv"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultCacheTTL bounds how long a cached MeasureLaneRoot snapshot may be
// reused when the shallow lane-root directory fingerprint has not changed.
const DefaultCacheTTL = 30 * time.Second

// KeptMeasurementTTL bounds reuse after a collection pass could not get below budget.
const KeptMeasurementTTL = 5 * time.Minute

const maxCacheEntries = 64

type cachedMeasurement struct {
	fingerprint    uint64
	measuredAt     time.Time
	snap           Snapshot
	worktreeCounts map[string]int
	fingerprintOK  bool
	kept           *keptMeasurement
}

type keptMeasurement struct {
	root                          string
	laneIDs, inUse, preservePaths []string
	budget                        int64
	finishedAt                    time.Time
}

// Cache reuses lane-root measurements until the TTL or shallow fingerprint changes.
// A collection pass that stays over budget can keep its measurement longer,
// keyed by custody and collection inputs rather than filesystem timestamps.
type Cache struct {
	ttl   time.Duration
	now   func() time.Time
	mu    sync.Mutex
	items map[string]*cachedMeasurement
	walks atomic.Int64
}

// NewCache returns a Cache with the given TTL. A non-positive TTL disables caching.
func NewCache(ttl time.Duration) *Cache {
	return &Cache{
		ttl:   ttl,
		now:   time.Now,
		items: map[string]*cachedMeasurement{},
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

// MeasureForCollection measures indexed lanes and the loop's run logs. Call keep
// only if the pass finishes over budget after trying its eligible candidates.
func MeasureForCollection(now func() time.Time, root, laneRoot string, laneIDs []string, inUse map[string]bool, budget int64, preservePaths ...string) (snap Snapshot, reusedKept bool, keep func(), err error) {
	return defaultCache.measureForCollection(now, root, laneRoot, laneIDs, inUse, budget, preservePaths)
}

func (c *Cache) measureForCollection(now func() time.Time, root, laneRoot string, laneIDs []string, inUse map[string]bool, budget int64, preservePaths []string) (Snapshot, bool, func(), error) {
	key := filepath.Clean(laneRoot)
	at := now()
	ids := append([]string{}, laneIDs...)
	sort.Strings(ids)
	busy := make([]string, 0, len(inUse))
	for id, used := range inUse {
		if used {
			busy = append(busy, id)
		}
	}
	sort.Strings(busy)

	c.mu.Lock()
	entry := c.items[key]
	var kept *keptMeasurement
	if entry != nil {
		kept = entry.kept
		if kept != nil && (!measurementValidAt(at, kept.finishedAt, KeptMeasurementTTL) ||
			kept.budget != budget || kept.root != root ||
			!slices.Equal(kept.laneIDs, ids) || !slices.Equal(kept.inUse, busy) ||
			!slices.Equal(kept.preservePaths, preservePaths)) {
			delete(c.items, key)
			entry, kept = nil, nil
		}
	}
	c.mu.Unlock()
	if kept != nil {
		snap := projectInUse(entry.snap, entry.worktreeCounts, inUse)
		return snap, true, nil, nil
	}

	fp, fpOK := indexedLaneFingerprint(key, ids, preservePaths)
	if entry != nil && fpOK && entry.fingerprintOK && entry.fingerprint == fp && measurementValidAt(at, entry.measuredAt, c.ttl) &&
		(budget <= 0 || entry.snap.TotalBytes <= budget) {
		snap := projectInUse(entry.snap, entry.worktreeCounts, inUse)
		snap.RunLogBytes = MeasureRunLogs(root)
		return snap, false, nil, nil
	}

	c.walks.Add(1)
	snap, counts, err := measureLaneRootWithCounts(laneRoot, ids, inUse, preservePaths)
	if err != nil {
		return snap, false, nil, err
	}
	snap.RunLogBytes = MeasureRunLogs(root)
	finishedAt := now()
	entry = &cachedMeasurement{
		fingerprint: fp, fingerprintOK: fpOK, measuredAt: at,
		snap: projectInUse(snap, counts, nil), worktreeCounts: counts,
	}
	c.mu.Lock()
	c.storeMeasurement(key, entry)
	c.mu.Unlock()
	if budget <= 0 || snap.TotalBytes <= budget {
		return snap, false, nil, nil
	}
	measurement := &keptMeasurement{
		root: root, laneIDs: ids, inUse: busy, preservePaths: slices.Clone(preservePaths),
		budget: budget, finishedAt: finishedAt,
	}
	return snap, false, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.items[key] == entry {
			entry.kept = measurement
		}
	}, nil
}

func measurementValidAt(now, measuredAt time.Time, ttl time.Duration) bool {
	return !now.Before(measuredAt) && now.Sub(measuredAt) < ttl
}

// storeMeasurement requires c.mu.
func (c *Cache) storeMeasurement(key string, entry *cachedMeasurement) {
	if c.items == nil {
		c.items = map[string]*cachedMeasurement{}
	}
	if len(c.items) >= maxCacheEntries {
		for k, v := range c.items {
			if v.kept != nil && measurementValidAt(entry.measuredAt, v.kept.finishedAt, KeptMeasurementTTL) {
				continue
			}
			if v.kept != nil || !measurementValidAt(entry.measuredAt, v.measuredAt, c.ttl) {
				delete(c.items, k)
			}
		}
		if len(c.items) >= maxCacheEntries {
			for k, v := range c.items {
				if v.kept == nil {
					delete(c.items, k)
				}
			}
		}
	}
	c.items[key] = entry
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
		if ok && entry.fingerprintOK && entry.fingerprint == fp && measurementValidAt(now, entry.measuredAt, c.ttl) {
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
		c.storeMeasurement(key, &cachedMeasurement{
			fingerprint: fp, fingerprintOK: true, measuredAt: now,
			snap: stored, worktreeCounts: counts,
		})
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
	writeInt64(int64(len(laneIDs)))
	for _, laneID := range laneIDs {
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
