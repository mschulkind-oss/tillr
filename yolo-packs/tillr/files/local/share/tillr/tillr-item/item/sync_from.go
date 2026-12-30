// Architecture and invariants: docs/reference/tillr-queue-persistence.md, docs/reference/observatory-actions.md
package item

import (
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// placeFromOrder reads the whole order and, for each item, whether an earlier sync
// placed it from the same source (its siblings). Its arguments are UpdateKind and the
// source's id. The siblings are one uncorrelated subquery, a single pass over the update
// events: a per-item EXISTS rescanned every update event's payload once for each item,
// inside sync's write transaction, and held the store's write lock for about 49 seconds
// on 2026-11-28 (TestPlaceFromOrderReadsTheUpdateEventsOnce).
const placeFromOrder = `SELECT item_id,rank,state,roadmap_file != '',
   item_id IN (SELECT object_id FROM events WHERE kind=? AND object_type='item'
     AND object_id IS NOT NULL AND json_extract(payload,'$.placed_from')=?)
   FROM items ORDER BY CASE WHEN rank='' THEN 1 ELSE 0 END,rank,item_id`

// placeFrom reads the current order, not the plan's snapshot: earlier imports
// may already have respaced it. Missing or unkeyed sources are historical marks,
// not refusals. Terminal sources retain a key and are deliberately included.
func placeFrom(tx *store.Tx, id, from string, at time.Time, allowed map[string]bool, roadmap roadmapRankPlan) error {
	rows, err := tx.Reader().Query(placeFromOrder, UpdateKind, from)
	if err != nil {
		return Internalf("reading source placement: %v", err)
	}
	rest := []orderedItem{}
	var target orderedItem
	sourcePos := -1
	siblings := map[string]bool{}
	for rows.Next() {
		var v orderedItem
		var sibling bool
		if err := rows.Scan(&v.id, &v.rank, &v.state, &v.roadmap, &sibling); err != nil {
			rows.Close()
			return err
		}
		if v.id == id {
			target = v
			continue
		}
		// Parked and finished rows do not belong to the active queue order;
		// keep them only when keyed and acting as the source or one of its siblings.
		if !InOrder(v.state) && (v.rank == "" || (v.id != from && !sibling)) {
			continue
		}
		if v.id == from && v.rank != "" {
			sourcePos = len(rest)
		}
		siblings[v.id] = sibling
		rest = append(rest, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if sourcePos < 0 {
		return nil
	}
	pos := sourcePos + 1
	for i := pos; i < len(rest); i++ {
		if rest[i].rank != "" && siblings[rest[i].id] {
			pos = i + 1
		}
	}
	pos = afterStaleRoadmapTie(target, from, rest, pos, allowed, roadmap)
	if _, keys := scopedInsertionKeys(target, rest, pos, allowed, false, ""); keys != nil {
		if len(keys) == 0 {
			return Rejectionf("placement-gap-exhausted", id, "cannot place item %q without changing a roadmap rank", id)
		}
		if err := scopedPlacementRefusal(id, from, rest, pos, keys, allowed); err != nil {
			return err
		}
	}
	_, err = insertOrdered(tx, target, rest, pos, at, "", "sync", placeSyncImport, from, allowed, "")
	return err
}

// A new roadmap rank can tie older rows left behind by the same roadmap. If
// there is no slot immediately after the source, place after its stale ties
// only when the next interval needs no re-keying. Scoped sync still cannot
// modify unread rows, and current roadmap ranks remain hard boundaries.
func afterStaleRoadmapTie(target orderedItem, from string, rest []orderedItem, pos int, allowed map[string]bool, roadmap roadmapRankPlan) int {
	if pos <= 0 || pos >= len(rest) || rest[pos-1].id != from ||
		roadmap.ranks[from] == "" || rest[pos-1].rank != roadmap.ranks[from] || rest[pos].rank != rest[pos-1].rank {
		return pos
	}
	file := roadmap.governingFile[from]
	if file == "" {
		return pos
	}
	end := pos
	for end < len(rest) && rest[end].rank == rest[pos-1].rank {
		if roadmap.staleRanks[rest[end].id] != file {
			return pos
		}
		end++
	}
	if _, keys := scopedInsertionKeys(target, rest, pos, allowed, false, ""); keys == nil || len(keys) != 0 {
		return pos
	}
	hi := ""
	if end < len(rest) {
		hi = rest[end].rank
		if hi == "" {
			return pos
		}
	}
	if _, ok := betweenKeys(rest[pos-1].rank, hi); ok {
		return end
	}
	return pos
}
