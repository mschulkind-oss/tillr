package faults

import (
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr/store"
)

const maxFaultCacheStores = 64

type faultCacheEntry struct {
	mu           sync.Mutex
	valid        bool
	file         os.FileInfo
	frontier     faultFrontier
	heldFrontier int64
	byItem       map[string]map[string]Hold
	resolved     map[string]Hold
}

type faultReadCache struct {
	mu      sync.Mutex
	entries map[string]*faultCacheEntry

	hits         atomic.Int64
	incremental  atomic.Int64
	fullRebuilds atomic.Int64
}

var defaultFaultCache = &faultReadCache{
	entries: map[string]*faultCacheEntry{},
}

func (c *faultReadCache) entryFor(storePath string) *faultCacheEntry {
	key := filepath.Clean(storePath)
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok {
		return e
	}
	if len(c.entries) >= maxFaultCacheStores {
		clear(c.entries)
	}
	e := &faultCacheEntry{}
	c.entries[key] = e
	return e
}

func (c *faultReadCache) reset() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
	c.hits.Store(0)
	c.incremental.Store(0)
	c.fullRebuilds.Store(0)
}

type readOnlyProbeKey struct{}
type readFaultsOnceKey struct{}

// isReadOnlyReader returns true iff r is backed by a read-only ReadTx
// (where ReadOnce memoizes values) rather than a writable Tx.Reader().
func isReadOnlyReader(r *store.Reader) bool {
	calls := 0
	for range 2 {
		_, _ = r.ReadOnce(readOnlyProbeKey{}, func() (any, error) {
			calls++
			return true, nil
		})
	}
	return calls == 1
}

func readFaultEventAnchor(r *store.Reader, seq int64) (ts int64, kind string, ok bool) {
	if seq <= 0 {
		return 0, "", true
	}
	err := r.QueryRow(`SELECT ts, kind FROM events WHERE seq = ?`, seq).Scan(&ts, &kind)
	if err != nil {
		return 0, "", false
	}
	return ts, kind, true
}

func sameFaultEventAnchor(r *store.Reader, seq, wantTS int64, wantKind string) bool {
	if seq <= 0 {
		return true
	}
	ts, kind, ok := readFaultEventAnchor(r, seq)
	return ok && ts == wantTS && kind == wantKind
}

func cloneByItem(src map[string]map[string]Hold) map[string]map[string]Hold {
	out := make(map[string]map[string]Hold, len(src))
	for itemID, reasons := range src {
		if len(reasons) == 0 {
			continue
		}
		out[itemID] = maps.Clone(reasons)
	}
	return out
}

func readUncached(r *store.Reader) (map[string]Hold, error) {
	byItem := map[string]map[string]Hold{}
	if err := Fold(r, 0, byItem, nil); err != nil {
		return nil, err
	}
	return Resolve(byItem), nil
}

func readCached(r *store.Reader) (map[string]Hold, error) {
	if r == nil {
		return map[string]Hold{}, nil
	}
	if !isReadOnlyReader(r) {
		return readUncached(r)
	}
	v, err := r.ReadOnce(readFaultsOnceKey{}, func() (any, error) {
		return readCrossTxCached(r)
	})
	if err != nil {
		return nil, err
	}
	return maps.Clone(v.(map[string]Hold)), nil
}

func readCrossTxCached(r *store.Reader) (map[string]Hold, error) {
	storePath := r.StorePath()
	if storePath == "" {
		return readUncached(r)
	}
	file, err := os.Stat(storePath)
	if err != nil {
		return readUncached(r)
	}
	frontier, err := readFaultFrontier(r)
	if err != nil {
		return nil, err
	}
	entry := defaultFaultCache.entryFor(storePath)

	entry.mu.Lock()
	valid := entry.valid
	cachedFile := entry.file
	cachedFrontier := entry.frontier
	cachedHeldFrontier := entry.heldFrontier
	cachedByItem := entry.byItem
	cachedResolved := entry.resolved
	entry.mu.Unlock()

	if valid && cachedFile != nil && os.SameFile(cachedFile, file) && cachedFrontier == frontier {
		heldFrontier, err := readHeldItemFrontier(r, cachedResolved)
		if err == nil && heldFrontier == cachedHeldFrontier {
			defaultFaultCache.hits.Add(1)
			return maps.Clone(cachedResolved), nil
		}
	}

	if valid && cachedFile != nil && os.SameFile(cachedFile, file) && frontier.seq > cachedFrontier.seq {
		delta, err := r.EventsOfKind(cachedFrontier.seq, HeldKind, ClearedKind)
		if err != nil {
			return nil, err
		}
		dirtyEvents, err := readDirtyBoundaryChecks(r, cachedFrontier.seq)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if len(dirtyEvents) > 0 {
			delta = append(delta, dirtyEvents...)
			sort.Slice(delta, func(i, j int) bool { return delta[i].Seq < delta[j].Seq })
		}
		if len(delta) > 0 {
			nextByItem := cloneByItem(cachedByItem)
			if err := Fold(r, cachedFrontier.seq, nextByItem, delta); err != nil {
				return nil, err
			}
			resolved := Resolve(nextByItem)
			newHeldFrontier, err := readHeldItemFrontier(r, resolved)
			if err != nil {
				return nil, err
			}
			defaultFaultCache.incremental.Add(1)
			entry.mu.Lock()
			entry.valid = true
			entry.file = file
			entry.frontier = frontier
			entry.heldFrontier = newHeldFrontier
			entry.byItem = nextByItem
			entry.resolved = resolved
			entry.mu.Unlock()
			return maps.Clone(resolved), nil
		}
	}

	byItem := map[string]map[string]Hold{}
	if err := Fold(r, 0, byItem, nil); err != nil {
		return nil, err
	}
	resolved := Resolve(byItem)
	heldFrontier, err := readHeldItemFrontier(r, resolved)
	if err != nil {
		return nil, err
	}
	defaultFaultCache.fullRebuilds.Add(1)
	entry.mu.Lock()
	entry.valid = true
	entry.file = file
	entry.frontier = frontier
	entry.heldFrontier = heldFrontier
	entry.byItem = byItem
	entry.resolved = resolved
	entry.mu.Unlock()
	return maps.Clone(resolved), nil
}
