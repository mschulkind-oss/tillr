package faults

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/mschulkind-oss/tillr/store"
)

// maxScopedFaultCacheEntries bounds the scoped cache. A drain asks for a handful of
// scopes per pass, so a full cache is cleared rather than evicted entry by entry.
const maxScopedFaultCacheEntries = 128

// headEventFingerprint identifies the event at the transaction's head. Head seq alone
// cannot tell two stores apart when both hold the same number of events, so the head row's
// own content is compared too.
type headEventFingerprint struct {
	ts      int64
	kind    string
	payload string
}

type scopedFaultCacheKey struct {
	storePath string
	items     string
	runs      string
}

// scopedFaultCacheEntry holds an immutable result. Hold has only scalar fields, so a
// shallow map clone isolates the entry from callers.
type scopedFaultCacheEntry struct {
	file      os.FileInfo
	eventHead int64
	head      headEventFingerprint
	holds     map[string]Hold
}

type scopedFaultCacheMap struct {
	mu      sync.Mutex
	entries map[scopedFaultCacheKey]scopedFaultCacheEntry
	hits    atomic.Int64
}

var scopedFaultCache = &scopedFaultCacheMap{
	entries: map[scopedFaultCacheKey]scopedFaultCacheEntry{},
}

func (c *scopedFaultCacheMap) reset() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
	c.hits.Store(0)
}

func (c *scopedFaultCacheMap) lookup(key scopedFaultCacheKey, file os.FileInfo, eventHead int64, head headEventFingerprint) (map[string]Hold, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || e.eventHead != eventHead || e.head != head || !os.SameFile(e.file, file) {
		return nil, false
	}
	c.hits.Add(1)
	return maps.Clone(e.holds), true
}

func (c *scopedFaultCacheMap) store(key scopedFaultCacheKey, entry scopedFaultCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok && len(c.entries) >= maxScopedFaultCacheEntries {
		clear(c.entries)
	}
	c.entries[key] = entry
}

// scopeKey normalizes an object scope: the same set of IDs in any order, with duplicates,
// is one key. Quoting keeps IDs that contain separators from aliasing each other.
func scopeKey(ids []string) string {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	var b strings.Builder
	for _, id := range sorted {
		b.WriteString(strconv.Quote(id))
		b.WriteByte(',')
	}
	return b.String()
}

func readHeadEventFingerprint(r *store.Reader, seq int64) (headEventFingerprint, error) {
	if seq <= 0 {
		return headEventFingerprint{}, nil
	}
	var fp headEventFingerprint
	if err := r.QueryRow(`SELECT ts, kind, payload FROM events WHERE seq = ?`, seq).Scan(&fp.ts, &fp.kind, &fp.payload); err != nil {
		return headEventFingerprint{}, err
	}
	return fp, nil
}

// readScopedHolds answers the scoped holds from the head-gated cache. Only a read-only
// transaction reads or fills the cache: a writable transaction can hold uncommitted events
// that a rollback would later leave behind under the same head seq.
func readScopedHolds(r *store.Reader, itemIDs, runIDs []string) (map[string]Hold, error) {
	storePath := r.StorePath()
	if storePath == "" || !isReadOnlyReader(r) {
		return readScopedHoldsUncached(r, itemIDs, runIDs)
	}
	file, err := os.Stat(storePath)
	if err != nil {
		return readScopedHoldsUncached(r, itemIDs, runIDs)
	}
	eventHead, err := r.EventHeadSeq()
	if err != nil {
		return nil, err
	}
	head, err := readHeadEventFingerprint(r, eventHead)
	if err != nil {
		return nil, err
	}
	key := scopedFaultCacheKey{storePath: filepath.Clean(storePath), items: scopeKey(itemIDs), runs: scopeKey(runIDs)}
	if holds, ok := scopedFaultCache.lookup(key, file, eventHead, head); ok {
		return holds, nil
	}
	holds, err := readScopedHoldsUncached(r, itemIDs, runIDs)
	if err != nil {
		return nil, err
	}
	scopedFaultCache.store(key, scopedFaultCacheEntry{file: file, eventHead: eventHead, head: head, holds: maps.Clone(holds)})
	return holds, nil
}
