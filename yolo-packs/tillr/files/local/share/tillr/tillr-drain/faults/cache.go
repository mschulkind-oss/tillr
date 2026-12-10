package faults

import (
	"database/sql"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const maxFaultCacheStores = 64

type faultFileStamp struct {
	dbExists  bool
	dbSize    int64
	dbModNS   int64
	walExists bool
	walSize   int64
	walModNS  int64
}

type faultCacheEntry struct {
	mu          sync.Mutex
	valid       bool
	dataVersion int64
	eventHead   int64
	anchorSeq   int64
	anchorTS    int64
	anchorKind  string
	fileStamp   faultFileStamp
	byItem      map[string]map[string]Hold
	resolved    map[string]Hold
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

func statFaultStoreFiles(storePath string) faultFileStamp {
	var st faultFileStamp
	if info, err := os.Stat(storePath); err == nil {
		st.dbExists = true
		st.dbSize = info.Size()
		st.dbModNS = info.ModTime().UnixNano()
	}
	if info, err := os.Stat(storePath + "-wal"); err == nil {
		st.walExists = true
		st.walSize = info.Size()
		st.walModNS = info.ModTime().UnixNano()
	}
	return st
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
	dataVersion, dvErr := r.DataVersion()
	eventHead, ehErr := r.EventHeadSeq()
	if dvErr != nil || ehErr != nil {
		return readUncached(r)
	}
	fileStamp := statFaultStoreFiles(storePath)
	entry := defaultFaultCache.entryFor(storePath)

	entry.mu.Lock()
	valid := entry.valid
	cachedDV := entry.dataVersion
	cachedHead := entry.eventHead
	cachedAnchorSeq := entry.anchorSeq
	cachedAnchorTS := entry.anchorTS
	cachedAnchorKind := entry.anchorKind
	cachedStamp := entry.fileStamp
	cachedResolved := entry.resolved
	entry.mu.Unlock()

	if valid {
		// Fast path 1: store has not changed at all.
		if dataVersion == cachedDV && eventHead == cachedHead && fileStamp == cachedStamp {
			defaultFaultCache.hits.Add(1)
			return cachedResolved, nil
		}
		// Fast path 2: store advanced via appends; fold only fault/cleared/dirty-boundary delta events.
		if eventHead > cachedHead && sameFaultEventAnchor(r, cachedAnchorSeq, cachedAnchorTS, cachedAnchorKind) {
			delta, err := readFaultEventsSince(r, cachedHead)
			if err != nil {
				return nil, err
			}
			anchorTS, anchorKind, anchorOK := readFaultEventAnchor(r, eventHead)
			if len(delta) == 0 {
				defaultFaultCache.hits.Add(1)
				entry.mu.Lock()
				if entry.valid && eventHead >= entry.eventHead {
					entry.dataVersion = dataVersion
					entry.eventHead = eventHead
					entry.fileStamp = fileStamp
					if anchorOK {
						entry.anchorSeq = eventHead
						entry.anchorTS = anchorTS
						entry.anchorKind = anchorKind
					}
				}
				entry.mu.Unlock()
				return cachedResolved, nil
			}
			entry.mu.Lock()
			var nextByItem map[string]map[string]Hold
			canExtend := entry.valid && entry.eventHead == cachedHead
			if canExtend {
				nextByItem = cloneByItem(entry.byItem)
			}
			entry.mu.Unlock()
			if canExtend {
				if err := Fold(r, cachedHead, nextByItem, delta); err != nil {
					return nil, err
				}
				resolved := Resolve(nextByItem)
				defaultFaultCache.incremental.Add(1)
				entry.mu.Lock()
				if !entry.valid || eventHead >= entry.eventHead {
					entry.valid = true
					entry.dataVersion = dataVersion
					entry.eventHead = eventHead
					entry.fileStamp = fileStamp
					entry.byItem = nextByItem
					entry.resolved = resolved
					if anchorOK {
						entry.anchorSeq = eventHead
						entry.anchorTS = anchorTS
						entry.anchorKind = anchorKind
					}
				}
				entry.mu.Unlock()
				return resolved, nil
			}
		}
	}

	// Cold or reset path: full fold from seq 0.
	byItem := map[string]map[string]Hold{}
	if err := Fold(r, 0, byItem, nil); err != nil {
		return nil, err
	}
	resolved := Resolve(byItem)
	anchorTS, anchorKind, anchorOK := readFaultEventAnchor(r, eventHead)
	defaultFaultCache.fullRebuilds.Add(1)
	entry.mu.Lock()
	entry.valid = true
	entry.dataVersion = dataVersion
	entry.eventHead = eventHead
	entry.fileStamp = fileStamp
	entry.byItem = byItem
	entry.resolved = resolved
	if anchorOK {
		entry.anchorSeq = eventHead
		entry.anchorTS = anchorTS
		entry.anchorKind = anchorKind
	} else {
		entry.anchorSeq = 0
		entry.anchorTS = 0
		entry.anchorKind = ""
	}
	entry.mu.Unlock()
	return resolved, nil
}

func readFaultEventsSince(r *store.Reader, since int64) ([]event.Event, error) {
	events, err := r.EventsOfKind(since, HeldKind, ClearedKind)
	if err != nil {
		return nil, err
	}
	dirtyEvents, err := readDirtyBoundaryChecks(r, since)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if len(dirtyEvents) > 0 {
		events = append(events, dirtyEvents...)
		sort.Slice(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })
	}
	return events, nil
}
