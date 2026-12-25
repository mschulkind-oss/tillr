// Architecture and invariants: docs/reference/observatory-actions.md
package item

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/mschulkind-oss/tillr/handaction"
	"math/big"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Destination is one of the four positions accepted by the place face.
type Destination struct {
	To     string `json:"to,omitempty"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

func (d Destination) Valid() bool {
	n := 0
	for _, v := range []string{d.To, d.Before, d.After} {
		if v != "" {
			n++
		}
	}
	return n == 1 && (d.To == "" || d.To == "first" || d.To == "last")
}

type orderedItem struct {
	id, rank, state string
	roadmap         bool
}

// Place changes only ordering and its update receipt. A crowded gap is repaired in
// this same transaction, preserving the other items' relative order. Empty keys
// sort last by id until sync supplies them.
func Place(ctx context.Context, tx *store.Tx, id string, d Destination, at time.Time, by, via string) (record.Envelope, error) {
	return PlaceWhy(ctx, tx, id, d, at, by, via, "")
}

// The reasons a placement records. A placement that states none is an ordinary reorder.
const (
	PlaceReorder        = "reorder"
	PlaceBlockerToFront = "blocker-to-front"
	placeSyncImport     = "sync-import"
)

// PlaceWhy is Place with the reason for the move, which the item.update event records
// as `placed_why`: PlaceBlockerToFront for a blocking item moved ahead of its waiters,
// PlaceReorder for any other change of order. An operator's placement also records
// hand-action kind 6 and is never refused for lacking a reason.
func PlaceWhy(ctx context.Context, tx *store.Tx, id string, d Destination, at time.Time, by, via, why string) (record.Envelope, error) {
	switch why {
	case "":
		why = PlaceReorder
	case PlaceReorder, PlaceBlockerToFront:
	default:
		return record.Envelope{}, Usagef("--why %q is not a placement reason: want %q or %q", why, PlaceBlockerToFront, PlaceReorder)
	}
	if id == "" || !d.Valid() {
		return record.Envelope{}, Usagef("place needs an item and exactly one of --to first|last, --before <item>, --after <item>")
	}
	rows, err := tx.Reader().Query(`SELECT item_id,rank,state,roadmap_file != '' FROM items ORDER BY CASE WHEN rank='' THEN 1 ELSE 0 END,rank,item_id`)
	if err != nil {
		return record.Envelope{}, Internalf("reading item order: %v", err)
	}
	all := []orderedItem{}
	index := map[string]int{}
	for rows.Next() {
		var v orderedItem
		if err := rows.Scan(&v.id, &v.rank, &v.state, &v.roadmap); err != nil {
			rows.Close()
			return record.Envelope{}, err
		}
		index[v.id] = len(all)
		all = append(all, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return record.Envelope{}, err
	}
	inOrder := func(v orderedItem) bool {
		return InOrder(v.state)
	}
	check := func(id string) error {
		i, ok := index[id]
		if !ok {
			return Rejectionf("unknown-item", id, "no item %q in this store", id)
		}
		if !inOrder(all[i]) {
			return Rejectionf("not-in-order", id, "item %q is terminal or parked", id)
		}
		return nil
	}
	if err := check(id); err != nil {
		return record.Envelope{}, err
	}
	storedTarget, _, err := readStoredItem(tx.Reader(), id)
	if err != nil {
		return record.Envelope{}, err
	}
	if storedTarget.RoadmapFile != "" {
		return record.Envelope{}, Rejectionf("roadmap-governed", id,
			"item %q is governed by roadmap %s: reorder %s and run sync instead of moving it manually",
			id, storedTarget.RoadmapFile, storedTarget.RoadmapFile)
	}
	neighbour := d.Before
	if d.After != "" {
		neighbour = d.After
	}
	if neighbour != "" {
		if err := check(neighbour); err != nil {
			return record.Envelope{}, err
		}
	}
	anchor := ""
	if d.Before != "" && d.Before != id {
		beforeItem, _, err := readStoredItem(tx.Reader(), d.Before)
		if err != nil {
			return record.Envelope{}, err
		}
		if beforeItem.RoadmapFile != "" {
			anchor = d.Before
		}
	}
	order := []orderedItem{}
	old := 0
	for _, v := range all {
		if inOrder(v) {
			if v.id == id {
				old = len(order)
			}
			order = append(order, v)
		}
	}
	var seq int64
	if err := tx.Reader().QueryRow(`SELECT event_seq FROM items WHERE item_id=?`, id).Scan(&seq); err != nil {
		return record.Envelope{}, err
	}
	result := func(place int) (record.Envelope, error) {
		head, err := tx.Reader().EventHeadSeq()
		if err != nil {
			return record.Envelope{}, err
		}
		return envelopeOf("item.place", "place-"+id, at, map[string]any{"item_id": id, "place": place, "count": len(order), "event_seq": seq, "event_head_seq": head})
	}
	if neighbour == id {
		if order[old].rank != "" {
			return result(old + 1)
		}
		neighbour = ""
	}
	target := order[old]
	rest := append(append([]orderedItem{}, order[:old]...), order[old+1:]...)
	pos := 0
	if d.Before == id || d.After == id {
		pos = old
	}
	if d.To == "last" {
		pos = len(rest)
	}
	if neighbour != "" {
		for i, v := range rest {
			if v.id == neighbour {
				pos = i
				if d.After != "" {
					pos++
				}
				break
			}
		}
	}
	if pos == old && target.rank != "" {
		if storedTarget.RankBefore != anchor {
			next, err := placeWrite(tx, target, target, target.rank, at, by, via, why, "", anchor)
			if err != nil {
				return record.Envelope{}, err
			}
			seq = next
			if _, err := tx.Exec(`UPDATE items SET rank_before=? WHERE item_id=?`, anchor, id); err != nil {
				return record.Envelope{}, Internalf("recording rank anchor: %v", err)
			}
		}
		return result(old + 1)
	}
	seq, err = insertOrdered(tx, target, rest, pos, at, by, via, why, "", nil, anchor)
	if err != nil {
		return record.Envelope{}, err
	}
	if storedTarget.RankBefore != anchor {
		if _, err := tx.Exec(`UPDATE items SET rank_before=? WHERE item_id=?`, anchor, id); err != nil {
			return record.Envelope{}, Internalf("recording rank anchor: %v", err)
		}
	}
	return result(pos + 1)
}

// insertOrdered shares the sparse key choice and crowded-order respacing between
// manual moves and first-import placement. The caller decides which rows belong
// in its order; sync includes keyed terminal sources, unlike the place face.
func insertOrdered(tx *store.Tx, target orderedItem, rest []orderedItem, pos int, at time.Time, by, via, why, from string, allowed map[string]bool, anchor string) (int64, error) {
	var seq int64
	if err := tx.Reader().QueryRow(`SELECT event_seq FROM items WHERE item_id=?`, target.id).Scan(&seq); err != nil {
		return 0, Internalf("reading the placement receipt: %v", err)
	}
	key, respaced := scopedInsertionKeys(target, rest, pos, allowed, why != placeSyncImport, anchor)
	if respaced != nil && len(respaced) == 0 {
		return 0, Rejectionf("placement-gap-exhausted", target.id, "cannot place item %q without changing a roadmap rank", target.id)
	}
	write := func(v orderedItem, key string) error {
		next, err := placeWrite(tx, target, v, key, at, by, via, why, from, anchor)
		if err != nil {
			return err
		}
		if v.id == target.id {
			seq = next
		}
		return nil
	}
	if respaced == nil {
		if err := write(target, key); err != nil {
			return 0, err
		}
	} else {
		final := append(append(append([]orderedItem{}, rest[:pos]...), target), rest[pos:]...)
		for i, v := range final {
			key := respaced[i]
			if v.rank != key || (v.id == target.id && from != "") {
				if err := write(v, key); err != nil {
					return 0, err
				}
			}
		}
	}
	return seq, nil
}

// placeWrite appends the item.update receipt for moving v to key and stores that rank.
// For the placed target it records why, the operator's hand action, the sibling it
// was placed from, and the rank anchor in rank_before (mirroring the items row).
func placeWrite(tx *store.Tx, target orderedItem, v orderedItem, key string, at time.Time, by, via, why, from, anchor string) (int64, error) {
	payload, _, err := readStoredItem(tx.Reader(), v.id)
	if err != nil {
		return 0, err
	}
	payload.Rank = key
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	if v.id == target.id {
		payload.RankBefore = anchor
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return 0, err
	}
	fields["placed_by"] = by
	fields["placed_via"] = via
	if v.id == target.id {
		fields["placed_why"] = why
		if why != placeSyncImport {
			if kind := handaction.For(by, 0, handaction.MoveBlocker); kind != 0 {
				fields[handaction.Field] = int(kind)
			}
		}
	}
	if v.id == target.id && from != "" {
		// This immutable receipt finds prior siblings even after their blocks
		// are retired. It is not the idea pipeline's future derived_from edge.
		fields["placed_from"] = from
	}
	delete(fields, "allowed_paths")
	raw, err = json.Marshal(fields)
	if err != nil {
		return 0, err
	}
	next, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &v.id, Payload: raw, At: at})
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE items SET rank=?,updated_at=?,event_seq=? WHERE item_id=?`, key, at.UnixMilli(), next, v.id); err != nil {
		return 0, err
	}
	return next, nil
}

