package splitclosing

import (
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// retrySupersedesRun reports whether an operator retry authorization names runID for
// parent. A store without a retries table has none.
func retrySupersedesRun(r *store.Reader, parent, runID string) (bool, error) {
	var n int
	err := r.QueryRow(`SELECT COUNT(*) FROM retries WHERE item_id=? AND supersedes_run_id=?`, parent, runID).Scan(&n)
	if err != nil {
		if strings.Contains(err.Error(), "no such table: retries") {
			return false, nil
		}
		return false, err
	}
	return n > 0, nil
}

// blockerReleased reports whether a split parent held on a closing check releases that
// hold without an operator. Two triggers release it, and both need the held check to have
// run against a trunk that mainSHA has since moved past:
//
//   - every blocked_by item of the parent (item_edges kind='blocked_by') has an unreverted
//     landing, and at least one of them landed after the hold was recorded; or
//   - the hold names a mover item (item:<id>) that landed after the hold was recorded, and
//     every blocked_by item of the parent has landed.
//
// The mover is an alternative trigger, not a required dependency: a hold whose mover has not
// landed still releases once the blocked_by items have all landed with one of them after the
// hold. A parent with neither blocked_by items nor a mover item never releases here.
func blockerReleased(r *store.Reader, parent string, st State, mainSHA string) (bool, error) {
	if st.Held == nil || st.HeldTrunkSHA == "" || mainSHA == "" || mainSHA == st.HeldTrunkSHA {
		return false, nil
	}
	rows, err := r.Query(`SELECT blocked_by FROM item_edges WHERE item_id=? AND kind=? ORDER BY blocked_by`, parent, item.EdgeKindBlockedBy)
	if err != nil {
		return false, err
	}
	var edges []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		edges = append(edges, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()
	mover, _ := strings.CutPrefix(st.Held.Mover, "item:")
	if len(edges) == 0 && mover == "" {
		return false, nil
	}
	landedAfter := false
	for _, dep := range edges {
		landing, err := item.CurrentLanding(r, dep)
		if err != nil {
			return false, err
		}
		if landing == nil {
			return false, nil
		}
		if landing.EventSeq > st.HeldSeq {
			landedAfter = true
		}
	}
	if mover != "" {
		landing, err := item.CurrentLanding(r, mover)
		if err != nil {
			return false, err
		}
		if landing != nil && landing.EventSeq > st.HeldSeq {
			landedAfter = true
		}
	}
	return landedAfter, nil
}
