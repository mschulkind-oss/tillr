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

	runsOpenCommittedQuery = `SELECT object_id, COALESCE(json_extract(payload, '$.commit_sha'), ''), ts FROM events e WHERE object_type = 'run' AND kind = ?1 AND seq =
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

const (
	// offerCheckKind and endingCallFailedKind are the tillr-run events a worker's in-session
	// land refusals record.
	offerCheckKind       = "run.offer-check"
	endingCallFailedKind = "run.ending-call-failed"
)

// LiveCommittedRun is one running run eligible for run-committed observation.
type LiveCommittedRun struct {
	RunID     string
	ItemID    string
	LaneID    string
	Title     string
	StartedMS int64
	// LastActivityMS is the newest run.activity or run.progress timestamp the run has
	// recorded, in Unix milliseconds, or zero when it has none.
	LastActivityMS int64
	// OfferRetrying is true while the run's newest offer-check evidence is a refusal: a
	// run.ending-call-failed, or a run.offer-check whose result is not pass. The worker is
	// still retrying its ending call in-session, so it is not idle on its commit.
	OfferRetrying bool
}

// CommittedSnapshot holds the store state needed to plan run-committed changes
// outside any open SQLite transaction.
type CommittedSnapshot struct {
	Live []LiveCommittedRun
	Open map[string]string
	// OpenSinceMS is each open drain.run-committed event's timestamp in Unix milliseconds.
	OpenSinceMS map[string]int64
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

	activity, err := newestActivity(r)
	if err != nil {
		return CommittedSnapshot{}, err
	}
	for i := range live {
		live[i].LastActivityMS = activity[live[i].RunID]
		retrying, err := offerCheckRetrying(r, live[i].RunID)
		if err != nil {
			return CommittedSnapshot{}, err
		}
		live[i].OfferRetrying = retrying
	}

	open := map[string]string{}
	openSince := map[string]int64{}
	openRows, err := r.Query(runsOpenCommittedQuery, RunCommittedKind, RunCommittedClearedKind)
	if err != nil {
		return CommittedSnapshot{}, err
	}
	defer openRows.Close()
	for openRows.Next() {
		var runID, sha string
		var ts int64
		if err := openRows.Scan(&runID, &sha, &ts); err != nil {
			return CommittedSnapshot{}, err
		}
		open[runID] = sha
		openSince[runID] = ts
	}
	if err := openRows.Err(); err != nil {
		return CommittedSnapshot{}, err
	}
	return CommittedSnapshot{Live: live, Open: open, OpenSinceMS: openSince}, nil
}

// offerCheckRetrying reports whether a run's newest offer-check evidence is a refusal. A
// run.ending-call-failed, or a run.offer-check whose result is not "pass", counts; a passing
// check recorded after a refusal clears it, so the watchdog re-arms.
func offerCheckRetrying(r *store.Reader, runID string) (bool, error) {
	var kind, result string
	err := r.QueryRow(`SELECT kind, COALESCE(json_extract(payload, '$.result'), '') FROM events
WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
		runID, offerCheckKind, endingCallFailedKind).Scan(&kind, &result)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return kind == endingCallFailedKind || result != "pass", nil
}

// newestActivity returns, for each running run, the newest run.activity or run.progress
// timestamp in Unix milliseconds.
func newestActivity(r *store.Reader) (map[string]int64, error) {
	rows, err := r.Query(`SELECT object_id, MAX(ts) FROM events WHERE object_type = 'run' AND kind IN ('run.activity', 'run.progress')
AND object_id IN (SELECT run_id FROM runs WHERE state = 'running') GROUP BY object_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var runID string
		var ts int64
		if err := rows.Scan(&runID, &ts); err != nil {
			return nil, err
		}
		out[runID] = ts
	}
	return out, rows.Err()
}

// PlanCommittedSnapshot inspects live runs' lane worktrees against a previously
// read CommittedSnapshot without holding any SQLite transaction open.
func PlanCommittedSnapshot(snap CommittedSnapshot, inspectLane func(laneID string) (LaneCommitState, error), at time.Time) []CommittedChange {
	var changes []CommittedChange
	active := map[string]bool{}
	for _, x := range snap.Live {
		if x.OfferRetrying {
			// A worker retrying a refused ending call is alive and in-session, not idle.
			continue
		}
		st, err := inspectLane(x.LaneID)
		if err != nil {
			continue
		}
		if st.HeadSHA != "" && st.BaseSHA != "" && st.HeadSHA != st.BaseSHA && st.Clean && !st.CommitAt.IsZero() {
			active[x.RunID] = true
			openSHA, open := snap.Open[x.RunID]
			since := st.CommitAt.UTC()
			// A commit left by an earlier run is not this run's idle time: the
			// clock starts no earlier than the run itself (a1's hour-old commit
			// opened an alert 40 seconds into a2).
			if x.StartedMS > 0 {
				if started := time.UnixMilli(x.StartedMS).UTC(); started.After(since) {
					since = started
				}
			}
			// Recorded activity after the commit is the run's newest idle-time
			// evidence; activity from the future or from before the commit is ignored.
			if x.LastActivityMS > 0 {
				if activity := time.UnixMilli(x.LastActivityMS).UTC(); activity.After(st.CommitAt) && !activity.After(at) && activity.After(since) {
					since = activity
				}
			}
			// A new commit, or a newer activity time for the same commit (re-arm), restarts the clock.
			if !open || openSHA != st.HeadSHA || since.UnixMilli() > snap.OpenSinceMS[x.RunID] {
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
		open, openSHA, openSinceMS, err := openCommitted(tx.Reader(), c.RunID)
		if err != nil {
			return err
		}
		kind := RunCommittedKind
		eventAt := c.Since.UTC()
		if eventAt.IsZero() {
			eventAt = at.UTC()
		}
		if c.Clear {
			if !open {
				continue
			}
		} else if open && openSHA == c.CommitSHA && eventAt.UnixMilli() <= openSinceMS {
			continue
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

func openCommitted(q reader, runID string) (bool, string, int64, error) {
	var kind, sha string
	var ts int64
	err := q.QueryRow(`SELECT kind, COALESCE(json_extract(payload, '$.commit_sha'), ''), ts FROM events
WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?) ORDER BY seq DESC LIMIT 1`,
		runID, RunCommittedKind, RunCommittedClearedKind).Scan(&kind, &sha, &ts)
	if err == sql.ErrNoRows {
		return false, "", 0, nil
	}
	return kind == RunCommittedKind, sha, ts, err
}