// insertionKeys is the shared allocation for writing placement and scoped
// previews. A non-nil slice supplies every key after crowded-order respacing.
func insertionKeys(target orderedItem, rest []orderedItem, pos int, preserveTarget bool, anchor string) (string, []string) {
	lo, hi := "", ""
	if pos > 0 {
		lo = rest[pos-1].rank
	}
	if pos < len(rest) {
		hi = rest[pos].rank
	}
	lo = bandFloor(lo, hi, anchor)
	key, ok := betweenKeys(lo, hi)
	if (pos > 0 && lo == "") || (pos < len(rest) && hi == "") || (pos > 0 && pos < len(rest) && lo >= hi) {
		ok = false
	}
	if ok {
		return key, nil
	}
	if keys := tiedRunKeys(rest, pos); keys != nil {
		return "", keys
	}
	if keys := unrankedTailKeys(target, rest, pos); keys != nil {
		return "", keys
	}
	return "", intervalInsertionKeys(target, rest, pos, preserveTarget, anchor)
}

// bandFloor clamps lo up to the "r-" roadmap band when a placement is anchored
// before a roadmap-governed row (anchor != "") whose rank starts with "r-" and the
// preceding bound sorts below it. Rows below the band keep their ranks; the
// new keys land at or above "r-", matching SetRankBefore and recomputeAnchoredRanks.
func bandFloor(lo, hi, anchor string) string {
	if anchor != "" && strings.HasPrefix(hi, "r-") && lo < "r-" {
		return "r-"
	}
	return lo
}

