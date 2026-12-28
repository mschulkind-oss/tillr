// Package conflictcache maintains a bounded, process-local projection of item conflicts.
package conflictcache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const maxStores = 64

var defaultCache = &cache{entries: map[string]*entry{}}

type entry struct {
	mu           sync.Mutex
	valid        bool
	eventHead    int64
	conflictHead int64
	file         os.FileInfo
	conflicts    map[string]item.Conflict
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
	return cloneConflicts(v.(map[string]item.Conflict)), nil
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
	eventHead, err := r.EventHeadSeq()
	if err != nil {
		return item.ReadConflicts(r)
	}
	conflictHead, err := latestConflictHead(r)
	if err != nil {
		return nil, err
	}
	file, fileErr := os.Stat(path)
	e := defaultCache.entryFor(path)
	e.mu.Lock()
	valid, cachedConflictHead := e.valid, e.conflictHead
	cachedFile, cached := e.file, e.conflicts
	e.mu.Unlock()

	if valid && conflictHead == cachedConflictHead && cachedFile != nil && fileErr == nil && os.SameFile(cachedFile, file) {
		e.mu.Lock()
		if e.valid && e.conflictHead == conflictHead {
			e.eventHead = eventHead
			e.file = file
		}
		entryConflicts := cloneConflicts(e.conflicts)
		e.mu.Unlock()
		return entryConflicts, nil
	}
	if valid && conflictHead > cachedConflictHead && cachedFile != nil && fileErr == nil && os.SameFile(cachedFile, file) {
		delta, err := r.EventsOfKind(cachedConflictHead, item.ConflictKind)
		if err != nil {
			return nil, err
		}
		conflicts := cloneConflicts(cached)
		if err := fold(conflicts, delta); err != nil {
			return nil, err
		}
		publish(e, eventHead, conflictHead, file, conflicts)
		return cloneConflicts(conflicts), nil
	}

	conflicts, err := item.ReadConflicts(r)
	if err != nil {
		return nil, err
	}
	publish(e, eventHead, conflictHead, file, conflicts)
	return cloneConflicts(conflicts), nil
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

func publish(e *entry, eventHead, conflictHead int64, file os.FileInfo, conflicts map[string]item.Conflict) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.valid && e.file != nil && os.SameFile(e.file, file) && e.conflictHead > conflictHead {
		return
	}
	e.valid = true
	e.eventHead = eventHead
	e.conflictHead = conflictHead
	e.file = file
	e.conflicts = cloneConflicts(conflicts)
}

func latestConflictHead(r *store.Reader) (int64, error) {
	var head int64
	if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ?`, item.ConflictKind).Scan(&head); err != nil {
		return 0, err
	}
	return head, nil
}

func cloneConflicts(in map[string]item.Conflict) map[string]item.Conflict {
	out := make(map[string]item.Conflict, len(in))
	for itemID, c := range in {
		c.BlockedCriteria = append([]string(nil), c.BlockedCriteria...)
		c.CitedDecisionIDs = append([]string(nil), c.CitedDecisionIDs...)
		c.UnverifiedDecisions = append([]string(nil), c.UnverifiedDecisions...)
		if c.CitedDecisions != nil {
			c.CitedDecisions = append([]item.CitedDecision(nil), c.CitedDecisions...)
		}
		out[itemID] = c
	}
	return out
}
