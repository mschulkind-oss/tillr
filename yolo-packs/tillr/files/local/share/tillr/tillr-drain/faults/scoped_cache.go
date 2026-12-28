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

// heldItemFrontierBatch bounds the variables in one held-item frontier query.
const heldItemFrontierBatch = 400

// faultFrontier identifies the newest event Fold reads for holds: a hold, a clear, or a
// dirty boundary check. Other kinds never change a scoped answer, so they do not
// invalidate it. The row's own fields are compared too, so a replaced store cannot
// match on seq alone.
type faultFrontier struct {
	seq      int64
	ts       int64
	kind     string
	objectID string
}

type scopedFaultCacheKey struct {
	storePath string
	items     string
	runs      string
}

// scopedFaultCacheEntry holds an immutable result. Hold has only scalar fields, so a
// shallow map clone isolates the entry from callers.
//
// heldItemFrontier is the newest event naming an item that holds this result. The
// projection evicts an item's holds at the first item-named event after the item turns
// terminal, and no fault kind marks that transition, so the entry also tracks those events.
type scopedFaultCacheEntry struct {
	file         os.FileInfo
	frontier     faultFrontier
	heldFrontier int64
	holds        map[string]Hold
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

func (c *scopedFaultCacheMap) entry(key scopedFaultCacheKey) (scopedFaultCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	return e, ok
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

// readFaultFrontier answers the newest fault-relevant event. Each kind is one MAX over its
// index; the dirty boundary checks use the partial index that Fold's own read uses.
func readFaultFrontier(r *store.Reader) (faultFrontier, error) {
	var seq int64
	for _, kind := range []string{HeldKind, ClearedKind} {
		var kindSeq int64
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ?`, kind).Scan(&kindSeq); err != nil {
			return faultFrontier{}, err
		}
		seq = max(seq, kindSeq)
	}
	dirtySeq, err := readDirtyBoundaryFrontierSeq(r)
	if err != nil {
		return faultFrontier{}, err
	}
	seq = max(seq, dirtySeq)
	if seq <= 0 {
		return faultFrontier{}, nil
	}
	var fp faultFrontier
	if err := r.QueryRow(`SELECT seq, ts, kind, COALESCE(object_id, '') FROM events WHERE seq = ?`, seq).
		Scan(&fp.seq, &fp.ts, &fp.kind, &fp.objectID); err != nil {
		return faultFrontier{}, err
	}
	return fp, nil
}

// readDirtyBoundaryFrontierSeq answers the newest dirty boundary check. Without the hint,
// SQLite can pick the general kind index and scan every clean check first.
func readDirtyBoundaryFrontierSeq(r *store.Reader) (int64, error) {
	var seq int64
	err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events` + dirtyBoundaryIndexHint + dirtyBoundaryPredicate).Scan(&seq)
	if err != nil && strings.Contains(err.Error(), "no such index: events_boundary_dirty") {
		err = r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events` + dirtyBoundaryPredicate).Scan(&seq)
	}
	return seq, err
}

// readHeldItemFrontier answers the newest event naming one of the held items. It matches
// by object_id alone, which can name more events than the projection evicts on, so a
// stale entry is refilled rather than served.
func readHeldItemFrontier(r *store.Reader, holds map[string]Hold) (int64, error) {
	ids := make([]string, 0, len(holds))
	for id := range holds {
		ids = append(ids, id)
	}
	var frontier int64
	for start := 0; start < len(ids); start += heldItemFrontierBatch {
		batch := ids[start:min(start+heldItemFrontierBatch, len(ids))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		var seq int64
		query := `SELECT COALESCE(MAX(seq), 0) FROM events WHERE object_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",") + `)`
		if err := r.QueryRow(query, args...).Scan(&seq); err != nil {
			return 0, err
		}
		frontier = max(frontier, seq)
	}
	return frontier, nil
}

// readScopedHolds answers the scoped holds from the frontier-gated cache. Only a read-only
// transaction reads or fills the cache: a writable transaction can hold uncommitted events
// that a rollback would later leave behind under the same frontier seq.
func readScopedHolds(r *store.Reader, itemIDs, runIDs []string) (map[string]Hold, error) {
	storePath := r.StorePath()
	if storePath == "" || !isReadOnlyReader(r) {
		return readScopedHoldsUncached(r, itemIDs, runIDs)
	}
	file, err := os.Stat(storePath)
	if err != nil {
		return readScopedHoldsUncached(r, itemIDs, runIDs)
	}
	frontier, err := readFaultFrontier(r)
	if err != nil {
		return nil, err
	}
	key := scopedFaultCacheKey{storePath: filepath.Clean(storePath), items: scopeKey(itemIDs), runs: scopeKey(runIDs)}
	if e, ok := scopedFaultCache.entry(key); ok && e.frontier == frontier && os.SameFile(e.file, file) {
		heldFrontier, err := readHeldItemFrontier(r, e.holds)
		if err != nil {
			return nil, err
		}
		if heldFrontier == e.heldFrontier {
			scopedFaultCache.hits.Add(1)
			return maps.Clone(e.holds), nil
		}
	}
	holds, err := readScopedHoldsUncached(r, itemIDs, runIDs)
	if err != nil {
		return nil, err
	}
	heldFrontier, err := readHeldItemFrontier(r, holds)
	if err != nil {
		return nil, err
	}
	scopedFaultCache.store(key, scopedFaultCacheEntry{file: file, frontier: frontier, heldFrontier: heldFrontier, holds: maps.Clone(holds)})
	return holds, nil
}
