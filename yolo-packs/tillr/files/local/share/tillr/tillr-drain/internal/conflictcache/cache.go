// Package conflictcache maintains a bounded, process-local projection of item conflicts.
package conflictcache

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const maxStores = 64

var defaultCache = &cache{entries: map[string]*entry{}}

type fileStamp struct {
	dbSize, dbMod, walSize, walMod int64
	dbExists, walExists            bool
}

type entry struct {
	mu             sync.Mutex
	valid          bool
	head, anchorTS int64
	anchorKind     string
	stamp          fileStamp
	conflicts      map[string]item.Conflict
}

type cache struct {
	mu      sync.Mutex
	entries map[string]*entry
}

func (c *cache) entryFor(path string) *entry {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	path = filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[path]; e != nil {
		return e
	}
	if len(c.entries) >= maxStores {
		clear(c.entries)
	}
	e := &entry{}
	c.entries[path] = e
	return e
}

// Read returns the latest conflict for every item. Read-only calls use a suffix-read
// projection; writable transactions bypass the process cache so uncommitted rows cannot
// leak across transactions. The cache is bounded by both store count and the number of
// current item conflicts retained in each projection.
func Read(r *store.Reader) (map[string]item.Conflict, error) {
	if r == nil || !readOnly(r) {
		return item.ReadConflicts(r)
	}
	v, err := r.ReadOnce(readOnceKey{}, func() (any, error) { return readCrossTx(r) })
	if err != nil {
		return nil, err
	}
	return maps.Clone(v.(map[string]item.Conflict)), nil
}

type readOnlyProbeKey struct{}
type readOnceKey struct{}

func readOnly(r *store.Reader) bool {
	calls := 0
	for range 2 {
		_, _ = r.ReadOnce(readOnlyProbeKey{}, func() (any, error) {
			calls++
			return true, nil
		})
	}
	return calls == 1
}

func readCrossTx(r *store.Reader) (map[string]item.Conflict, error) {
	path := r.StorePath()
	if path == "" {
		return item.ReadConflicts(r)
	}
	head, err := r.EventHeadSeq()
	if err != nil {
		return item.ReadConflicts(r)
	}
	stamp := storeStamp(path)
	e := defaultCache.entryFor(path)
	e.mu.Lock()
	valid, cachedHead := e.valid, e.head
	anchorTS, anchorKind, cachedStamp := e.anchorTS, e.anchorKind, e.stamp
	cached := e.conflicts
	e.mu.Unlock()

	if valid && head == cachedHead && stamp == cachedStamp {
		return maps.Clone(cached), nil
	}
	if valid && head > cachedHead && sameAnchor(r, cachedHead, anchorTS, anchorKind) {
		delta, err := r.EventsOfKind(cachedHead, item.ConflictKind)
		if err != nil {
			return nil, err
		}
		conflicts := maps.Clone(cached)
		if err := fold(conflicts, delta); err != nil {
			return nil, err
		}
		publish(e, head, stamp, conflicts, r)
		return conflicts, nil
	}

	conflicts, err := item.ReadConflicts(r)
	if err != nil {
		return nil, err
	}
	publish(e, head, stamp, conflicts, r)
	return conflicts, nil
}

func fold(conflicts map[string]item.Conflict, events []event.Event) error {
	for _, e := range events {
		if e.Kind != item.ConflictKind {
			return fmt.Errorf("conflict fold read %s, want %s", e.Kind, item.ConflictKind)
		}
		var c item.Conflict
		if err := json.Unmarshal(e.Payload, &c); err != nil {
			return err
		}
		conflicts[c.ItemID] = c
	}
	return nil
}

func publish(e *entry, head int64, stamp fileStamp, conflicts map[string]item.Conflict, r *store.Reader) {
	ts, kind, ok := anchor(r, head)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.valid && e.head > head {
		return
	}
	e.valid, e.head, e.stamp, e.conflicts = true, head, stamp, conflicts
	if ok {
		e.anchorTS, e.anchorKind = ts, kind
	}
}

func storeStamp(path string) fileStamp {
	var s fileStamp
	if info, err := os.Stat(path); err == nil {
		s.dbExists, s.dbSize, s.dbMod = true, info.Size(), info.ModTime().UnixNano()
	}
	if info, err := os.Stat(path + "-wal"); err == nil {
		s.walExists, s.walSize, s.walMod = true, info.Size(), info.ModTime().UnixNano()
	}
	return s
}

func anchor(r *store.Reader, seq int64) (int64, string, bool) {
	if seq == 0 {
		return 0, "", true
	}
	var ts int64
	var kind string
	if err := r.QueryRow(`SELECT ts, kind FROM events WHERE seq = ?`, seq).Scan(&ts, &kind); err != nil {
		return 0, "", false
	}
	return ts, kind, true
}

func sameAnchor(r *store.Reader, seq, ts int64, kind string) bool {
	gotTS, gotKind, ok := anchor(r, seq)
	return ok && gotTS == ts && gotKind == kind
}
