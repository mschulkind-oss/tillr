package runhistory

import (
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// HeadJudged reports whether an item's lane head was already judged: an item verdict
// evaluated that head, or a gate verdict for the item bound its tree or answered a run whose
// offered candidate was that head. A returned attempt that ends on the head an earlier session
// left is a new candidate when none exists — that commit was never offered — and an unchanged
// repeat only when one does.
func HeadJudged(r *store.Reader, itemID, headSHA, treeSHA string) (bool, error) {
	if itemID == "" || headSHA == "" {
		return false, nil
	}
	var judged bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? AND json_extract(payload, '$.evaluated_head') = ?)
		OR EXISTS(SELECT 1 FROM events WHERE kind IN (?, ?) AND json_extract(payload, '$.item_id') = ? AND ? <> '' AND json_extract(payload, '$.tree_sha') = ?)
		OR EXISTS(SELECT 1 FROM events g JOIN events c ON c.object_type = 'run' AND c.object_id = g.object_id
			WHERE g.kind IN (?, ?) AND g.object_type = 'run' AND c.kind = ? AND json_extract(c.payload, '$.item_id') = ? AND json_extract(c.payload, '$.head_sha') = ?)
		OR EXISTS(SELECT 1 FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ? AND json_extract(payload, '$.worker_session.head_sha') = ? AND json_extract(payload, '$.step') IN (?, ?, ?))`,
		item.VerdictRecordKind, itemID, headSHA,
		storelog.GateVerdictKind, storelog.LegacyGateVerdictKind, itemID, treeSHA, treeSHA,
		storelog.GateVerdictKind, storelog.LegacyGateVerdictKind, CandidateReadyKind, itemID, headSHA,
		storelog.RefusalKind, itemID, headSHA, RefusalGate, ReasonEvalFailed, RefusalVerifyNotDone,
	).Scan(&judged)
	return judged, err
}
