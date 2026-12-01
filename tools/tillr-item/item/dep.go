package item

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// SetDeps adds and removes blocked_by edges on an existing item without rewriting
// other fields or changing its rank/place. Unchanged dependencies append no event.
func SetDeps(ctx context.Context, tx *store.Tx, itemID string, add, remove []string, at time.Time) (record.Envelope, error) {
	return SetTypedDeps(ctx, tx, itemID, add, nil, remove, at)
}

// SetTypedDeps adds blocked_by or ordering-only after edges and removes any scheduling
// edges on an existing item without rewriting other fields or changing its rank/place.
// Unchanged dependencies append no event.
func SetTypedDeps(ctx context.Context, tx *store.Tx, itemID string, addBlockedBy, addAfter, remove []string, at time.Time) (record.Envelope, error) {
	if itemID == "" {
		return record.Envelope{}, Usagef("an item dep write needs an item_id")
	}
	payload, storedAt, err := readStoredItem(tx.Reader(), itemID)
	if err != nil {
		return record.Envelope{}, err
	}
	normAddBlockedBy := make([]string, 0, len(addBlockedBy))
	addBlockedSet := make(map[string]bool, len(addBlockedBy))
	for _, target := range addBlockedBy {
		target = strings.TrimSpace(target)
		if target == "" {
			return record.Envelope{}, Rejectionf("edge-target-missing", itemID, "item %q dependency target must not be empty", itemID)
		}
		if target == itemID {
			return record.Envelope{}, Rejectionf("edge-self", itemID, "item %q cannot be blocked by itself", itemID)
		}
		exists, err := itemExists(ctx, tx.Reader(), target)
		if err != nil {
			return record.Envelope{}, err
		}
		if !exists {
			return record.Envelope{}, Rejectionf("edge-target-missing", itemID, "item %q is blocked by %q, which does not exist", itemID, target)
		}
		normAddBlockedBy = append(normAddBlockedBy, target)
		addBlockedSet[target] = true
	}
	normAddAfter := make([]string, 0, len(addAfter))
	for _, target := range addAfter {
		target = strings.TrimSpace(target)
		if target == "" {
			return record.Envelope{}, Rejectionf("edge-target-missing", itemID, "item %q dependency target must not be empty", itemID)
		}
		if target == itemID {
			return record.Envelope{}, Rejectionf("edge-self", itemID, "item %q cannot run after itself", itemID)
		}
		if addBlockedSet[target] {
			return record.Envelope{}, Rejectionf("edge-overlap", itemID, "item %q cannot add %q as both blocked_by and after", itemID, target)
		}
		exists, err := itemExists(ctx, tx.Reader(), target)
		if err != nil {
			return record.Envelope{}, err
		}
		if !exists {
			return record.Envelope{}, Rejectionf("edge-target-missing", itemID, "item %q runs after %q, which does not exist", itemID, target)
		}
		normAddAfter = append(normAddAfter, target)
	}
	normRemove := make([]string, 0, len(remove))
	for _, target := range remove {
		target = strings.TrimSpace(target)
		if target == "" {
			return record.Envelope{}, Rejectionf("edge-target-missing", itemID, "item %q dependency target must not be empty", itemID)
		}
		exists, err := itemExists(ctx, tx.Reader(), target)
		if err != nil {
			return record.Envelope{}, err
		}
		if !exists {
			return record.Envelope{}, Rejectionf("edge-target-missing", itemID, "item %q cannot remove dependency %q, which does not exist", itemID, target)
		}
		normRemove = append(normRemove, target)
	}

	blockedDeps := make(map[string]bool, len(payload.BlockedBy)+len(normAddBlockedBy))
	for _, existing := range payload.BlockedBy {
		blockedDeps[existing] = true
	}
	afterDeps := make(map[string]bool, len(payload.After)+len(normAddAfter))
	for _, existing := range payload.After {
		afterDeps[existing] = true
	}
	for _, target := range normRemove {
		delete(blockedDeps, target)
		delete(afterDeps, target)
	}
	for _, target := range normAddBlockedBy {
		delete(afterDeps, target)
		blockedDeps[target] = true
	}
	for _, target := range normAddAfter {
		delete(blockedDeps, target)
		afterDeps[target] = true
	}
	nextBlockedBy := make([]string, 0, len(blockedDeps))
	for dep := range blockedDeps {
		nextBlockedBy = append(nextBlockedBy, dep)
	}
	slices.Sort(nextBlockedBy)
	var nextAfter []string
	if len(afterDeps) > 0 {
		nextAfter = make([]string, 0, len(afterDeps))
		for dep := range afterDeps {
			nextAfter = append(nextAfter, dep)
		}
		slices.Sort(nextAfter)
	}

	if slices.Equal(payload.BlockedBy, nextBlockedBy) && slices.Equal(payload.After, nextAfter) {
		return envelopeOf(RecordKind, "item-"+itemID, storedAt, payload)
	}
	prevBlockedSet := make(map[string]bool, len(payload.BlockedBy))
	for _, dep := range payload.BlockedBy {
		prevBlockedSet[dep] = true
	}
	addedBlockedBy := false
	for _, dep := range nextBlockedBy {
		if !prevBlockedSet[dep] {
			addedBlockedBy = true
			break
		}
	}
	payload.BlockedBy = nextBlockedBy
	payload.After = nextAfter
	if err := replaceEdges(ctx, tx, payload); err != nil {
		return record.Envelope{}, err
	}
	if _, err := tx.Exec(`UPDATE items SET updated_at = ? WHERE item_id = ?`, at.UnixMilli(), itemID); err != nil {
		return record.Envelope{}, Internalf("updating item %q dependencies: %v", itemID, err)
	}
	payload.UpdatedAt = at.UTC().Format(time.RFC3339)
	body, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding the dep update: %v", err)
	}
	seq, err := tx.Append(event.Event{Kind: UpdateKind, ObjectType: "item", ObjectID: &payload.ItemID, Payload: body, At: at})
	if err != nil {
		return record.Envelope{}, Internalf("appending the dep update: %v", err)
	}
	if _, err := tx.Exec(`UPDATE items SET event_seq = ? WHERE item_id = ?`, seq, itemID); err != nil {
		return record.Envelope{}, Internalf("recording the event sequence: %v", err)
	}
	payload.EventSeq = seq
	if addedBlockedBy {
		warning, err := depInFlightWarning(tx.Reader(), itemID)
		if err != nil {
			return record.Envelope{}, err
		}
		payload.Warning = warning
	}
	return envelopeOf(RecordKind, "item-"+itemID, at, payload)
}

