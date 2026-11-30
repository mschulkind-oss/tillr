package holdalert

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// RunningWithoutRunKind is appended when an item the drain still counts as running has
	// no live run past RunningGrace.
	RunningWithoutRunKind = "drain.running-without-run"
	// RunningClearedKind is appended when that stops holding.
	RunningClearedKind = "drain.running-without-run-cleared"

	// RunningGrace is how long an item's last run must have been gone before the item
	// opens. A run being claimed and launched, or reclaimed and replanned, settles within
	// a pass or two (seconds); five minutes is far past that and far short of the 100
	// minutes the 2026-11-28 case went unnoticed.
	RunningGrace = 5 * time.Minute

	reasonRunLive  = "run-live" // drainmodel.ReasonRunLive
	laneKeptKind   = "drain.lane-kept"
	laneFreedKind  = "drain.lane-released"
	runStateNone   = "no-run-record"
	runStateEnded  = "ended"
	itemsOpenQuery = `SELECT object_id FROM events e WHERE object_type = 'item' AND kind = ?1 AND seq =
(SELECT max(seq) FROM events WHERE object_type = 'item' AND object_id = e.object_id AND kind IN (?1, ?2))`
)

func init() {
	for _, kind := range []string{RunningWithoutRunKind, RunningClearedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

// Change is one event Sweep wants recorded.
type Change struct {
	ItemID string
	RunID  string
	State  string
	Since  time.Time
	Clear  bool
}

type reader interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

type candidate struct {
	itemID, runID, state string
	since                time.Time
}

// Plan answers the events to record. An item is running with no live run when its latest
// decision is the run-live hold, its latest run is not in live() (the run ids with a marked
// process, read once and only when an item otherwise qualifies), that run has no runs row or a terminal one, and it has been gone for grace.
// A run row still open belongs to the orphan reaper and never opens. Items already
// alerted by drain-item-fault, drain-obstacle-hold or drain-lane-kept, and items for
// which ended answers true, are left to those. An item with an open event that no longer
// qualifies gets a clearing change.
func Plan(r *store.Reader, live func() (map[string]bool, error), ended func(*store.Reader, string) (bool, error), at time.Time, grace time.Duration) ([]Change, error) {
	rows, err := r.Query(`SELECT d.item_id,
 COALESCE((SELECT x.run_id FROM dispatches x WHERE x.item_id = d.item_id AND x.run_id IS NOT NULL ORDER BY x.rowid DESC LIMIT 1), ''),
 COALESCE((SELECT x.dispatched_at FROM dispatches x WHERE x.item_id = d.item_id AND x.run_id IS NOT NULL ORDER BY x.rowid DESC LIMIT 1), 0)
FROM dispatches d WHERE d.action = 'hold' AND d.reason = ? AND d.rowid =
 (SELECT max(rowid) FROM dispatches WHERE item_id = d.item_id)`, reasonRunLive)
	if err != nil {
		return nil, err
	}
	type row struct {
		item, run string
		claimedMS int64
	}
	var running []row
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.item, &x.run, &x.claimedMS); err != nil {
			rows.Close()
			return nil, err
		}
		running = append(running, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var changes []Change
	var liveRuns map[string]bool
	flagged := map[string]bool{}
	for _, x := range running {
		if x.run == "" {
			continue
		}
		state, since := runStateNone, time.UnixMilli(x.claimedMS)
		var runState string
		var finishedMS int64
		switch err := r.QueryRow(`SELECT state, finished_at FROM runs WHERE run_id = ?`, x.run).Scan(&runState, &finishedMS); err {
		case nil:
			if runState != "exited" && runState != "failed-to-start" && runState != "timed-out" {
				continue
			}
			state, since = runStateEnded, time.UnixMilli(finishedMS)
		case sql.ErrNoRows:
		default:
			return nil, err
		}
		if at.Sub(since) < grace {
			continue
		}
		if liveRuns == nil {
			if liveRuns, err = live(); err != nil {
				return nil, err
			}
		}
		if liveRuns[x.run] {
			continue
		}
		if done, err := ended(r, x.item); err != nil || done {
			if err != nil {
				return nil, err
			}
			continue
		}
		if cov, err := covered(r, x.item); err != nil || cov {
			if err != nil {
				return nil, err
			}
			continue
		}
		if kept, err := laneKept(r, x.item); err != nil || kept {
			if err != nil {
				return nil, err
			}
			continue
		}
		flagged[x.item] = true
		if open, _, err := openRunning(r, x.item); err != nil {
			return nil, err
		} else if !open {
			changes = append(changes, Change{ItemID: x.item, RunID: x.run, State: state, Since: since})
		}
	}
	open, err := r.Query(itemsOpenQuery, RunningWithoutRunKind, RunningClearedKind)
	if err != nil {
		return nil, err
	}
	defer open.Close()
	for open.Next() {
		var id string
		if err := open.Scan(&id); err != nil {
			return nil, err
		}
		if !flagged[id] {
			changes = append(changes, Change{ItemID: id, Clear: true})
		}
	}
	return changes, open.Err()
}

type runningPayload struct {
	ItemID string `json:"item_id"`
	RunID  string `json:"run_id,omitempty"`
	State  string `json:"run_state,omitempty"`
	Since  string `json:"since,omitempty"`
	Grace  string `json:"grace,omitempty"`
}

// Apply records changes inside one write, skipping any whose state moved since Plan.
func Apply(tx *store.Tx, changes []Change, at time.Time) error {
	for _, c := range changes {
		open, _, err := openRunning(tx.Reader(), c.ItemID)
		if err != nil {
			return err
		}
		if c.Clear != open {
			continue
		}
		kind, p := RunningWithoutRunKind, runningPayload{ItemID: c.ItemID, RunID: c.RunID, State: c.State, Since: c.Since.UTC().Format(time.RFC3339), Grace: RunningGrace.String()}
		if c.Clear {
			kind, p = RunningClearedKind, runningPayload{ItemID: c.ItemID}
		}
		body, err := json.Marshal(p)
		if err != nil {
			return err
		}
		id := c.ItemID
		if _, err := tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &id, Payload: body, At: at.UTC()}); err != nil {
			return err
		}
	}
	return nil
}

func openRunning(q reader, itemID string) (bool, string, error) {
	var kind string
	err := q.QueryRow(`SELECT kind FROM events WHERE object_type = 'item' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
		itemID, RunningWithoutRunKind, RunningClearedKind).Scan(&kind)
	if err == sql.ErrNoRows {
		return false, "", nil
	}
	return kind == RunningWithoutRunKind, kind, err
}

// laneKept reports whether the item's latest drain.lane-kept names a lane not released
// since: drain-lane-kept alerts on that.
func laneKept(q reader, itemID string) (bool, error) {
	var seq int64
	var lane sql.NullString
	err := q.QueryRow(`SELECT seq, COALESCE(json_extract(payload,'$.lane_id'), json_extract(payload,'$.candidate.lane_id')) FROM events
WHERE kind = ? AND json_extract(payload,'$.item_id') = ? ORDER BY seq DESC LIMIT 1`, laneKeptKind, itemID).Scan(&seq, &lane)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var n int
	err = q.QueryRow(`SELECT count(*) FROM events WHERE seq > ? AND json_extract(payload,'$.lane_id') = ? AND (kind = ? OR (kind = 'run.release' AND json_extract(payload,'$.result') = 'released'))`, seq, lane.String, laneFreedKind).Scan(&n)
	return n == 0, err
}
