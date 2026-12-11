package item

import (
	"context"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// SetRank updates only an existing item's rank and transition bookkeeping. It never
// rewrites the definition or runtime facts, even on a finished or closed item.
// An unchanged rank appends no event.
func SetRank(ctx context.Context, tx *store.Tx, itemID, rank string, at time.Time) (record.Envelope, error) {
	if itemID == "" {
		return record.Envelope{}, Usagef("an item rank write needs an item_id")
	}
	payload, storedAt, err := readStoredItem(tx.Reader(), itemID)
	if err != nil {
		return record.Envelope{}, err
	}
	if payload.RoadmapFile != "" {
		return record.Envelope{}, Rejectionf("roadmap-governed", itemID,
			"item %q is governed by roadmap %s: reorder %s and run sync instead of ranking it manually",
			itemID, payload.RoadmapFile, payload.RoadmapFile)
	}
	if err := checkRank(itemID, rank); err != nil {
		return record.Envelope{}, err
	}
	if payload.Rank == rank && payload.RankBefore == "" {
		return envelopeOf(RecordKind, "item-"+itemID, storedAt, payload)
	}
	if _, err := tx.Exec(`UPDATE items SET rank = ?, rank_before = '', updated_at = ? WHERE item_id = ?`, rank, at.UnixMilli(), itemID); err != nil {
		return record.Envelope{}, Internalf("ranking item %q: %v", itemID, err)
	}
	payload.Rank = rank
	payload.RankBefore = ""
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	body, err := marshalItemUpdatePayload(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the rank update: %v", err)
	}
	seq, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &payload.ItemID, Payload: body, At: at})
	if err != nil {
		return record.Envelope{}, Internalf("appending the rank update: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, itemID); err != nil {
		return record.Envelope{}, Internalf("recording the event sequence: %v", err)
	}
	payload.EventSeq = seq
	return envelopeOf(RecordKind, "item-"+itemID, at, payload)
}

// SetRankBefore places an existing non-roadmap item immediately before targetID.
// When targetID is roadmap-backed, rank_before is recorded so subsequent syncs keep
// the item ahead of targetID if the roadmap reorders.
func SetRankBefore(ctx context.Context, tx *store.Tx, itemID, targetID string, at time.Time) (record.Envelope, error) {
	if itemID == "" || targetID == "" {
		return record.Envelope{}, Usagef("rank --before needs --item <id> and --before <target-id>")
	}
	if itemID == targetID {
		return record.Envelope{}, Usagef("cannot rank item %q before itself", itemID)
	}
	payload, storedAt, err := readStoredItem(tx.Reader(), itemID)
	if err != nil {
		return record.Envelope{}, err
	}
	if payload.RoadmapFile != "" {
		return record.Envelope{}, Rejectionf("roadmap-governed", itemID,
			"item %q is governed by roadmap %s: reorder %s and run sync instead of ranking it manually",
			itemID, payload.RoadmapFile, payload.RoadmapFile)
	}
	target, _, err := readStoredItem(tx.Reader(), targetID)
	if err != nil {
		return record.Envelope{}, err
	}
	if !InOrder(target.State) || target.Rank == "" {
		return record.Envelope{}, Rejectionf("not-in-order", targetID, "item %q is terminal or parked", targetID)
	}
	prevRank, err := prevOrderedRank(tx.Reader(), itemID, target.Rank)
	if err != nil {
		return record.Envelope{}, err
	}
	if strings.HasPrefix(target.Rank, "r-") && prevRank < "r-" {
		prevRank = "r-"
	}
	newRank, ok := betweenKeys(prevRank, target.Rank)
	if !ok {
		return record.Envelope{}, Internalf("no sparse rank key available between %q and %q", prevRank, target.Rank)
	}
	anchor := ""
	if target.RoadmapFile != "" {
		anchor = targetID
	}
	if payload.Rank == newRank && payload.RankBefore == anchor {
		return envelopeOf(RecordKind, "item-"+itemID, storedAt, payload)
	}
	if _, err := tx.Exec(`UPDATE items SET rank = ?, rank_before = ?, updated_at = ? WHERE item_id = ?`, newRank, anchor, at.UnixMilli(), itemID); err != nil {
		return record.Envelope{}, Internalf("ranking item %q: %v", itemID, err)
	}
	payload.Rank = newRank
	payload.RankBefore = anchor
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	body, err := marshalItemUpdatePayload(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the rank update: %v", err)
	}
	seq, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &payload.ItemID, Payload: body, At: at})
	if err != nil {
		return record.Envelope{}, Internalf("appending the rank update: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, itemID); err != nil {
		return record.Envelope{}, Internalf("recording the event sequence: %v", err)
	}
	payload.EventSeq = seq
	return envelopeOf(RecordKind, "item-"+itemID, at, payload)
}

func prevOrderedRank(r *store.Reader, excludeID, beforeRank string) (string, error) {
	rows, err := r.Query(`SELECT item_id, rank, state FROM items WHERE item_id != ? AND rank != '' AND rank < ?`, excludeID, beforeRank)
	if err != nil {
		return "", Internalf("reading item ranks: %v", err)
	}
	defer rows.Close()
	prev := ""
	for rows.Next() {
		var id, rank, state string
		if err := rows.Scan(&id, &rank, &state); err != nil {
			return "", Internalf("scanning item rank: %v", err)
		}
		if InOrder(state) && rank > prev {
			prev = rank
		}
	}
	return prev, rows.Err()
}

// RankAlphabet is the character set a rank is spelled in, listed in the order string
// comparison puts its characters: the sparse lexical rank alphabet the capacity queue
// already carries (`QUEUE_RANK_DIGITS` in pi-subagents' `src/runs/background/queue-rank.ts`,
// itself the pile's `PILE_RANK_DIGITS` in `work-control.ts`). A rank is an opaque token over
// these 36 characters compared as a plain string — there is deliberately no numeric
// priority beside it, because two orderings of one queue is how a queue ends up with an
// order nobody can explain.
//
// The alphabet is what makes a rank *sparse*: a token may be any length, so a gap between
// two ranks is what makes inserting between them cheap — `a`, then `am` between `a` and `b`
// — and no rank is renumbered to make room. Ranks are stored and compared as the strings
// they are; nothing here generates one, because the value is the caller's decision and
// this utility only refuses one it cannot order.
const RankAlphabet = "0123456789abcdefghijklmnopqrstuvwxyz"

// checkRank refuses a rank spelled outside the alphabet. The refusal is what keeps the
// store's order the alphabet's order: an uppercase letter sorts before every lowercase
// one, so a rank carrying one would take a place in the queue that no rank in the alphabet
// describes. An empty rank is not a rank at all — it is the unranked item, which sorts
// after every ranked one — so it is legal.
const validRankChars = "-" + RankAlphabet

func checkRank(itemID, rank string) error {
	for offset, character := range rank {
		if strings.ContainsRune(validRankChars, character) {
			continue
		}
		return Rejectionf("rank-alphabet", itemID,
			"rank %q carries %q at offset %d: a rank is a string over %q, the alphabet the queue's ranks are compared in",
			rank, string(character), offset, validRankChars)
	}
	return nil
}
