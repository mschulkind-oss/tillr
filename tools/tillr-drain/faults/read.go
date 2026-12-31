// Package faults reads item-local holds without registering writer schemas.
package faults

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	HeldKind           = "drain.item-fault"
	ClearedKind        = "drain.item-fault-cleared"
	VerifyTriageReason = "verify-triage"
	StageFailedReason  = "stage-failed"
)

// Hold is a durable refusal to advance one item, not a verdict against its code.
// Clearing permits another examination; it does not spend another model attempt.
type Hold struct {
	ItemID           string `json:"item_id"`
	RunID            string `json:"run_id,omitempty"`
	LaneID           string `json:"lane_id,omitempty"`
	HeadSHA          string `json:"head_sha,omitempty"`
	WorkerHeadSHA    string `json:"worker_head_sha,omitempty"`
	Reason           string `json:"reason"`
	Detail           string `json:"detail"`
	GateDigest       string `json:"gate_digest,omitempty"`
	RetryAck         string `json:"retry_ack,omitempty"`
	RepeatConflictID string `json:"repeat_conflict_id,omitempty"`
	// Clearing fact (design §5.4): ClearKind is "check-and-commit", "item" or "none"; empty
	// on a hold recorded before it was declared. ClearChecks is comma-joined check IDs,
	// ClearCommit the commit the check must contain, ClearItem the item that must land.
	ClearKind   string `json:"clear_kind,omitempty"`
	ClearChecks string `json:"clear_checks,omitempty"`
	ClearCommit string `json:"clear_commit,omitempty"`
	ClearItem   string `json:"clear_item,omitempty"`
	// AdmissionError is the last failed investigation admission for an item fault the drain
	// could not link. Tillr drain why shows it, including whether the episode exhausted.
	AdmissionError string `json:"admission_error,omitempty"`
	AtMS           int64  `json:"-"`
	Seq            int64  `json:"-"`
}

// Read also reads historical boundary convictions. An old store needs no new
// write before a restart can hold the convicted item or show its evidence.
func Read(r *store.Reader) (map[string]Hold, error) {
	if r == nil {
		return map[string]Hold{}, nil
	}
	if projected, current, err := readProjected(r, nil, nil, false); err != nil {
		return nil, err
	} else if current {
		return projected, nil
	}
	return readCached(r)
}

// ReadForItems reads faults and boundary convictions scoped to itemIDs and runIDs via events_by_object
// and historical dirty boundary.check events via events_boundary_dirty.
func ReadForItems(r *store.Reader, itemIDs, runIDs []string) (map[string]Hold, error) {
	if len(itemIDs) == 0 && len(runIDs) == 0 {
		return map[string]Hold{}, nil
	}
	return readScopedHolds(r, itemIDs, runIDs)
}

// readScopedHoldsUncached answers the scoped holds from the projection, or from the scoped
// event log when the projection is behind the event head.
func readScopedHoldsUncached(r *store.Reader, itemIDs, runIDs []string) (map[string]Hold, error) {
	if projected, current, err := readProjected(r, itemIDs, runIDs, true); err != nil {
		return nil, err
	} else if current {
		return projected, nil
	}
	objectIDs := make([]string, 0, len(itemIDs)+len(runIDs))
	objectIDs = append(objectIDs, itemIDs...)
	objectIDs = append(objectIDs, runIDs...)
	events, err := r.EventsForObjects(0, objectIDs, HeldKind, ClearedKind)
	if err != nil {
		return nil, err
	}
	dirtyEvents, err := readDirtyBoundaryChecks(r, 0)
	if err != nil {
		return nil, err
	}
	events = append(events, dirtyEvents...)
	if len(events) == 0 {
		return map[string]Hold{}, nil
	}
	sort.Slice(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })
	byItem := map[string]map[string]Hold{}
	if err := Fold(r, 0, byItem, events); err != nil {
		return nil, err
	}
	resolved := Resolve(byItem)
	if len(itemIDs) == 0 {
		return resolved, nil
	}
	wanted := make(map[string]bool, len(itemIDs))
	for _, id := range itemIDs {
		wanted[id] = true
	}
	for id := range resolved {
		if !wanted[id] {
			delete(resolved, id)
		}
	}
	return resolved, nil
}

