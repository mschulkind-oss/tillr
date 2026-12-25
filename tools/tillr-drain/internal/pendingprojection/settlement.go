package pendingprojection

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	workStarted         = "drain.started"
	workAdvanced        = "drain.node-advanced"
	workChanged         = "drain.graph-changed"
	workExamined        = "drain.examined"
	workRewriteConflict = "drain.candidate-rewrite-conflict"
	workSnapshotKinds   = `'` + workStarted + `','` + workAdvanced + `','` + workChanged + `'`
	workSettlementKinds = `'` + workExamined + `','` + workRewriteConflict + `'`
)

// A work owner can exist before a runs row or a lane lease. Index the current claim
// independently of item state; an examination of any sibling settles the shared work.
const settlementDDL = `
CREATE TABLE IF NOT EXISTS pending_dispatch_runs (
  run_id TEXT PRIMARY KEY,
  item_id TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS pending_dispatch_runs_item ON pending_dispatch_runs(item_id);
`

func backfillPendingDispatchRuns(ctx context.Context, tx store.MigrationExec) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM pending_dispatch_runs`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
WITH snapshots AS (
  SELECT seq, object_id, payload, json_extract(payload,'$.decision.item_id') AS item_id,
    row_number() OVER (PARTITION BY json_extract(payload,'$.decision.item_id') ORDER BY seq DESC) AS newest
  FROM events WHERE kind IN (`+workSnapshotKinds+`) AND json_valid(payload)
), current_work AS MATERIALIZED (
  SELECT seq, object_id, payload, item_id FROM snapshots
  WHERE newest=1 AND NULLIF(item_id,'') IS NOT NULL
    AND NULLIF(json_extract(payload,'$.decision.run_request.run_id'),'') IS NOT NULL
), members AS MATERIALIZED (
  SELECT seq,item_id,object_id AS run_id FROM current_work WHERE object_id IS NOT NULL
  UNION
  SELECT seq,item_id,json_extract(node.value,'$.run_request.run_id') FROM current_work
  JOIN json_each(payload,'$.decision.parallel') node
  WHERE NULLIF(json_extract(node.value,'$.run_request.run_id'),'') IS NOT NULL
), settled AS (
  SELECT DISTINCT m.item_id FROM members m WHERE EXISTS (
    SELECT 1 FROM events WHERE object_id=m.run_id AND kind IN (`+workSettlementKinds+`) AND seq>m.seq
  )
)
INSERT OR REPLACE INTO pending_dispatch_runs(run_id,item_id)
SELECT run_id,item_id FROM members WHERE item_id NOT IN (SELECT item_id FROM settled)`)
	return err
}

type dispatchChange struct {
	itemID, settledRun string
	runs               []string
}

func dispatchChangeFor(e event.Event) (dispatchChange, error) {
	if e.ObjectID == nil {
		return dispatchChange{}, nil
	}
	switch e.Kind {
	case workStarted, workAdvanced, workChanged:
		type request struct {
			RunID string `json:"run_id"`
		}
		var snapshot struct {
			Decision struct {
				ItemID     string  `json:"item_id"`
				RunRequest request `json:"run_request"`
				Parallel   []struct {
					RunRequest request `json:"run_request"`
				} `json:"parallel"`
			} `json:"decision"`
		}
		if len(e.Payload) == 0 {
			return dispatchChange{}, nil
		}
		if err := json.Unmarshal(e.Payload, &snapshot); err != nil {
			return dispatchChange{}, fmt.Errorf("pendingprojection: decoding dispatch at event %d: %w", e.Seq, err)
		}
		d := snapshot.Decision
		if d.ItemID == "" {
			return dispatchChange{}, nil
		}
		change := dispatchChange{itemID: d.ItemID}
		if d.RunRequest.RunID != "" {
			change.runs = append(change.runs, *e.ObjectID)
			for _, node := range d.Parallel {
				if id := node.RunRequest.RunID; id != "" {
					change.runs = append(change.runs, id)
				}
			}
		}
		return change, nil
	case workExamined, workRewriteConflict:
		return dispatchChange{settledRun: *e.ObjectID}, nil
	default:
		return dispatchChange{}, nil
	}
}

