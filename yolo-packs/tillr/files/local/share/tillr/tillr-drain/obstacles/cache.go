package obstacles

import (
	"maps"
	"os"
	"path/filepath"
	"sync"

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

type obstacleFileStamp struct {
	dbExists  bool
	dbSize    int64
	dbModNS   int64
	walExists bool
	walSize   int64
	walModNS  int64
}

// obstacleCacheEntry is the folded obstacle projection at eventHead. It is replaced
// after a rewind or store replacement and extended only by an append-only event tail.
type obstacleCacheEntry struct {
	mu         sync.Mutex
	valid      bool
	eventHead  int64
	anchorTS   int64
	anchorKind string
	fileStamp  obstacleFileStamp
	active     map[string]Hold
	released   map[string]string
}

type obstacleReadCache struct {
	mu      sync.Mutex
	entries map[string]*obstacleCacheEntry
}

var defaultObstacleCache = &obstacleReadCache{entries: map[string]*obstacleCacheEntry{}}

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

func obstacleStoreStamp(path string) obstacleFileStamp {
	var st obstacleFileStamp
	if info, err := os.Stat(path); err == nil {
		st.dbExists = true
		st.dbSize = info.Size()
		st.dbModNS = info.ModTime().UnixNano()
	}
	if info, err := os.Stat(path + "-wal"); err == nil {
		st.walExists = true
		st.walSize = info.Size()
		st.walModNS = info.ModTime().UnixNano()
	}
	return st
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
	head, err := r.EventHeadSeq()
	if err != nil {
		return readUncachedObstacles(r)
	}
	stamp := obstacleStoreStamp(path)
	entry := defaultObstacleCache.entryFor(path)

	entry.mu.Lock()
	valid, cachedHead := entry.valid, entry.eventHead
	anchorTS, anchorKind, cachedStamp := entry.anchorTS, entry.anchorKind, entry.fileStamp
	cachedActive, cachedReleased := entry.active, entry.released
	entry.mu.Unlock()

	if valid && head == cachedHead && stamp == cachedStamp {
		active, released := cloneObstacleState(cachedActive, cachedReleased)
		return active, released, nil
	}
	if valid && head > cachedHead && sameObstacleAnchor(r, cachedHead, anchorTS, anchorKind) {
		delta, err := r.EventsOfKind(cachedHead, obstacleReadKinds...)
		if err != nil {
			return nil, nil, err
		}
		active, released := cloneObstacleState(cachedActive, cachedReleased)
		active, released, err = foldObstacleEventsInto(r, active, released, delta)
		if err != nil {
			return nil, nil, err
		}
		newTS, newKind, anchorOK := obstacleAnchor(r, head)
		entry.mu.Lock()
		if !entry.valid || head >= entry.eventHead {
			entry.valid = true
			entry.eventHead = head
			entry.fileStamp = stamp
			entry.active = active
			entry.released = released
			if anchorOK {
				entry.anchorTS, entry.anchorKind = newTS, newKind
			}
		}
		entry.mu.Unlock()
		return active, released, nil
	}

	active, released, err := readUncachedObstacles(r)
	if err != nil {
		return nil, nil, err
	}
	anchorTS, anchorKind, anchorOK := obstacleAnchor(r, head)
	entry.mu.Lock()
	entry.valid = true
	entry.eventHead = head
	entry.fileStamp = stamp
	entry.active = active
	entry.released = released
	if anchorOK {
		entry.anchorTS, entry.anchorKind = anchorTS, anchorKind
	}
	entry.mu.Unlock()
	return active, released, nil
}