// readProjected answers faults from the incrementally maintained active_item_faults projection.
// The projection hook advances with events in the same write transaction, so this is current for
// writable readers as well as read-only readers and never folds completed history. A store written
// by a process that did not link the projection can be temporarily behind; in that case current is
// false and callers retain the event-log fallback.
func readProjected(r *store.Reader, itemIDs, runIDs []string, scoped bool) (map[string]Hold, bool, error) {
	// The legacy event path batches object IDs below SQLite's variable limit. Keep that
	// behavior by declining the projection path for an unusually large scope.
	if scoped && len(itemIDs)+len(runIDs) > 800 {
		return nil, false, nil
	}
	var eventHead, projectedHead int64
	if err := r.QueryRow(`SELECT
  COALESCE((SELECT MAX(seq) FROM events), 0),
  COALESCE(CAST((SELECT value FROM meta WHERE key = 'projection_head_seq') AS INTEGER), 0)`).
		Scan(&eventHead, &projectedHead); err != nil {
		return nil, false, err
	}
	if projectedHead != eventHead {
		return nil, false, nil
	}

	query := `SELECT f.item_id, f.reason, f.seq, f.run_id, f.lane_id, f.head_sha, f.detail,
  e.ts, e.kind, e.payload
FROM active_item_faults f
JOIN events e ON e.seq = f.seq`
	args := []any{}
	if scoped {
		clauses := make([]string, 0, 2)
		if len(itemIDs) > 0 {
			clauses = append(clauses, `f.item_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")+`)`)
			for _, id := range itemIDs {
				args = append(args, id)
			}
		}
		if len(runIDs) > 0 {
			clauses = append(clauses, `f.run_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(runIDs)), ",")+`)`)
			for _, id := range runIDs {
				args = append(args, id)
			}
		}
		query += ` WHERE ` + strings.Join(clauses, " OR ")
	}
	rows, err := r.Query(query, args...)
	if err != nil {
		if strings.Contains(err.Error(), "no such table: active_item_faults") {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer rows.Close()

	byItem := map[string]map[string]Hold{}
	for rows.Next() {
		var itemID, reason, runID, laneID, headSHA, detail, kind, payload string
		var seq, ts int64
		if err := rows.Scan(&itemID, &reason, &seq, &runID, &laneID, &headSHA, &detail, &ts, &kind, &payload); err != nil {
			return nil, false, err
		}
		var hold Hold
		switch kind {
		case HeldKind:
			if err := json.Unmarshal([]byte(payload), &hold); err != nil {
				return nil, false, err
			}
		case "boundary.check":
			var check struct {
				Runs []Hold `json:"runs"`
			}
			if err := json.Unmarshal([]byte(payload), &check); err != nil {
				return nil, false, err
			}
			found := false
			for _, candidate := range check.Runs {
				if candidate.ItemID == itemID && (runID == "" || candidate.RunID == runID) {
					hold, found = candidate, true
					break
				}
			}
			if !found {
				return nil, false, fmt.Errorf("faults: active projection event %d no longer contains %s/%s", seq, itemID, reason)
			}
			hold.ItemID, hold.RunID, hold.LaneID, hold.HeadSHA = itemID, runID, laneID, headSHA
			hold.Reason, hold.Detail = reason, detail
		default:
			return nil, false, fmt.Errorf("faults: active projection event %d has kind %q", seq, kind)
		}
		hold.Seq = seq
		hold.AtMS = ts
		if byItem[itemID] == nil {
			byItem[itemID] = map[string]Hold{}
		}
		byItem[itemID][reason] = hold
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return Resolve(byItem), true, nil
}

const (
	dirtyBoundarySelect    = `SELECT seq, ts, kind, COALESCE(object_type, ''), object_id, revision, payload FROM events`
	dirtyBoundaryPredicate = ` WHERE kind = 'boundary.check' AND json_valid(payload) AND json_extract(payload, '$.clean') = 0`
	dirtyBoundaryWhere     = dirtyBoundaryPredicate + ` AND seq > ? ORDER BY seq`
	dirtyBoundaryIndexHint = ` INDEXED BY events_boundary_dirty`
)

// SQLite otherwise prefers the general kind/seq index, scanning clean checks.
// A pre-migration store falls back to the same query without the optional index.
func readDirtyBoundaryChecks(r *store.Reader, since int64) ([]event.Event, error) {
	rows, err := r.Query(dirtyBoundarySelect+dirtyBoundaryIndexHint+dirtyBoundaryPredicate+` AND seq > ? ORDER BY seq`, since)
	if err != nil && strings.Contains(err.Error(), "no such index: events_boundary_dirty") {
		rows, err = r.Query(dirtyBoundarySelect+dirtyBoundaryPredicate+` AND seq > ? ORDER BY seq`, since)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []event.Event
	for rows.Next() {
		var e event.Event
		var ts int64
		var objID sql.NullString
		var rev sql.NullInt64
		var payload string
		if err := rows.Scan(&e.Seq, &ts, &e.Kind, &e.ObjectType, &objID, &rev, &payload); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(ts).UTC()
		if objID.Valid {
			v := objID.String
			e.ObjectID = &v
		}
		if rev.Valid {
			v := rev.Int64
			e.Revision = &v
		}
		e.Payload = json.RawMessage(payload)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Fold extends per-item, per-reason state with ordered events. With no supplied
// events, read only the relevant kinds after seq, not the whole log.
func Fold(r *store.Reader, seq int64, byItem map[string]map[string]Hold, events []event.Event) error {
	if events == nil {
		var err error
		events, err = r.EventsOfKind(seq, HeldKind, ClearedKind)
		if err != nil {
			return err
		}
		dirtyEvents, err := readDirtyBoundaryChecks(r, seq)
		if err != nil {
			return err
		}
		if len(dirtyEvents) > 0 {
			events = append(events, dirtyEvents...)
			sort.Slice(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })
		}
	}
	put := func(f Hold) {
		if byItem[f.ItemID] == nil {
			byItem[f.ItemID] = map[string]Hold{}
		}
		byItem[f.ItemID][f.Reason] = f
	}
	for _, e := range events {
		switch e.Kind {
		case HeldKind:
			var f Hold
			if err := json.Unmarshal(e.Payload, &f); err != nil {
				return err
			}
			f.AtMS = e.At.UnixMilli()
			f.Seq = e.Seq
			put(f)
		case "boundary.check":
			var c struct {
				Clean          bool   `json:"clean"`
				Runs           []Hold `json:"runs"`
				FirstViolation *struct {
					Kind   string `json:"kind"`
					Target string `json:"target"`
					Detail string `json:"detail"`
				} `json:"first_violation"`
			}
			if err := json.Unmarshal(e.Payload, &c); err != nil {
				return err
			}
			if c.Clean {
				continue
			}
			detail := "stored boundary conviction"
			if c.FirstViolation != nil {
				detail = c.FirstViolation.Kind + ": " + c.FirstViolation.Target + ": " + c.FirstViolation.Detail
			}
			for _, ref := range c.Runs {
				ref.Reason, ref.Detail, ref.AtMS, ref.Seq = "host-boundary-violation", detail, e.At.UnixMilli(), e.Seq
				put(ref)
			}
		case ClearedKind:
			var cleared Hold
			if err := json.Unmarshal(e.Payload, &cleared); err != nil {
				return err
			}
			if e.ObjectID != nil {
				delete(byItem[*e.ObjectID], cleared.Reason)
			}
		}
	}
	return nil
}

// Resolve selects the newest active hold for each item.
func Resolve(byItem map[string]map[string]Hold) map[string]Hold {
	holds := map[string]Hold{}
	for itemID, reasons := range byItem {
		for _, f := range reasons {
			if f.Seq > holds[itemID].Seq {
				holds[itemID] = f
			}
		}
	}
	return holds
}

const (
	clearFault             = "tillr drain clear-fault"
	stageRetryPlaceholder  = "tillr drain retry naming the held run"
	RunReleaseFailedReason = "run-release-failed"
)

// CompleteMover binds a rule's trailing clear-fault instruction (and stage-failed
// retry instruction when a run id is held) to this hold, preserving the repair
// instruction and leaving other movers alone.
func (f Hold) CompleteMover(mover, storePath string) string {
	if f.Reason == StageFailedReason && strings.Contains(mover, stageRetryPlaceholder) {
		if f.RunID != "" {
			mover = strings.Replace(mover, stageRetryPlaceholder, StageRetryCommand(storePath, f.ItemID, f.RunID), 1)
		} else {
			mover = strings.Replace(mover, stageRetryPlaceholder+" or ", "", 1)
		}
	}
	if repair, ok := strings.CutSuffix(mover, clearFault); ok {
		return repair + f.ClearCommand(storePath)
	}
	return mover
}

// StageRetryCommand names the unstarted run held by a stage-failed fault.
func StageRetryCommand(storePath, itemID, runID string) string {
	return fmt.Sprintf("tillr drain retry --store %s --item %s --run %s --by <who> --why <reason> --now \"$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)\"",
		storeArgument(storePath), quote(itemID), quote(runID))
}

// ClearCommand names the store and the precise evidence identity, preventing a
// stale waiting display from silently clearing a newer conviction.
func (f Hold) ClearCommand(storePath string) string {
	if f.Reason == VerifyTriageReason {
		return "operator; " + VerifyTriageCommand(storePath, f.ItemID, f.RunID, f.RetryAck)
	}
	if f.Reason == RunReleaseFailedReason && f.RunID != "" {
		return "operator; " + StageRetryCommand(storePath, f.ItemID, f.RunID)
	}
	return fmt.Sprintf("%s --store %s --item %s --fault %s", clearFault, storeArgument(storePath), quote(f.ItemID), strconv.FormatInt(f.Seq, 10))
}

// VerifyTriageCommand names the held run, not a fault sequence. Only a
// retry authorization of that run can release the hold.
func VerifyTriageCommand(storePath, itemID, runID, ack string) string {
	cmd := fmt.Sprintf("tillr drain retry --item %s --run %s --by <who> --why <reason>", itemID, runID)
	if ack != "" {
		cmd += " --acknowledge " + ack
	}
	return cmd + fmt.Sprintf(" --store %s --now \"$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)\"", storeArgument(storePath))
}

func storeArgument(path string) string {
	if path == "" {
		return "<path>"
	}
	return quote(path)
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