func depInFlightWarning(r *store.Reader, itemID string) (string, error) {
	if runID, ok, err := findLiveRunForItem(r, itemID); err != nil {
		return "", err
	} else if ok {
		return fmt.Sprintf("warning: item %s has a live run (%s); the candidate will not be gated or landed until the blocker finishes", itemID, runID), nil
	}
	if runID, ok, err := findPendingCandidateForItem(r, itemID); err != nil {
		return "", err
	} else if ok {
		return fmt.Sprintf("warning: item %s has a recorded candidate awaiting gate or landing (%s); the candidate will not be gated or landed until the blocker finishes", itemID, runID), nil
	}
	return "", nil
}

func findLiveRunForItem(r *store.Reader, itemID string) (string, bool, error) {
	hasLanes, err := hasReaderTable(r, "lanes")
	if err != nil {
		return "", false, Internalf("checking lanes table: %v", err)
	}
	hasRuns, err := hasReaderTable(r, "runs")
	if err != nil {
		return "", false, Internalf("checking runs table: %v", err)
	}
	hasDispatches, err := hasReaderTable(r, "dispatches")
	if err != nil {
		return "", false, Internalf("checking dispatches table: %v", err)
	}

	if hasLanes {
		rows, err := r.Query(`SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased' AND run_id IS NOT NULL AND run_id != '' ORDER BY lane_id`)
		if err != nil {
			return "", false, Internalf("reading leased lanes: %v", err)
		}
		type leasedLane struct {
			laneID string
			runID  string
		}
		var leased []leasedLane
		for rows.Next() {
			var l leasedLane
			if err := rows.Scan(&l.laneID, &l.runID); err != nil {
				rows.Close()
				return "", false, Internalf("scanning leased lanes: %v", err)
			}
			leased = append(leased, l)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", false, Internalf("reading leased lanes: %v", err)
		}
		rows.Close()

		for _, l := range leased {
			if hasRuns {
				var rowItemID, rowState string
				var rowEventSeq int64
				err := r.QueryRow(`SELECT COALESCE(item_id, ''), state, event_seq FROM runs WHERE run_id = ?`, l.runID).Scan(&rowItemID, &rowState, &rowEventSeq)
				if err == nil {
					if rowItemID != itemID {
						continue
					}
					if rowState == "running" {
						return l.runID, true, nil
					}
					var resumed bool
					if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = 'run.resume' AND object_id = ? AND seq > ?)`, l.runID, rowEventSeq).Scan(&resumed); err != nil {
						return "", false, Internalf("checking run.resume for %q: %v", l.runID, err)
					}
					if resumed {
						return l.runID, true, nil
					}
					continue
				} else if !errors.Is(err, sql.ErrNoRows) {
					return "", false, Internalf("reading run %q: %v", l.runID, err)
				}
			}

			var allocPayload []byte
			err := r.QueryRow(`SELECT payload FROM events WHERE kind = 'run.allocate' AND object_type = 'lane' AND object_id = ? ORDER BY seq DESC LIMIT 1`, l.laneID).Scan(&allocPayload)
			if err == nil {
				var alloc struct {
					RunID  string `json:"run_id"`
					ItemID string `json:"item_id"`
				}
				if err := json.Unmarshal(allocPayload, &alloc); err != nil {
					return "", false, Internalf("decoding run.allocate for lane %q: %v", l.laneID, err)
				}
				if alloc.RunID == l.runID && alloc.ItemID == itemID {
					return l.runID, true, nil
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return "", false, Internalf("reading run.allocate for lane %q: %v", l.laneID, err)
			}

			if hasDispatches {
				var matched bool
				if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM dispatches WHERE run_id = ? AND item_id = ?)`, l.runID, itemID).Scan(&matched); err != nil {
					return "", false, Internalf("checking dispatches for %q: %v", l.runID, err)
				}
				if matched {
					return l.runID, true, nil
				}
			}
		}
	}

	hasReadOnly, err := hasReaderTable(r, "read_only_runs")
	if err != nil {
		return "", false, Internalf("checking read_only_runs table: %v", err)
	}
	if hasReadOnly {
		var runID string
		err := r.QueryRow(`SELECT run_id FROM read_only_runs WHERE item_id = ? AND settled = 0 ORDER BY rowid DESC LIMIT 1`, itemID).Scan(&runID)
		if err == nil && runID != "" {
			return runID, true, nil
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", false, Internalf("reading read_only_runs for %q: %v", itemID, err)
		}
	}

	if hasRuns {
		var runID string
		err := r.QueryRow(`SELECT run_id FROM runs WHERE item_id = ? AND state = 'running' ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`, itemID).Scan(&runID)
		if err == nil && runID != "" {
			return runID, true, nil
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", false, Internalf("reading running runs for %q: %v", itemID, err)
		}
	}
	return "", false, nil
}

