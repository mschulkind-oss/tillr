package holdalert

import (
	"database/sql"
	"encoding/json"
	"slices"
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

	runsOpenCommittedQuery = `SELECT object_id, COALESCE(json_extract(payload, '$.commit_sha'), '') FROM events e WHERE object_type = 'run' AND kind = ?1 AND seq =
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

// LiveCommittedRun is one running run eligible for run-committed observation.
type LiveCommittedRun struct {
	RunID     string
	ItemID    string
	LaneID    string
	Title     string
	StartedMS int64
}

// CommittedSnapshot holds the store state needed to plan run-committed changes
// outside any open SQLite transaction.
type CommittedSnapshot struct {
	Live []LiveCommittedRun
	Open map[string]string
}

// ReadCommittedSnapshot reads live committing runs and currently open
// drain.run-committed alerts in a single short read transaction so callers can
// run git worktree probes after closing the SQLite read handle.
func ReadCommittedSnapshot(r *store.Reader) (CommittedSnapshot, error) {
	rows, err := r.Query(`SELECT r.run_id, COALESCE(r.item_id, ''), COALESCE(r.lane_id, ''), COALESCE(i.title, r.item_id, ''), COALESCE(r.started_at, 0), COALESCE(r.seat, '')
FROM runs r LEFT JOIN items i ON i.item_id = r.item_id WHERE r.state = 'running'`)
	if err != nil {
		return CommittedSnapshot{}, err
	}
	var live []LiveCommittedRun
	for rows.Next() {
		var x LiveCommittedRun
		var seat string
		if err := rows.Scan(&x.RunID, &x.ItemID, &x.LaneID, &x.Title, &x.StartedMS, &seat); err != nil {
			rows.Close()
			return CommittedSnapshot{}, err
		}
		if x.RunID == "" || x.LaneID == "" || nonCommittingSeats[seat] {
			continue
		}
		live = append(live, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return CommittedSnapshot{}, err
	}

	open := map[string]string{}
	openRows, err := r.Query(runsOpenCommittedQuery, RunCommittedKind, RunCommittedClearedKind)
	if err != nil {
		return CommittedSnapshot{}, err
	}
	defer openRows.Close()
	for openRows.Next() {
		var runID, sha string
		if err := openRows.Scan(&runID, &sha); err != nil {
			return CommittedSnapshot{}, err
		}
		open[runID] = sha
	}
	if err := openRows.Err(); err != nil {
		return CommittedSnapshot{}, err
	}
	return CommittedSnapshot{Live: live, Open: open}, nil
}

// PlanCommittedSnapshot inspects live runs' lane worktrees against a previously
// read CommittedSnapshot without holding any SQLite transaction open.
func PlanCommittedSnapshot(snap CommittedSnapshot, inspectLane func(laneID string) (LaneCommitState, error), at time.Time) []CommittedChange {
	var changes []CommittedChange
	active := map[string]bool{}
	for _, x := range snap.Live {
		st, err := inspectLane(x.LaneID)
		if err != nil {
			continue
		}
		if st.HeadSHA != "" && st.BaseSHA != "" && st.HeadSHA != st.BaseSHA && st.Clean && !st.CommitAt.IsZero() {
			active[x.RunID] = true
			openSHA, open := snap.Open[x.RunID]
			if !open || openSHA != st.HeadSHA {
				// A commit left by an earlier run is not this run's idle time: the
				// clock starts no earlier than the run itself (a1's hour-old commit
				// opened an alert 40 seconds into a2).
				since := st.CommitAt.UTC()
				if x.StartedMS > 0 {
					if started := time.UnixMilli(x.StartedMS).UTC(); started.After(since) {
						since = started
					}
				}
				changes = append(changes, CommittedChange{
					RunID:     x.RunID,
					ItemID:    x.ItemID,
					ItemTitle: x.Title,
					LaneID:    x.LaneID,
					CommitSHA: st.HeadSHA,
					Since:     since,
				})
			}
		}
	}

	var toClear []string
	for runID := range snap.Open {
		if !active[runID] {
			toClear = append(toClear, runID)
		}
	}
	slices.Sort(toClear)
	for _, runID := range toClear {
		changes = append(changes, CommittedChange{RunID: runID, Clear: true})
	}
	return changes
}

// PlanCommitted inspects live runs' lane worktrees and answers the drain.run-committed
// and drain.run-committed-cleared events to record.
func PlanCommitted(r *store.Reader, inspectLane func(laneID string) (LaneCommitState, error), at time.Time) ([]CommittedChange, error) {
	snap, err := ReadCommittedSnapshot(r)
	if err != nil {
		return nil, err
	}
	return PlanCommittedSnapshot(snap, inspectLane, at), nil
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
