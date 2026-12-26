package runhistory

import (
	"context"
	"encoding/json"
	"github.com/mschulkind-oss/tillr/handaction"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	ItemFaultKind        = faults.HeldKind
	ItemFaultClearedKind = faults.ClearedKind
	// ItemTerminalSettledKind records that a run was settled as item-already-terminal:
	// its item was already terminal when the run was examined, so nothing was gated or landed.
	ItemTerminalSettledKind    = "drain.item-already-terminal"
	ReasonCandidateMismatch    = "candidate-record-mismatch"
	ReasonDefinitionSyncFailed = "definition-sync-failed"
	ReasonLandHarnessError     = "land-harness-error"
	ReasonPackSyncFailed       = "pack-sync-failed"
	ReasonDecisionCollision    = "decision-collision"
	ReasonSettleFailed         = "settle-failed"
	ReasonAdapterRefused       = "adapter-refused"
	ReasonStageFailed          = "stage-failed"
	ReasonStoreReadFailed      = "store-read-failed"
)

func init() {
	for _, kind := range []string{ItemFaultKind, ItemFaultClearedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

type ItemFault = faults.Hold

func ReadItemFaults(r *store.Reader) (map[string]ItemFault, error) { return faults.Read(r) }

func ReadItemFaultsForItems(r *store.Reader, itemIDs, runIDs []string) (map[string]ItemFault, error) {
	return faults.ReadForItems(r, itemIDs, runIDs)
}

// FaultClearDetail renders the clear command after append: the event sequence binds it to this exact fault.
func FaultClearDetail(f ItemFault, storePath string) string {
	return f.Detail + "; after correcting the cause, run " + f.ClearCommand(storePath)
}

func DecisionCollisionDetail(collision *storelog.DecisionCollisionError, action string) string {
	return collision.Error() + "; the planned " + action + " was not applied. A drain defect named two decisions alike"
}

// ExecSetupRefused recognizes the run face's usage exit with no output record.
func ExecSetupRefused(f ItemFault) bool {
	if f.Reason != ReasonSettleFailed || f.RunID == "" || !strings.HasPrefix(f.Detail, "run: ") {
		return false
	}
	_, _, ok := strings.Cut(f.Detail, " exec could not run "+f.RunID+": exit status 2: tillr-run: ")
	return ok
}

// UndeclaredSucceededTransition recognizes the settle-failed hold a second finish of an
// already-succeeded run wrote: exec refused the undeclared succeeded -> failed transition
// with exit status 5. Only this run's exact refusal matches, so other holds are untouched.
func UndeclaredSucceededTransition(f ItemFault) bool {
	if f.Reason != ReasonSettleFailed || f.RunID == "" || !strings.HasPrefix(f.Detail, "run: ") {
		return false
	}
	_, _, ok := strings.Cut(f.Detail, " exec could not run "+f.RunID+": exit status 5: tillr-run: undeclared run transition \"succeeded\" -> \"failed\"")
	return ok
}

// ClearItemFaultTx records a clearing the drain made itself.
func ClearItemFaultTx(tx *store.Tx, f ItemFault, at time.Time) error {
	return ClearItemFaultByTx(tx, f, at, "drain")
}

// ClearItemFaultByTx records the clearing and who made it as `by`. An operator's
// clearing also carries hand-action kind 4 as `hand_action`.
func ClearItemFaultByTx(tx *store.Tx, f ItemFault, at time.Time, by string) error {
	return ClearItemFaultWithTx(tx, f, at, by, nil)
}

// ClearItemFaultWithTx is ClearItemFaultByTx with extra payload fields naming what made
// the clearing, such as the blocker item and its resolution.
func ClearItemFaultWithTx(tx *store.Tx, f ItemFault, at time.Time, by string, extra map[string]any) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	fields := map[string]any{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for k, v := range extra {
		fields[k] = v
	}
	fields["by"] = by
	if kind := handaction.For(by, 0, handaction.ClearFault); kind != 0 {
		fields[handaction.Field] = int(kind)
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if _, err = tx.Append(event.Event{Kind: ItemFaultClearedKind, ObjectType: "item", ObjectID: &f.ItemID, Payload: body, At: at}); err != nil {
		return err
	}
	if err := ClearItemFaultHoldsTx(tx, f.ItemID, at); err != nil {
		return err
	}
	return RemoveFaultEdgeTx(tx, f)
}

// RemoveFaultEdgeTx removes the fault-owned blocked_by edge from the faulted item to its
// clearing item, in the caller's transaction. Every path that clears an active item fault calls
// it, so the item stops waiting on an investigation once the fault is cleared (statemap-liveness
// section 8.6). A fault with no clearing item has no edge to remove.
func RemoveFaultEdgeTx(tx *store.Tx, f ItemFault) error {
	if f.ClearKind != "item" || f.ClearItem == "" {
		return nil
	}
	_, err := tx.Exec(`DELETE FROM item_edges WHERE item_id=? AND blocked_by=? AND COALESCE(NULLIF(kind, ''), 'blocked_by')='blocked_by'`, f.ItemID, f.ClearItem)
	return err
}

// SyncClearVersion returns the append sequence of the latest definition-sync fault clearance.
func SyncClearVersion(r *store.Reader) (int64, error) {
	var seq int64
	err := r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events WHERE kind=? AND json_extract(payload,'$.reason')=?`, ItemFaultClearedKind, ReasonDefinitionSyncFailed).Scan(&seq)
	return seq, err
}

func ClearUnrunNode(ctx context.Context, storePath, runID string) error {
	if storePath == "" || runID == "" {
		return nil
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		hasNodes, err := TableExists(tx.Reader(), "node_runs")
		if err != nil || !hasNodes {
			return err
		}
		_, err = tx.Exec(`DELETE FROM node_runs WHERE run_id=? AND outcome='running'`, runID)
		return err
	})
}

// RunTerminalSettled reports whether runID was settled as item-already-terminal.
func RunTerminalSettled(r *store.Reader, runID string) (bool, error) {
	var found int
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE object_id = ? AND kind = ?)`, runID, ItemTerminalSettledKind).Scan(&found)
	return found != 0, err
}

// ClearItemFaultHoldsTx clears every active item-fault hold on itemID with the mover that
// hold recorded: a drain-admitted hold with "drain", a legacy hold with "operator".
// item.ClearHold enforces exact mover equality, so one fixed mover cannot clear both.
func ClearItemFaultHoldsTx(tx *store.Tx, itemID string, at time.Time) error {
	rows, err := tx.Query(`SELECT hold_id, authorized_mover FROM holds WHERE item_id = ? AND cause = ? AND state = ?`,
		itemID, item.HoldCauseItemFault, item.HoldStateActive)
	if err != nil {
		return err
	}
	type held struct{ id, mover string }
	var holds []held
	for rows.Next() {
		var h held
		if err := rows.Scan(&h.id, &h.mover); err != nil {
			rows.Close()
			return err
		}
		holds = append(holds, h)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, h := range holds {
		if err := item.ClearHold(tx, h.id, h.mover, "", at); err != nil {
			return err
		}
	}
	return nil
}
