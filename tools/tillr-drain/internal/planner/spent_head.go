package planner

import (
	"encoding/json"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// SpentConflictHead reports whether head, a commit a conflict stored for item, is spent
// (D-SCH1 in docs/design/spent-conflict-head.md). It is spent when a stage conflict refusal
// names it as the rebase node base and that refusal came after the first recording of the
// conflict's current answer. A refusal before that answer belongs to an earlier cycle and
// does not spend the head. The test reads only stored events, so a restart gives the same
// result. The planner, the claim and staging all call this one function.
func SpentConflictHead(r *store.Reader, itemID string, c item.Conflict, head string) (bool, error) {
	if head == "" || c.ConflictID == "" {
		return false, nil
	}
	first, err := firstAnswerSeq(r, itemID, item.AnswerKeyOf(c))
	if err != nil || first == 0 {
		return false, err
	}
	var spent bool
	err = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events refusal
 WHERE refusal.kind=? AND refusal.object_type='run' AND json_valid(refusal.payload)
   AND json_extract(refusal.payload,'$.item_id')=?
   AND json_extract(refusal.payload,'$.step')=?
   AND json_extract(refusal.payload,'$.rebase_node_base_sha')=?
   AND refusal.seq > ?)`,
		storelog.RefusalKind, itemID, runhistory.RefusalConflict, head, first).Scan(&spent)
	return spent, err
}

// firstAnswerSeq returns the sequence number of the first answered item.conflict event
// that records the answer key, or 0 when no such event exists.
func firstAnswerSeq(r *store.Reader, itemID string, key item.AnswerKey) (int64, error) {
	rows, err := r.Query(`SELECT seq, payload FROM events
 WHERE kind=? AND object_type='item' AND object_id=? AND json_valid(payload)
   AND json_extract(payload,'$.status')='answered' AND json_extract(payload,'$.conflict_id')=?
 ORDER BY seq`, item.ConflictKind, itemID, key.ConflictID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var raw []byte
		if err := rows.Scan(&seq, &raw); err != nil {
			return 0, err
		}
		var c item.Conflict
		if json.Unmarshal(raw, &c) == nil && item.AnswerKeyOf(c) == key {
			return seq, rows.Err()
		}
	}
	return 0, rows.Err()
}