// intervalInsertionKeys widens the re-keyed interval only as far as needed to
// find a gap. Before allocating a wholly new interval, it keeps the target's
// existing key when that key fits the requested slot. Roadmap-governed rows are
// hard boundaries and keep their ranks. An empty, non-nil result means no
// writable interval can hold the placement.
func intervalInsertionKeys(target orderedItem, rest []orderedItem, pos int, preserveTarget bool, anchor string) []string {
	if preserveTarget {
		if keys := targetPreservingInsertionKeys(target, rest, pos, anchor); keys != nil {
			return keys
		}
	}
	// Pass 1 keeps every key within 64 bytes across roadmap-free neighbours; Pass 2
	// widens past 64 bytes only when roadmap boundaries block every such window.
	for _, allowOver64 := range []bool{false, true} {
		if keys := widenedInsertionKeys(target, rest, pos, allowOver64, anchor); keys != nil {
			return keys
		}
	}
	return []string{}
}

// widenedInsertionKeys tries each roadmap-free window of increasing width around
// pos and returns the first whose interval holds the new keys under allowOver64.
// It is nil when no window does.
func widenedInsertionKeys(target orderedItem, rest []orderedItem, pos int, allowOver64 bool, anchor string) []string {
	for width := 1; width <= len(rest)+1; width++ {
		first := max(0, pos-width+1)
		last := min(pos, len(rest)+1-width)
		for start := first; start <= last; start++ {
			end := start + width
			lo, hi := "", ""
			if start > 0 {
				lo = rest[start-1].rank
			}
			if end < len(rest)+1 {
				index := end
				if index > pos {
					index--
				}
				hi = rest[index].rank
			}
			lo = bandFloor(lo, hi, anchor)
			roadmapped := false
			for i := start; i < end && !roadmapped; i++ {
				if i != pos {
					index := i
					if index > pos {
						index--
					}
					roadmapped = rest[index].roadmap
				}
			}
			if roadmapped {
				continue
			}
			fresh, ok := intervalKeys(lo, hi, width, allowOver64)
			if !ok || len(fresh) != width {
				continue
			}
			keys := make([]string, len(rest)+1)
			for i := range keys {
				if i != pos {
					index := i
					if index > pos {
						index--
					}
					keys[i] = rest[index].rank
				}
			}
			copy(keys[start:end], fresh)
			return keys
		}
	}
	return nil
}

