package obstacles

import (
	"maps"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr/store"
)

const maxObstacleCacheStores = 64

var obstacleReadKinds = []string{
	HeldKind,
	ClearedKind,
	"item.update",
	"run.allocate",
	"drain.started",
}

type obstacleFrontier struct {
	seq      int64
	ts       int64
	kind     string
	objectID string
}

// obstacleCacheEntry is the folded obstacle projection at the newest relevant frontier.
// WAL and data-version changes do not invalidate it; replacing the DB file does.
type obstacleCacheEntry struct {
	mu       sync.Mutex
	valid    bool
	file     os.FileInfo
	frontier obstacleFrontier
	active   map[string]Hold
	released map[string]string
}

type obstacleReadCache struct {
	mu           sync.Mutex
	entries      map[string]*obstacleCacheEntry
	hits         atomic.Int64
	incremental  atomic.Int64
	fullRebuilds atomic.Int64
}

var defaultObstacleCache = &obstacleReadCache{entries: map[string]*obstacleCacheEntry{}}

func (c *obstacleReadCache) reset() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
	c.hits.Store(0)
	c.incremental.Store(0)
	c.fullRebuilds.Store(0)
}

func (c *obstacleReadCache) entryFor(storePath string) *obstacleCacheEntry {
	if abs, err := filepath.Abs(storePath); err == nil {
		storePath = abs
	}
	key := filepath.Clean(storePath)
	if resolved, err := filepath.EvalSymlinks(key); err == nil {
		key = resolved
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[key]; e != nil {
		return e
	}
	if len(c.entries) >= maxObstacleCacheStores {
		clear(c.entries)
	}
	e := &obstacleCacheEntry{}
	c.entries[key] = e
	return e
}

type readObstacleReadOnlyProbeKey struct{}
type readObstaclesOnceKey struct{}

func obstacleReadOnly(r *store.Reader) bool {
	calls := 0
	for range 2 {
		_, _ = r.ReadOnce(readObstacleReadOnlyProbeKey{}, func() (any, error) {
			calls++
			return true, nil
		})
	}
	return calls == 1
}

func readObstacleFrontier(r *store.Reader) (obstacleFrontier, error) {
	var seq int64
	for _, kind := range obstacleReadKinds {
		var kindSeq int64
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ?`, kind).Scan(&kindSeq); err != nil {
			return obstacleFrontier{}, err
		}
		seq = max(seq, kindSeq)
	}
	if seq <= 0 {
		return obstacleFrontier{}, nil
	}
	var f obstacleFrontier
	if err := r.QueryRow(`SELECT seq, ts, kind, COALESCE(object_id, '') FROM events WHERE seq = ?`, seq).
		Scan(&f.seq, &f.ts, &f.kind, &f.objectID); err != nil {
		return obstacleFrontier{}, err
	}
	return f, nil
}

func obstacleAnchor(r *store.Reader, seq int64) (int64, string, bool) {
	if seq <= 0 {
		return 0, "", true
	}
	var ts int64
	var kind string
	if err := r.QueryRow(`SELECT ts, kind FROM events WHERE seq = ?`, seq).Scan(&ts, &kind); err != nil {
		return 0, "", false
	}
	return ts, kind, true
}

func sameObstacleAnchor(r *store.Reader, seq, ts int64, kind string) bool {
	gotTS, gotKind, ok := obstacleAnchor(r, seq)
	return ok && gotTS == ts && gotKind == kind
}

func cloneObstacleState(active map[string]Hold, released map[string]string) (map[string]Hold, map[string]string) {
	return maps.Clone(active), maps.Clone(released)
}

func readUncachedObstacles(r *store.Reader) (map[string]Hold, map[string]string, error) {
	events, err := r.EventsOfKind(0, obstacleReadKinds...)
	if err != nil {
		return nil, nil, err
	}
	return foldObstacleEvents(r, events)
}

// readCached keeps repeated GC snapshots bounded to new obstacle-relevant events.
// Write transactions bypass it so their uncommitted state can never enter the cache.
func readCached(r *store.Reader) (map[string]Hold, map[string]string, error) {
	if r == nil || !obstacleReadOnly(r) {
		return readUncachedObstacles(r)
	}
	v, err := r.ReadOnce(readObstaclesOnceKey{}, func() (any, error) {
		active, released, err := readCrossTxCached(r)
		if err != nil {
			return nil, err
		}
		return obstacleReadValue{active: active, released: released}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	value := v.(obstacleReadValue)
	active, released := cloneObstacleState(value.active, value.released)
	return active, released, nil
}

type obstacleReadValue struct {
	active   map[string]Hold
	released map[string]string
}

func readCrossTxCached(r *store.Reader) (map[string]Hold, map[string]string, error) {
	path := r.StorePath()
	if path == "" {
		return readUncachedObstacles(r)
	}
	file, err := os.Stat(path)
	if err != nil {
		return readUncachedObstacles(r)
	}
	frontier, err := readObstacleFrontier(r)
	if err != nil {
		return nil, nil, err
	}
	entry := defaultObstacleCache.entryFor(path)

	entry.mu.Lock()
	valid := entry.valid
	cachedFile := entry.file
	cachedFrontier := entry.frontier
	cachedActive, cachedReleased := entry.active, entry.released
	entry.mu.Unlock()

	if valid && cachedFile != nil && os.SameFile(cachedFile, file) && cachedFrontier == frontier {
		active, released := cloneObstacleState(cachedActive, cachedReleased)
		defaultObstacleCache.hits.Add(1)
		return active, released, nil
	}
	if valid && cachedFile != nil && os.SameFile(cachedFile, file) && frontier.seq > cachedFrontier.seq {
		delta, err := r.EventsOfKind(cachedFrontier.seq, obstacleReadKinds...)
		if err != nil {
			return nil, nil, err
		}
		active, released := cloneObstacleState(cachedActive, cachedReleased)
		active, released, err = foldObstacleEventsInto(r, active, released, delta)
		if err != nil {
			return nil, nil, err
		}
		entry.mu.Lock()
		entry.valid = true
		entry.file = file
		entry.frontier = frontier
		entry.active = active
		entry.released = released
		entry.mu.Unlock()
		defaultObstacleCache.incremental.Add(1)
		return active, released, nil
	}

	active, released, err := readUncachedObstacles(r)
	if err != nil {
		return nil, nil, err
	}
	entry.mu.Lock()
	entry.valid = true
	entry.file = file
	entry.frontier = frontier
	entry.active = active
	entry.released = released
	entry.mu.Unlock()
	defaultObstacleCache.fullRebuilds.Add(1)
	return active, released, nil
}