func projectDispatch(tx *store.Tx, e event.Event) error {
	change, err := dispatchChangeFor(e)
	if err != nil || (change.itemID == "" && change.settledRun == "") {
		return err
	}
	if present, err := hasTable(tx, "pending_dispatch_runs"); err != nil || !present {
		return err
	}
	if change.settledRun != "" {
		_, err := tx.ExecNoWake(`DELETE FROM pending_dispatch_runs
WHERE item_id=(SELECT item_id FROM pending_dispatch_runs WHERE run_id=?)`, change.settledRun)
		return err
	}
	if _, err := tx.ExecNoWake(`DELETE FROM pending_dispatch_runs WHERE item_id=?`, change.itemID); err != nil {
		return err
	}
	for _, id := range change.runs {
		if _, err := tx.ExecNoWake(`INSERT OR REPLACE INTO pending_dispatch_runs(run_id,item_id) VALUES(?,?)`, id, change.itemID); err != nil {
			return err
		}
	}
	return nil
}

type outstandingDispatchesKey struct{}

// OutstandingItems starts from the dispatch index, so the planner can also keep
// outstanding work on items in a terminal state declared by the repository.
func OutstandingItems(r *store.Reader) ([]string, error) {
	value, err := r.ReadOnce(outstandingDispatchesKey{}, func() (any, error) {
		return readOutstandingItems(r)
	})
	if err != nil {
		return nil, err
	}
	return value.([]string), nil
}

func readOutstandingItems(r *store.Reader) ([]string, error) {
	hasClaims, err := hasTable(r, "pending_dispatch_runs")
	if err != nil || !hasClaims {
		return nil, err
	}
	head, err := projectedHead(r)
	if err != nil {
		return nil, err
	}
	through, err := r.EventHeadSeq()
	if err != nil {
		return nil, err
	}
	recorded, err := projectionHeadRecorded(r)
	if err != nil {
		return nil, err
	}
	var changes []dispatchChange
	// Without a recorded head the gap is unknown; reading it would fold the log from seq 0
	// and surface terminal items' claims. The stored claims are the projection's answer.
	if recorded && head < through {
		gap, err := queryEvents(r, `SELECT seq,ts,kind,object_type,object_id,revision,payload FROM events
WHERE seq>? AND seq<=? AND kind IN (`+workSnapshotKinds+`,`+workSettlementKinds+`) AND json_valid(payload) ORDER BY seq`, head, through)
		if err != nil {
			return nil, err
		}
		for _, e := range gap {
			change, err := dispatchChangeFor(e)
			if err != nil {
				return nil, err
			}
			changes = append(changes, change)
		}
	}
	if len(changes) == 0 {
		return queryStrings(r, `SELECT DISTINCT item_id FROM pending_dispatch_runs`)
	}
	// A read-only snapshot can be ahead of the hook's head. Apply only the gap to
	// the bounded set of outstanding claims, just as the next append will.
	byItem, byRun := map[string][]string{}, map[string]string{}
	rows, err := r.Query(`SELECT item_id,run_id FROM pending_dispatch_runs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item, run string
		if err := rows.Scan(&item, &run); err != nil {
			return nil, err
		}
		byItem[item] = append(byItem[item], run)
		byRun[run] = item
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, change := range changes {
		item := change.itemID
		if change.settledRun != "" {
			item = byRun[change.settledRun]
		}
		if item == "" {
			continue
		}
		for _, run := range byItem[item] {
			delete(byRun, run)
		}
		delete(byItem, item)
		if len(change.runs) != 0 {
			byItem[item] = change.runs
			for _, run := range change.runs {
				byRun[run] = item
			}
		}
	}
	out := make([]string, 0, len(byItem))
	for item := range byItem {
		out = append(out, item)
	}
	return out, nil
}

func terminalItems(r *store.Reader, wanted map[string]bool) ([]string, error) {
	claimed, err := OutstandingItems(r)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range claimed {
		if len(wanted) != 0 && !wanted[id] {
			continue
		}
		ended, err := itemEnded(r, id)
		if err != nil {
			return nil, err
		}
		if ended {
			out = append(out, id)
		}
	}
	return out, nil
}

// itemEvents reads the indexed log for explicitly named items, regardless of state.
func itemEvents(r *store.Reader, ids []string, through int64) ([]event.Event, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	history, err := historySQL(r)
	if err != nil {
		return nil, err
	}
	var out []event.Event
	for _, id := range ids {
		events, err := queryEvents(r, `SELECT seq,ts,kind,object_type,object_id,revision,payload FROM events WHERE seq IN (`+history+`)`, id, through)
		if err != nil {
			return nil, err
		}
		out = append(out, events...)
	}
	return out, nil
}
