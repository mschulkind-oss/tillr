package itemfaultclear

// This file is the blocked_by edge and the clearing sweep.

import (
	"database/sql"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	edgeBlockedBy = "blocked_by"
	by            = "drain"
)

// Resolutions that end a fault held on an item. A closed item is not among them.
var resolutions = map[string]bool{"landed": true, "resolved-elsewhere": true}

// RecordEdge writes the blocked_by edge from the faulted item to the blocker a fault
// names. It is idempotent and records nothing for a fault with no item fact, a missing
// item, a self-reference, or a blocker that already waits on the faulted item (a cycle).
func RecordEdge(tx *store.Tx, f faults.Hold) error {
	if f.ClearKind != "item" || f.ClearItem == "" || f.ClearItem == f.ItemID {
		return nil
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM items WHERE item_id IN (?, ?)`, f.ItemID, f.ClearItem).Scan(&n); err != nil || n != 2 {
		return err
	}
	var cycle bool
	if err := tx.QueryRow(`WITH RECURSIVE reach(id) AS (SELECT ? UNION SELECT e.blocked_by FROM item_edges e JOIN reach ON e.item_id = reach.id WHERE COALESCE(NULLIF(e.kind, ''), 'blocked_by') != 'derived_from') SELECT EXISTS(SELECT 1 FROM reach WHERE id = ?)`, f.ClearItem, f.ItemID).Scan(&cycle); err != nil || cycle {
		return err
	}
	_, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM item_edges WHERE item_id = ? AND blocked_by = ? AND COALESCE(NULLIF(kind, ''), 'blocked_by') != 'derived_from')`,
		f.ItemID, f.ClearItem, edgeBlockedBy, f.ItemID, f.ClearItem)
	return err
}

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

// due answers each active item-fact fault whose blocker has landed or resolved elsewhere,
// with that resolution.
func due(r *store.Reader, q queryer) (map[string]string, []faults.Hold, error) {
	held, err := faults.Read(r)
	if err != nil {
		return nil, nil, err
	}
	var out []faults.Hold
	states := map[string]string{}
	for _, f := range held {
		if f.ClearKind != "item" || f.ClearItem == "" {
			continue
		}
		var state string
		switch err := q.QueryRow(`SELECT state FROM items WHERE item_id = ?`, f.ClearItem).Scan(&state); {
		case err == sql.ErrNoRows:
			continue
		case err != nil:
			return nil, nil, err
		}
		if resolutions[state] {
			out = append(out, f)
			states[f.ItemID] = state
		}
	}
	return states, out, nil
}

// AnyDue reports whether Sweep has a fault to clear, without writing.
func AnyDue(r *store.Reader) (bool, error) {
	_, out, err := due(r, r)
	return len(out) > 0, err
}

// Sweep clears every active item-fact fault whose blocker has landed or resolved
// elsewhere, appending drain.item-fault-cleared by "drain" with the blocker and its
// resolution. It answers how many it cleared and writes nothing when none is due.
func Sweep(tx *store.Tx, at time.Time) (int, error) {
	states, out, err := due(tx.Reader(), tx)
	if err != nil {
		return 0, err
	}
	for i, f := range out {
		extra := map[string]any{"blocker_item": f.ClearItem, "resolution": states[f.ItemID]}
		if err := runhistory.ClearItemFaultWithTx(tx, f, at, by, extra); err != nil {
			return i, err
		}
	}
	return len(out), nil
}