func targetPreservingInsertionKeys(target orderedItem, rest []orderedItem, pos int, anchor string) []string {
	if target.rank == "" {
		return nil
	}
	for width := 1; width <= len(rest)+1; width++ {
		first := max(0, pos-width+1)
		last := min(pos, len(rest)+1-width)
		for start := first; start <= last; start++ {
			end := start + width
			lo, hi := "", ""
			if start > 0 {
				lo = rest[start-1].rank
				if lo == "" {
					continue
				}
			}
			if end < len(rest)+1 {
				index := end
				if index > pos {
					index--
				}
				hi = rest[index].rank
				if hi != "" && target.rank >= hi {
					continue
				}
			}
			lo = bandFloor(lo, hi, anchor)
			if lo >= target.rank {
				continue
			}
			roadmapped := false
			for i := start; i < end && !roadmapped; i++ {
				if i != pos {
					index := i
					if index > pos {
						index--
					}
					roadmapped = rest[index].roadmap
				}
			}
			if roadmapped {
				continue
			}
			left, okLeft := intervalKeys(lo, target.rank, pos-start, false)
			right, okRight := intervalKeys(target.rank, hi, end-pos-1, false)
			if !okLeft || !okRight {
				continue
			}
			fresh := make([]string, 0, width)
			fresh = append(fresh, left...)
			fresh = append(fresh, target.rank)
			fresh = append(fresh, right...)
			if len(fresh) != width {
				continue
			}
			keys := make([]string, len(rest)+1)
			for i := range keys {
				if i != pos {
					index := i
					if index > pos {
						index--
					}
					keys[i] = rest[index].rank
				}
			}
			copy(keys[start:end], fresh)
			return keys
		}
	}
	return nil
}

// betweenKeys returns a strict lexical gap, or false when none exists within the
// 64-byte key cap. A length bound makes repeated moves repair rather than grow
// keys without limit. Empty hi means the list's end, not an unranked neighbour.
// Only the lo+"m" fast path is taken directly; every other gap is allocated
// exactly by intervalKeys with allowOver64 false, so a miss here tells the caller
// to widen and respace its non-roadmap neighbours.
func betweenKeys(lo, hi string) (string, bool) {
	if key := lo + "m"; len(key) <= 64 && (hi == "" || key < hi) {
		return key, true
	}
	keys, ok := intervalKeys(lo, hi, 1, false)
	if !ok || len(keys) != 1 {
		return "", false
	}
	return keys[0], true
}

