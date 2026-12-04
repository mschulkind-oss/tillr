package holdalert

import (
	"database/sql"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// RunCommittedKind is appended when a live run's lane has its own commit and a clean
	// worktree, with Since set to the later of the commit's timestamp and the run's start.
	RunCommittedKind = "drain.run-committed"
	// RunCommittedClearedKind is appended when that stops holding (new commit, dirty
	// worktree, or the run is no longer running).
	RunCommittedClearedKind = "drain.run-committed-cleared"

	// CommittedGrace is how long a live run may sit on a clean commit with no new commit
	// before tillr-watch alerts and tillr drain why reports run-committed-not-ended.
	CommittedGrace = 15 * time.Minute

	runsOpenCommittedQuery = `SELECT object_id FROM events e WHERE object_type = 'run' AND kind = ?1 AND seq =
(SELECT max(seq) FROM events WHERE object_type = 'run' AND object_id = e.object_id AND kind IN (?1, ?2))`
)

func init() {
	for _, kind := range []string{RunCommittedKind, RunCommittedClearedKind} {
		if err := event.Register(kind, "drain"); err != nil {
			panic(err)
		}
	}
}

// nonCommittingSeats are the seats that read or judge a lane's commit and never make one,
// so a clean commit under them is the build's, not a run that failed to end. A verify run
// on such a lane ran 32 minutes and was alerted at 15.
var nonCommittingSeats = map[string]bool{
	"verify": true, "review": true, "scout": true, "test-run": true, "classify": true,
}

// LaneCommitState is the git state of a live run's lane worktree.
type LaneCommitState struct {
	BaseSHA  string
	HeadSHA  string
	Clean    bool
	CommitAt time.Time
}

// CommittedChange is one drain.run-committed or drain.run-committed-cleared event to record.
type CommittedChange struct {
	RunID     string
	ItemID    string
	ItemTitle string
	LaneID    string
	CommitSHA string
	Since     time.Time
	Clear     bool
}

type committedPayload struct {
	RunID     string `json:"run_id"`
	ItemID    string `json:"item_id,omitempty"`
	ItemTitle string `json:"item_title,omitempty"`
	LaneID    string `json:"lane_id,omitempty"`
	CommitSHA string `json:"commit_sha,omitempty"`
	Since     string `json:"since,omitempty"`
}

// PlanCommitted inspects live runs' lane worktrees and answers the drain.run-committed
// and drain.run-committed-cleared events to record.
func PlanCommitted(r *store.Reader, inspectLane func(laneID string) (LaneCommitState, error), at time.Time) ([]CommittedChange, error) {
	rows, err := r.Query(`SELECT r.run_id, COALESCE(r.item_id, ''), COALESCE(r.lane_id, ''), COALESCE(i.title, r.item_id, ''), COALESCE(r.started_at, 0), COALESCE(r.seat, '')
FROM runs r LEFT JOIN items i ON i.item_id = r.item_id WHERE r.state = 'running'`)
	if err != nil {
		return nil, err
	}
	type liveRow struct {
		runID, itemID, laneID, title string
		seat                         string
		startedMS                    int64
	}
	var live []liveRow
	for rows.Next() {
		var x liveRow
		if err := rows.Scan(&x.runID, &x.itemID, &x.laneID, &x.title, &x.startedMS, &x.seat); err != nil {
			rows.Close()
			return nil, err
		}
		live = append(live, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}

	var changes []CommittedChange
	active := map[string]bool{}
	for _, x := range live {
		if x.runID == "" || x.laneID == "" || nonCommittingSeats[x.seat] {
			continue
		}
		st, err := inspectLane(x.laneID)
		if err != nil {
			continue
		}
		if st.HeadSHA != "" && st.BaseSHA != "" && st.HeadSHA != st.BaseSHA && st.Clean && !st.CommitAt.IsZero() {
			active[x.runID] = true
			open, openSHA, err := openCommitted(r, x.runID)
			if err != nil {
				return nil, err
			}
			if !open || openSHA != st.HeadSHA {
				// A commit left by an earlier run is not this run's idle time: the
				// clock starts no earlier than the run itself (a1's hour-old commit
				// opened an alert 40 seconds into a2).
				since := st.CommitAt.UTC()
				if x.startedMS > 0 {
					if started := time.UnixMilli(x.startedMS).UTC(); started.After(since) {
						since = started
					}
				}
				changes = append(changes, CommittedChange{
					RunID:     x.runID,
					ItemID:    x.itemID,
					ItemTitle: x.title,
					LaneID:    x.laneID,
					CommitSHA: st.HeadSHA,
					Since:     since,
				})
			}
		}
	}

	openRows, err := r.Query(runsOpenCommittedQuery, RunCommittedKind, RunCommittedClearedKind)
	if err != nil {
		return nil, err
	}
	defer openRows.Close()
	for openRows.Next() {
		var runID string
		if err := openRows.Scan(&runID); err != nil {
			return nil, err
		}
		if !active[runID] {
			changes = append(changes, CommittedChange{RunID: runID, Clear: true})
		}
	}
	return changes, openRows.Err()
}

// ApplyCommitted records committed changes inside one write, skipping any whose state moved since PlanCommitted.
func ApplyCommitted(tx *store.Tx, changes []CommittedChange, at time.Time) error {
	for _, c := range changes {
		open, openSHA, err := openCommitted(tx.Reader(), c.RunID)
		if err != nil {
			return err
		}
		if c.Clear {
			if !open {
				continue
			}
		} else if open && openSHA == c.CommitSHA {
			continue
		}
		kind := RunCommittedKind
		eventAt := c.Since.UTC()
		if eventAt.IsZero() {
			eventAt = at.UTC()
		}
		p := committedPayload{
			RunID:     c.RunID,
			ItemID:    c.ItemID,
			ItemTitle: c.ItemTitle,
			LaneID:    c.LaneID,
			CommitSHA: c.CommitSHA,
			Since:     eventAt.Format(time.RFC3339),
		}
		if c.Clear {
			kind = RunCommittedClearedKind
			eventAt = at.UTC()
			p = committedPayload{RunID: c.RunID}
		}
		body, err := json.Marshal(p)
		if err != nil {
			return err
		}
		id := c.RunID
		if _, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &id, Payload: body, At: eventAt}); err != nil {
			return err
		}
	}
	return nil
}

func openCommitted(q reader, runID string) (bool, string, error) {
	var kind, sha string
	err := q.QueryRow(`SELECT kind, COALESCE(json_extract(payload, '$.commit_sha'), '') FROM events
WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
		runID, RunCommittedKind, RunCommittedClearedKind).Scan(&kind, &sha)
	if err == sql.ErrNoRows {
		return false, "", nil
	}
	return kind == RunCommittedKind, sha, err
}
