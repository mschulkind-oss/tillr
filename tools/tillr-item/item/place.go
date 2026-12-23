// Architecture and invariants: docs/reference/observatory-actions.md
package item

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/mschulkind-oss/tillr/handaction"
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
			if _, err := tx.Exec(`UPDATE items SET rank_before=? WHERE item_id=?`, anchor, id); err != nil {
				return record.Envelope{}, Internalf("recording rank anchor: %v", err)
			}
		}
		return result(old + 1)
	}
	seq, err = insertOrdered(tx, target, rest, pos, at, by, via, why, "", nil)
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
func insertOrdered(tx *store.Tx, target orderedItem, rest []orderedItem, pos int, at time.Time, by, via, why, from string, allowed map[string]bool) (int64, error) {
	var seq int64
	if err := tx.Reader().QueryRow(`SELECT event_seq FROM items WHERE item_id=?`, target.id).Scan(&seq); err != nil {
		return 0, Internalf("reading the placement receipt: %v", err)
	}
	key, respaced := scopedInsertionKeys(target, rest, pos, allowed, why != placeSyncImport)
	if respaced != nil && len(respaced) == 0 {
		return 0, Rejectionf("placement-gap-exhausted", target.id, "cannot place item %q without changing a roadmap rank", target.id)
	}
	write := func(v orderedItem, key string) error {
		payload, _, err := readStoredItem(tx.Reader(), v.id)
		if err != nil {
			return err
		}
		payload.Rank = key
		payload.UpdatedAt = at.UTC().Format(time.RFC3339)
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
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
			return err
		}
		next, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &v.id, Payload: raw, At: at})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET rank=?,updated_at=?,event_seq=? WHERE item_id=?`, key, at.UnixMilli(), next, v.id); err != nil {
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

// insertionKeys is the shared allocation for writing placement and scoped
// previews. A non-nil slice supplies every key after crowded-order respacing.
func insertionKeys(target orderedItem, rest []orderedItem, pos int, preserveTarget bool) (string, []string) {
	lo, hi := "", ""
	if pos > 0 {
		lo = rest[pos-1].rank
	}
	if pos < len(rest) {
		hi = rest[pos].rank
	}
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
	return "", intervalInsertionKeys(target, rest, pos, preserveTarget)
}

// intervalInsertionKeys widens the re-keyed interval only as far as needed to
// find a gap. Before allocating a wholly new interval, it keeps the target's
// existing key when that key fits the requested slot. Roadmap-governed rows are
// hard boundaries and keep their ranks. An empty, non-nil result means no
// writable interval can hold the placement.
func intervalInsertionKeys(target orderedItem, rest []orderedItem, pos int, preserveTarget bool) []string {
	if preserveTarget {
		if keys := targetPreservingInsertionKeys(target, rest, pos); keys != nil {
			return keys
		}
	}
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
			fresh, ok := allocateIntervalKeys(lo, hi, width)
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
	return []string{}
}

func targetPreservingInsertionKeys(target orderedItem, rest []orderedItem, pos int) []string {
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
				if lo == "" || lo >= target.rank {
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
			left, okLeft := allocateIntervalKeys(lo, target.rank, pos-start)
			right, okRight := allocateIntervalKeys(target.rank, hi, end-pos-1)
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

// betweenKeys returns a strict lexical gap, or false when a prefix ending in
// zeros leaves none. A length bound makes repeated moves repair rather than grow
// keys without limit. Empty hi means the list's end, not an unranked neighbour.
func betweenKeys(lo, hi string) (string, bool) {
	if hi == "" {
		if key := lo + "m"; len(key) <= 64 {
			return key, true
		}
		// lo is already at the 64-byte cap, so the open tail is advanced by
		// changing its first byte that is below 'z' to the midpoint above it.
		alphabet := RankAlphabet
		if strings.ContainsRune(lo, '-') {
			alphabet = validRankChars
		}
		last := len(alphabet) - 1
		for i := 0; i < len(lo); i++ {
			digit := strings.IndexByte(alphabet, lo[i])
			if digit >= 0 && digit < last {
				return lo[:i] + string(alphabet[(digit+last+1)/2]), true
			}
		}
		return "", false
	}
	if lo >= hi {
		return "", false
	}
	candidate := lo + "m"
	if candidate < hi && len(candidate) <= 64 {
		return candidate, true
	}
	common := 0
	for common < len(lo) && common < len(hi) && lo[common] == hi[common] {
		common++
	}
	alphabet := RankAlphabet
	if strings.ContainsRune(lo, '-') || strings.ContainsRune(hi, '-') {
		alphabet = validRankChars
	}
	last := len(alphabet) - 1
	if common < len(lo) {
		a := strings.IndexByte(alphabet, lo[common])
		b := strings.IndexByte(alphabet, hi[common])
		if b-a > 1 {
			candidate = lo[:common] + string(alphabet[(a+b)/2])
			return candidate, len(candidate) <= 64
		}
		// The gap is one byte wide at common: any key that keeps hi[common] below
		// its last byte or extends lo's suffix sits between lo and hi.
		for i := common + 1; i < len(lo); i++ {
			digit := strings.IndexByte(alphabet, lo[i])
			if digit >= 0 && digit < last {
				candidate = lo[:i] + string(alphabet[(digit+last+1)/2])
				return candidate, len(candidate) <= 64
			}
		}
		if len(hi) > common+1 {
			return hi[:common+1], true
		}
		return "", false
	}
	for i := common; i < len(hi); i++ {
		digit := strings.IndexByte(alphabet, hi[i])
		if digit > 0 {
			prefix := hi[:i] + string(alphabet[(digit-1)/2])
			if len(prefix)+1 <= 64 {
				return prefix + "m", true
			}
			return prefix, len(prefix) <= 64
		}
	}
	if len(hi) > common+1 {
		return hi[:common+1], true
	}
	return "", false
}

// allocateIntervalKeys fills count strictly ascending keys inside (lo, hi) by
// binary bisection, so respaced keys stay near log2(count) bytes deep instead of
// forming a sequential chain. ok is false when some bisection step has no gap.
func allocateIntervalKeys(lo, hi string, count int) ([]string, bool) {
	if count == 0 {
		return nil, true
	}
	dst := make([]string, count)
	if fillIntervalKeys(lo, hi, dst) {
		return dst, true
	}
	// Bisection can pick a midpoint that leaves an empty sub-gap even when the
	// whole interval has room (for example ("a", "a0000") with three keys). The
	// sequential chain takes the first key above lo each time and still fits.
	fresh, ok := greedyIntervalKeys(lo, hi, count)
	if !ok {
		return nil, false
	}
	return fresh, true
}

// greedyIntervalKeys takes the smallest key above the cursor each time. The
// smallest admissible successor leaves the most room for the keys after it, so
// the greedy sequence fits whenever any ascending sequence of count keys fits.
func greedyIntervalKeys(lo, hi string, count int) ([]string, bool) {
	alphabet := RankAlphabet
	if strings.ContainsRune(lo, '-') || strings.ContainsRune(hi, '-') {
		alphabet = validRankChars
	}
	dst := make([]string, 0, count)
	cursor := lo
	for range count {
		next, ok := successorKey(cursor, alphabet)
		if !ok || (hi != "" && next >= hi) {
			return nil, false
		}
		dst = append(dst, next)
		cursor = next
	}
	return dst, true
}

// successorKey returns the smallest key above g that is at most 64 bytes long.
// Extending g by its first byte is smallest; at the 64-byte cap, the last byte
// that is not the alphabet's maximum is raised and everything after it dropped.
func successorKey(g, alphabet string) (string, bool) {
	if len(g) < 64 {
		return g + alphabet[:1], true
	}
	for i := len(g) - 1; i >= 0; i-- {
		digit := strings.IndexByte(alphabet, g[i])
		if digit >= 0 && digit < len(alphabet)-1 {
			return g[:i] + string(alphabet[digit+1]), true
		}
	}
	return "", false
}

func fillIntervalKeys(lo, hi string, dst []string) bool {
	if len(dst) == 0 {
		return true
	}
	mid := len(dst) / 2
	key, ok := betweenKeys(lo, hi)
	if !ok {
		return false
	}
	dst[mid] = key
	return fillIntervalKeys(lo, key, dst[:mid]) && fillIntervalKeys(key, hi, dst[mid+1:])
}

// scopedInsertionKeys is insertionKeys for a narrowed sync (allowed non-nil). When
// the forward re-key of a tied run would reach an item the sync did not read, it
// re-keys the tied items before the insertion point instead, below the tie, so the
// unread neighbor keeps its key; when every tied item before pos is terminal
// (!InOrder), it allocates a single key below the tie for target alone; when that
// is refused too, the new item takes the tie key if id order holds the placement.
// Otherwise it is insertionKeys.
func scopedInsertionKeys(target orderedItem, rest []orderedItem, pos int, allowed map[string]bool, preserveTarget bool) (string, []string) {
	key, keys := insertionKeys(target, rest, pos, preserveTarget)
	if keys == nil {
		return key, keys
	}
	// If the crowded gap has no available token, a target that sorts after the
	// lower neighbor can keep that neighbor's rank. It then sorts after that
	// lower tie and before the next rank, without re-keying the lower or upper row.
	if pos > 0 && pos < len(rest) && rest[pos-1].rank != "" && rest[pos].rank != "" &&
		rest[pos-1].rank < rest[pos].rank && rest[pos-1].id < target.id {
		return rest[pos-1].rank, nil
	}
	// Equal neighbors cannot leave a lexical gap. The target may still take the
	// tie without rewriting either row when id order supplies the exact slot.
	if pos > 0 && pos < len(rest) && rest[pos-1].rank != "" && rest[pos-1].rank == rest[pos].rank &&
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
		rest[pos-1].id < target.id && target.id < rest[pos].id {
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
		prefix := intervalInsertionKeys(target, rest[:start], start, false)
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