// intervalKeys returns n strictly ascending keys inside the open interval (lo, hi),
// exact over the rank alphabet: RankAlphabet (base 36) or validRankChars (base 37,
// minimum byte '-') when lo or hi contains '-'. lo == "" is the open lower end and
// hi == "" is the open upper end at the tail of the order. The rules are in
// docs/design/tillr-item-split.md (D-SP22 item 2).
//
// A bounded hi with lo >= hi, or hi == lo + a0 repeated k times, is a finite strict
// gap whose keys are lo+a0^j for j = 1..k-1. An unbounded hi and every other bounded
// hi form an infinite strict gap, allocated at the smallest width L from 1 that
// holds n keys. With allowOver64 false, keys are capped at 64 bytes; with true,
// finite gaps may use longer prefixes and infinite gaps may widen past 64 bytes.
// ok is false when the gap cannot hold n keys under that policy.
func intervalKeys(lo, hi string, n int, allowOver64 bool) ([]string, bool) {
	if n <= 0 {
		return nil, true
	}
	alphabet := RankAlphabet
	if strings.ContainsRune(lo, '-') || strings.ContainsRune(hi, '-') {
		alphabet = validRankChars
	}
	a0 := alphabet[:1]
	if _, ok := rankValue(lo, alphabet); !ok {
		return nil, false
	}
	if hi != "" {
		if _, ok := rankValue(hi, alphabet); !ok {
			return nil, false
		}
		// Finite strict gap: lo >= hi, or hi == lo + a0^k.
		if lo >= hi || (strings.HasPrefix(hi, lo) && strings.Trim(hi[len(lo):], a0) == "") {
			totalAvail := 0
			if lo < hi {
				totalAvail = len(hi) - len(lo) - 1
			}
			capacity := totalAvail
			if !allowOver64 {
				capacity = min(totalAvail, 64-len(lo))
				capacity = max(capacity, 0)
			}
			if n > capacity {
				return nil, false
			}
			keys := make([]string, n)
			for j := range keys {
				keys[j] = lo + strings.Repeat(a0, j+1)
			}
			return keys, true
		}
	}
	// Infinite strict gap: scan widths from 1 for the first L holding n keys.
	base := big.NewInt(int64(len(alphabet)))
	for width := 1; allowOver64 || width <= 64; width++ {
		minVal := new(big.Int)
		if lo != "" {
			if len(lo) < width {
				minVal, _ = rankValue(lo+strings.Repeat(a0, width-len(lo)), alphabet)
			} else {
				minVal, _ = rankValue(lo[:width], alphabet)
				minVal.Add(minVal, big.NewInt(1))
			}
		}
		maxVal := new(big.Int).Exp(base, big.NewInt(int64(width)), nil)
		maxVal.Sub(maxVal, big.NewInt(1))
		if hi != "" {
			if len(hi) <= width {
				maxVal, _ = rankValue(hi+strings.Repeat(a0, width-len(hi)), alphabet)
				maxVal.Sub(maxVal, big.NewInt(1))
			} else {
				maxVal, _ = rankValue(hi[:width], alphabet)
			}
		}
		avail := new(big.Int).Sub(maxVal, minVal)
		avail.Add(avail, big.NewInt(1))
		if avail.Cmp(big.NewInt(int64(n))) < 0 {
			continue
		}
		keys := make([]string, n)
		count := big.NewInt(int64(n))
		for i := range keys {
			// minVal + (i*avail + avail/2) / n: strictly increasing, all within [minVal, maxVal].
			offset := new(big.Int).Mul(big.NewInt(int64(i)), avail)
			offset.Add(offset, new(big.Int).Rsh(avail, 1))
			offset.Quo(offset, count)
			keys[i] = rankString(new(big.Int).Add(minVal, offset), width, alphabet)
		}
		return keys, true
	}
	return nil, false
}

// rankValue reads a key as an integer in base len(alphabet), most significant byte
// first. ok is false when s has a byte outside alphabet.
func rankValue(s, alphabet string) (*big.Int, bool) {
	v := new(big.Int)
	base := big.NewInt(int64(len(alphabet)))
	for i := 0; i < len(s); i++ {
		digit := strings.IndexByte(alphabet, s[i])
		if digit < 0 {
			return nil, false
		}
		v.Mul(v, base)
		v.Add(v, big.NewInt(int64(digit)))
	}
	return v, true
}