func findPendingCandidateForItem(r *store.Reader, itemID string) (string, bool, error) {
	rows, err := r.Query(
		`SELECT seq, COALESCE(object_id, ''), payload
		   FROM events
		  WHERE kind IN ('drain.candidate', 'drain.prepared-candidate', 'drain.candidate-carried', 'drain.retirement', 'drain.gated', 'drain.judge-landed')
		    AND json_extract(payload, '$.item_id') = ?
		  ORDER BY seq DESC`,
		itemID,
	)
	if err != nil {
		return "", false, Internalf("reading candidate events for %q: %v", itemID, err)
	}
	type candEvent struct {
		seq     int64
		objID   string
		payload []byte
	}
	var cands []candEvent
	for rows.Next() {
		var c candEvent
		if err := rows.Scan(&c.seq, &c.objID, &c.payload); err != nil {
			rows.Close()
			return "", false, Internalf("scanning candidate events for %q: %v", itemID, err)
		}
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", false, Internalf("reading candidate events for %q: %v", itemID, err)
	}
	rows.Close()

	hasLandings, err := hasReaderTable(r, "landings")
	if err != nil {
		return "", false, Internalf("checking landings table: %v", err)
	}

	seenRun := make(map[string]bool, len(cands))
	for _, c := range cands {
		runID := c.objID
		if runID == "" {
			var p struct {
				RunID string `json:"run_id"`
			}
			if err := json.Unmarshal(c.payload, &p); err == nil {
				runID = p.RunID
			}
		}
		if runID == "" || seenRun[runID] {
			continue
		}
		seenRun[runID] = true

		var closedByEvent bool
		if err := r.QueryRow(
			`SELECT EXISTS(
			   SELECT 1 FROM events
			    WHERE kind IN ('drain.examined', 'drain.candidate-superseded', 'drain.candidate-discarded')
			      AND object_id = ?
			      AND seq > ?
			 )`,
			runID, c.seq,
		).Scan(&closedByEvent); err != nil {
			return "", false, Internalf("checking candidate settlement for %q: %v", runID, err)
		}
		if closedByEvent {
			continue
		}

		var landedEvent bool
		if err := r.QueryRow(
			`SELECT EXISTS(
			   SELECT 1 FROM events
			    WHERE kind = 'land.landing'
			      AND json_extract(payload, '$.run_id') = ?
			      AND json_extract(payload, '$.result') = 'landed'
			 )`,
			runID,
		).Scan(&landedEvent); err != nil {
			return "", false, Internalf("checking land.landing for %q: %v", runID, err)
		}
		if landedEvent {
			continue
		}

		if hasLandings {
			var landedRow bool
			if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM landings WHERE run_id = ? AND result = 'landed')`, runID).Scan(&landedRow); err != nil {
				return "", false, Internalf("checking landings for %q: %v", runID, err)
			}
			if landedRow {
				continue
			}
		}

		return runID, true, nil
	}
	return "", false, nil
}
