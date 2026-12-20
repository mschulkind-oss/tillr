package remotepush

import (
	"encoding/json"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

const PushKindConflictCleared = "remote-sync-cleared"

type OpenRemoteSyncStage struct {
	Stage remotesync.RemoteSyncState
	State string
}

func OpenRemoteSyncStages(r *store.Reader) ([]OpenRemoteSyncStage, error) {
	declared, err := definition.ForReader(r)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(`SELECT i.state, e.payload FROM items i JOIN events e ON e.seq = (
 SELECT newer.seq FROM events newer WHERE newer.kind=? AND newer.object_type='run' AND newer.object_id=i.item_id
 ORDER BY newer.seq DESC LIMIT 1) WHERE i.item_id LIKE ? ORDER BY e.seq DESC`, remotesync.RemoteSyncStagedKind, remotesync.RemoteSyncItemPrefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var open []OpenRemoteSyncStage
	for rows.Next() {
		var st OpenRemoteSyncStage
		var raw []byte
		if err := rows.Scan(&st.State, &raw); err != nil {
			return nil, err
		}
		if docintake.FinishedState(declared.Parsed, st.State) {
			continue
		}
		if err := json.Unmarshal(raw, &st.Stage); err != nil {
			return nil, err
		}
		open = append(open, st)
	}
	return open, rows.Err()
}

// ReadRemoteSyncConflict reads the conflict that owns the wait to recover the more
// specific obstacle routing decision when both human movers share an owner wait.
func ReadRemoteSyncConflict(r *store.Reader, trunkRef string, st remotesync.RemoteSyncState, state string) (*PushStateError, error) {
	if state != drainmodel.StateBlocked {
		return RemoteSyncConflictError(st, trunkRef, "", ""), nil
	}
	wait, _, err := item.ReadWaitingOn(r, st.ItemID)
	if err != nil {
		return nil, err
	}
	if wait == nil || (wait.Waiter != "operator" && wait.Waiter != "owner" && wait.Waiter != "design" && wait.Waiter != "whale") {
		return RemoteSyncConflictError(st, trunkRef, "", ""), nil
	}
	who, reason := wait.Waiter, wait.Reason
	if who == "owner" {
		who = "whale"
	}
	if who == "whale" && strings.HasPrefix(wait.Reason, "rebase conflict onto ") {
		who = "operator"
	}
	if id, ok := strings.CutPrefix(wait.Source, "conflict:"); ok {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='item' AND object_id=? AND json_extract(payload,'$.conflict_id')=? ORDER BY seq DESC LIMIT 1`,
			item.ConflictKind, st.ItemID, id).Scan(&raw); err != nil {
			return nil, err
		}
		var c item.Conflict
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		who, reason = RemoteSyncObstacleMover(triage.ParseObstacle(c.Text).Kind)
		if who == "design" && wait.Waiter == "whale" {
			who = "whale"
		}
		if strings.HasPrefix(c.Text, runhistory.IdenticalRepeatPrefix) {
			who, reason = "operator", "repeated ending"
		}
	}
	return RemoteSyncConflictError(st, trunkRef, who, reason), nil
}