// rankString writes v as a width-byte key in base len(alphabet); v must be below
// len(alphabet)^width.
func rankString(v *big.Int, width int, alphabet string) string {
	buf := make([]byte, width)
	base := big.NewInt(int64(len(alphabet)))
	rem := new(big.Int).Set(v)
	digit := new(big.Int)
	for i := width - 1; i >= 0; i-- {
		rem.DivMod(rem, base, digit)
		buf[i] = alphabet[digit.Int64()]
	}
	return string(buf)
}

// allocateIntervalKeys fills count strictly ascending keys inside (lo, hi) within
// the 64-byte key cap. It is intervalKeys with allowOver64 false.
func allocateIntervalKeys(lo, hi string, count int) ([]string, bool) {
	return intervalKeys(lo, hi, count, false)
}

// scopedInsertionKeys is insertionKeys for a narrowed sync (allowed non-nil). When
// the forward re-key of a tied run would reach an item the sync did not read, it
// re-keys the tied items before the insertion point instead, below the tie, so the
// unread neighbor keeps its key; when every tied item before pos is terminal
// (!InOrder), it allocates a single key below the tie for target alone; when that
// is refused too, the new item takes the tie key if id order holds the placement.
// Otherwise it is insertionKeys.
func scopedInsertionKeys(target orderedItem, rest []orderedItem, pos int, allowed map[string]bool, preserveTarget bool, anchor string) (string, []string) {
	key, keys := insertionKeys(target, rest, pos, preserveTarget, anchor)
	if keys == nil {
		return key, keys
	}
	// An anchored placement with no writable interval takes the roadmap anchor's
	// rank and leaves every sibling and roadmap rank untouched; sync later separates
	// the anchors. Unanchored placements keep their refusal.
	if anchor != "" && len(keys) == 0 && pos < len(rest) && rest[pos].id == anchor && rest[pos].rank != "" {
		return rest[pos].rank, nil
	}
	// If the crowded gap has no available token, a target that sorts after the
	// lower neighbor can keep that neighbor's rank. It then sorts after that
	// lower tie and before the next rank, without re-keying the lower or upper row.
	// Anchored placements skip this shortcut: their strict keys from
	// intervalInsertionKeys must not be discarded for the lower neighbor.
	if anchor == "" && pos > 0 && pos < len(rest) && rest[pos-1].rank != "" && rest[pos].rank != "" &&
		rest[pos-1].rank < rest[pos].rank && rest[pos-1].id < target.id {
		return rest[pos-1].rank, nil
	}
	// Equal neighbors cannot leave a lexical gap. The target may still take the
	// tie without rewriting either row when id order supplies the exact slot.
	if anchor == "" && pos > 0 && pos < len(rest) && rest[pos-1].rank != "" && rest[pos-1].rank == rest[pos].rank &&
		rest[pos-1].id < target.id && target.id < rest[pos].id {
		return rest[pos].rank, nil
	}
	if len(keys) > 0 && (allowed == nil || scopedPlacementRefusal(target.id, "", rest, pos, keys, allowed) == nil) {
		return key, keys
	}
	if back := tiedRunKeysBefore(rest, pos); back != nil && scopedPlacementRefusal(target.id, "", rest, pos, back, allowed) == nil {
		return "", back
	}
	// When every tied item before pos is terminal (for example, a closed or landed
	// source sharing its old roadmap key with an active unread neighbor), none of
	// those items sit in the active queue order, so placing target just below the
	// tie puts it at the source's slot before the active neighbor without touching
	// any unread row.
	if pos > 0 && pos < len(rest) && rest[pos-1].rank != "" && rest[pos-1].rank == rest[pos].rank {
		tie := rest[pos].rank
		start := pos - 1
		for start > 0 && rest[start-1].rank == tie {
			start--
		}
		allTerminalBefore := true
		for i := start; i < pos; i++ {
			if InOrder(rest[i].state) {
				allTerminalBefore = false
				break
			}
		}
		if allTerminalBefore {
			lo := ""
			if start > 0 {
				lo = rest[start-1].rank
			}
			if start == 0 || lo != "" {
				if below, ok := betweenKeys(lo, tie); ok {
					return below, nil
				}
			}
		}
	}
	// Neither side of the tie can be re-keyed without rewriting an unread item, so
	// the new item takes the tie key and no other item changes. Within a tie the
	// store orders by item id, so this holds the placement only when the id already
	// sorts between the two neighbors; otherwise the refusal stands.
	if pos > 0 && pos < len(rest) && rest[pos-1].rank != "" && rest[pos-1].rank == rest[pos].rank &&
		rest[pos-1].id < target.id && target.id < rest[pos].id && anchor == "" {
		return rest[pos].rank, nil
	}
	return key, keys
}

// tiedRunKeysBefore is tiedRunKeys' mirror: the tied items just before the
// insertion point, and the new item, take ascending keys in the open range below
// the tie; the tied items at and after pos keep their key. It is nil when the
// neighbors are not tied or the range below has no room.
func tiedRunKeysBefore(rest []orderedItem, pos int) []string {
	if pos <= 0 || pos >= len(rest) || rest[pos-1].rank == "" || rest[pos-1].rank != rest[pos].rank {
		return nil
	}
	tie := rest[pos].rank
	start := pos - 1
	for start > 0 && rest[start-1].rank == tie {
		start--
	}
	for i := start; i < pos; i++ {
		if rest[i].roadmap {
			return nil
		}
	}
	lo := ""
	if start > 0 {
		lo = rest[start-1].rank
		if lo == "" {
			return nil
		}
	}
	keys := make([]string, 0, len(rest)+1)
	for _, v := range rest[:start] {
		keys = append(keys, v.rank)
	}
	for i := start; i <= pos; i++ {
		next, ok := betweenKeys(lo, tie)
		if !ok {
			return nil
		}
		keys = append(keys, next)
		lo = next
	}
	for _, v := range rest[pos:] {
		keys = append(keys, v.rank)
	}
	return keys
}

// tiedRunKeys answers a placement whose two neighbors share one key, which
// leaves no key between them. Only the tied items at and after the insertion
// point are re-keyed, into the open range above the tie; every other item keeps
// its key. The result holds a key for each item of the final order (rest with
// the new item at pos), or is nil when the neighbors are not tied or the range
// above the tie has no room.
func tiedRunKeys(rest []orderedItem, pos int) []string {
	if pos <= 0 || pos >= len(rest) || rest[pos-1].rank == "" || rest[pos-1].rank != rest[pos].rank {
		return nil
	}
	for i := pos - 1; i >= 0 && rest[i].rank == rest[pos].rank; i-- {
		if rest[i].roadmap {
			return nil
		}
	}
	tie := rest[pos].rank
	end := pos
	for end < len(rest) && rest[end].rank == tie {
		if rest[end].roadmap {
			return nil
		}
		end++
	}
	hi := ""
	if end < len(rest) {
		hi = rest[end].rank
		if hi == "" {
			return nil
		}
	}
	keys := make([]string, 0, len(rest)+1)
	for _, v := range rest[:pos] {
		keys = append(keys, v.rank)
	}
	lo := tie
	for i := pos; i <= end; i++ {
		next, ok := betweenKeys(lo, hi)
		if !ok {
			return nil
		}
		keys = append(keys, next)
		lo = next
	}
	for _, v := range rest[end:] {
		keys = append(keys, v.rank)
	}
	return keys
}

// unrankedTailKeys answers a placement at or after an unranked tail. Empty
// ranks deliberately sort after every ranked row and cannot represent their
// relative position. Give only the new item a key above the ranked prefix;
// leave every unrelated unranked row empty. An empty, non-nil result means the
// ranked prefix has no room for another key and is a hard refusal boundary.
func unrankedTailKeys(target orderedItem, rest []orderedItem, pos int) []string {
	start := len(rest)
	for start > 0 && rest[start-1].rank == "" {
		start--
	}
	if start == len(rest) || pos < start {
		return nil
	}
	lo := ""
	if start > 0 {
		lo = rest[start-1].rank
	}
	key, ok := betweenKeys(lo, "")
	if !ok {
		// The ranked prefix has no open tail key, so respace only that prefix.
		// Every unranked row stays empty, and roadmap rows stay hard boundaries.
		prefix := intervalInsertionKeys(target, rest[:start], start, false, "")
		if len(prefix) == 0 {
			return []string{}
		}
		keys := make([]string, len(rest)+1)
		copy(keys[:start], prefix[:start])
		keys[pos] = prefix[start]
		return keys
	}
	keys := make([]string, len(rest)+1)
	for i, v := range rest {
		if i < pos {
			keys[i] = v.rank
		} else {
			keys[i+1] = v.rank
		}
	}
	keys[pos] = key
	return keys
}

// AddDerivedFromEdge records a single-parent lineage edge (item_id -> parent_id, kind = 'derived_from').
// It refuses a missing parent, a second derived_from edge on itemID, or any derived_from cycle,
// naming both items in the error.
func AddDerivedFromEdge(ctx context.Context, tx *store.Tx, itemID, parentID string) error {
	if itemID == parentID {
		return Rejectionf("edge-cycle", itemID,
			"item %q derived_from %q closes a cycle", itemID, parentID)
	}
	exists, err := itemExists(ctx, tx.Reader(), parentID)
	if err != nil {
		return err
	}
	if !exists {
		return Rejectionf("edge-target-missing", itemID,
			"item %q derived_from %q, which does not exist", itemID, parentID)
	}
	var existingParent string
	err = tx.Reader().QueryRow(
		`SELECT blocked_by FROM item_edges WHERE item_id = ? AND kind = ?`,
		itemID, EdgeKindDerivedFrom,
	).Scan(&existingParent)
	if err == nil {
		return Rejectionf("edge-overlap", itemID,
			"item %q already has derived_from parent %q (cannot add %q)", itemID, existingParent, parentID)
	}
	if err != sql.ErrNoRows {
		return Internalf("checking derived_from edge of %q: %v", itemID, err)
	}
	reaches, err := reachesDerivedFrom(ctx, tx.Reader(), parentID, itemID)
	if err != nil {
		return err
	}
	if reaches {
		return Rejectionf("edge-cycle", itemID,
			"item %q derived_from %q closes a cycle", itemID, parentID)
	}
	if _, err := tx.Exec(
		`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, ?)`,
		itemID, parentID, EdgeKindDerivedFrom,
	); err != nil {
		return Internalf("writing derived_from edge from %q to %q: %v", itemID, parentID, err)
	}
	return nil
}

// writeDerivedFromIfTargetExists writes the initial derived_from edge on first import when
// parentID exists in the store; an absent parentID writes nothing and emits no finding.
func writeDerivedFromIfTargetExists(ctx context.Context, tx *store.Tx, itemID, parentID string) error {
	if parentID == "" {
		return nil
	}
	exists, err := itemExists(ctx, tx.Reader(), parentID)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	return AddDerivedFromEdge(ctx, tx, itemID, parentID)
}

// reachesDerivedFrom reports whether target is reachable from start by following derived_from edges.
func reachesDerivedFrom(ctx context.Context, r *store.Reader, start, target string) (bool, error) {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current == target {
			return true, nil
		}
		rows, err := r.Query(`SELECT blocked_by FROM item_edges WHERE item_id = ? AND kind = ?`, current, EdgeKindDerivedFrom)
		if err != nil {
			return false, Internalf("reading derived_from edges of %q: %v", current, err)
		}
		for rows.Next() {
			var next string
			if err := rows.Scan(&next); err != nil {
				rows.Close()
				return false, Internalf("reading derived_from edge of %q: %v", current, err)
			}
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, Internalf("reading derived_from edges of %q: %v", current, err)
		}
		rows.Close()
	}
	return false, nil
}
