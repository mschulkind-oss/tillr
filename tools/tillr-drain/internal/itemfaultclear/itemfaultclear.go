package itemfaultclear

// This file is the blocked_by edge and the clearing sweep.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	edgeBlockedBy    = "blocked_by"
	by               = "drain"
	rollPendingKind  = "drain.roll-pending"
	buildStartedKind = "drain.build-started"
	roleDrain        = "drain"
)

// Containment reports whether the commit descendant is ancestor or a commit after it on
// trunk history. An unknown commit is not contained.
type Containment func(descendant, ancestor string) bool

// Resolutions that end a fault held on an item. Closing an ordinary item is not a
// fulfilment, but a generated tooling-defect item may be ended without a landing once
// its named tool is fixed on trunk or the defect is manually closed as no longer needed.
var resolutions = map[string]bool{"landed": true, "resolved-elsewhere": true}

// resolvesItemFault reports whether a blocker's state ends the wait an item-fact fault
// names. Any terminal item state ends it; a tooling defect may also end without a landing
// when it is done.
func resolvesItemFault(itemID, state string) bool {
	if resolutions[state] || itemmeta.IsFinished(state) {
		return true
	}
	return strings.HasPrefix(itemID, "defect-") && state == "done"
}

// ErrEdgeCycle reports a blocked_by edge that would close a cycle; admission falls back to a
// per-item cause key when it sees it.
var ErrEdgeCycle = errors.New("blocked_by edge would close a cycle")

// RecordEdge writes the blocked_by edge from the faulted item to the blocker a fault
// names. It is idempotent and records nothing for a fault with no item fact. For an item
// fact it returns an error whenever the edge is not written: a missing item, a
// self-reference, or a blocker that already waits on the faulted item (a cycle).
func RecordEdge(tx *store.Tx, f faults.Hold) error {
	if f.ClearKind != "item" || f.ClearItem == "" {
		return nil
	}
	if f.ClearItem == f.ItemID {
		return fmt.Errorf("blocked_by edge %s -> itself is not writable", f.ItemID)
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM items WHERE item_id IN (?, ?)`, f.ItemID, f.ClearItem).Scan(&n); err != nil {
		return err
	}
	if n != 2 {
		return fmt.Errorf("blocked_by edge %s -> %s: item missing", f.ItemID, f.ClearItem)
	}
	var cycle bool
	if err := tx.QueryRow(`WITH RECURSIVE reach(id) AS (SELECT ? UNION SELECT e.blocked_by FROM item_edges e JOIN reach ON e.item_id = reach.id WHERE COALESCE(NULLIF(e.kind, ''), 'blocked_by') != 'derived_from') SELECT EXISTS(SELECT 1 FROM reach WHERE id = ?)`, f.ClearItem, f.ItemID).Scan(&cycle); err != nil {
		return err
	}
	if cycle {
		return fmt.Errorf("%w: %s -> %s", ErrEdgeCycle, f.ItemID, f.ClearItem)
	}
	_, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM item_edges WHERE item_id = ? AND blocked_by = ? AND COALESCE(NULLIF(kind, ''), 'blocked_by') != 'derived_from')`,
		f.ItemID, f.ClearItem, edgeBlockedBy, f.ItemID, f.ClearItem)
	return err
}

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

// due answers each active item-fact fault whose blocker fulfilled or ended the named wait,
// with that resolution.
func due(r *store.Reader, q queryer, contains Containment) (map[string]string, []faults.Hold, error) {
	held, err := faults.Read(r)
	if err != nil {
		return nil, nil, err
	}
	var episodes bool
	if len(held) != 0 {
		if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='recovery_episodes')`).Scan(&episodes); err != nil {
			return nil, nil, err
		}
	}
	var out []faults.Hold
	states := map[string]string{}
	for _, f := range held {
		// A breaker repair (including a legacy investigation) cannot release the
		// parent without a retry authorization for the refused run.
		if f.Reason == drainmodel.ReasonRetryCircuitBreaker || f.ClearKind != "item" || f.ClearItem == "" {
			continue
		}
		if _, known := holdrules.Rules[holdrules.BaseReason(f.Reason)]; !known {
			continue
		}
		var state string
		if episodes {
			var outcome string
			err := q.QueryRow(`SELECT outcome FROM recovery_episodes WHERE item_id=? AND admission_seq=?`, f.ItemID, f.Seq).Scan(&outcome)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, nil, err
			}
			if err == nil {
				if outcome != "landed" && outcome != "command-preflight-passed" {
					continue
				}
				// A later reopen cannot undo an already consumed landing receipt.
				state = "landed"
			}
		}
		if state == "" {
			switch err := q.QueryRow(`SELECT state FROM items WHERE item_id = ?`, f.ClearItem).Scan(&state); {
			case err == sql.ErrNoRows:
				continue
			case err != nil:
				return nil, nil, err
			}
		}
		if !resolvesItemFault(f.ClearItem, state) {
			continue
		}
		if state == "landed" {
			held, err := rollHeld(q, contains, f.ClearItem)
			if err != nil {
				return nil, nil, err
			}
			if held {
				continue
			}
		}
		out = append(out, f)
		states[f.ItemID] = state
	}
	return states, out, nil
}

// rollHeld reports whether a landed blocker's fix still waits for a binary roll. The fault
// stays held while the live drain build does not contain the blocker's landed commit and
// either a drain.roll-pending was recorded after the landing (the landing needs a roll), or
// the newest drain.roll-pending is still active: its tip is not contained in the live build.
func rollHeld(q queryer, contains Containment, blocker string) (bool, error) {
	var landed string
	var landedSeq int64
	switch err := q.QueryRow(`SELECT COALESCE(trunk_after, ''), COALESCE(event_seq, 0) FROM landings WHERE item_id = ? AND result = 'landed' ORDER BY event_seq DESC, rowid DESC LIMIT 1`, blocker).Scan(&landed, &landedSeq); {
	case err == sql.ErrNoRows || landed == "":
		return false, nil
	case err != nil:
		return false, err
	}
	var tip string
	var tipSeq int64
	switch err := q.QueryRow(`SELECT COALESCE(object_id, ''), seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, rollPendingKind).Scan(&tip, &tipSeq); {
	case err == sql.ErrNoRows:
		return false, nil
	case err != nil:
		return false, err
	}
	var rev string
	switch err := q.QueryRow(`SELECT COALESCE(json_extract(payload, '$.revision'), '') FROM events WHERE kind = ? AND json_extract(payload, '$.role') = ? ORDER BY seq DESC LIMIT 1`, buildStartedKind, roleDrain).Scan(&rev); {
	case err == sql.ErrNoRows:
		rev = ""
	case err != nil:
		return false, err
	}
	if rev != "" && contains(rev, landed) {
		return false, nil
	}
	if tipSeq > landedSeq {
		return true, nil
	}
	return rev == "" || !contains(rev, tip), nil
}

// AnyDue reports whether Sweep has a fault to clear, without writing.
func AnyDue(r *store.Reader, contains Containment) (bool, error) {
	_, out, err := due(r, r, contains)
	return len(out) > 0, err
}

// Sweep clears every active item-fact fault whose blocker has resolved, appending
// drain.item-fault-cleared by "drain" with the blocker and resolution. It also removes the
// now-satisfied blocked_by edge. It answers how many it cleared and writes nothing when
// none is due.
func Sweep(tx *store.Tx, at time.Time, contains Containment) (int, error) {
	states, out, err := due(tx.Reader(), tx, contains)
	if err != nil {
		return 0, err
	}
	for i, f := range out {
		if runrecovery.InvestigationFault(f.Reason) != "" {
			if _, err := runrecovery.Step(context.Background(), runrecovery.StateInvestigating, runrecovery.EventSettleInvestigation, runrecovery.SettleInvestigationInput{
				ItemID: f.ItemID, RunID: f.RunID, InvestigationID: f.ClearItem,
			}, grantRunRecovery{tx: tx, at: at}); err != nil {
				return i, err
			}
		}
		extra := map[string]any{"blocker_item": f.ClearItem, "resolution": states[f.ItemID]}
		if err := runhistory.ClearItemFaultWithTx(tx, f, at, by, extra); err != nil {
			return i, err
		}
		if states[f.ItemID] == "landed" {
			var proved bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM landings WHERE item_id=? AND result='landed' AND event_seq>?)`, f.ClearItem, f.Seq).Scan(&proved); err != nil {
				return i, err
			}
			if proved {
				if err := faults.ReleasePilotFaultProof(tx, f.ItemID, f.Seq); err != nil {
					return i, err
				}
			}
		}
		if _, err := tx.Exec(`DELETE FROM item_edges WHERE item_id=? AND blocked_by=? AND kind=?`, f.ItemID, f.ClearItem, edgeBlockedBy); err != nil {
			return i, err
		}
		// The investigation reached a finished state, so the admitted fault settles (design
		// section 8.7). The step follows the clearing it names, in the same transaction.
		if _, err := holdlifecycle.Step(context.Background(), holdlifecycle.StateInvestigating, holdlifecycle.EventSettleInvestigation, holdlifecycle.SettleInvestigationInput{
			ItemID:          f.ItemID,
			FaultReason:     f.Reason,
			InvestigationID: f.ClearItem,
			Resolution:      states[f.ItemID],
		}, holdlifecycle.DefaultHandlers{}); err != nil {
			return i, err
		}
	}
	return len(out), nil
}

type grantRunRecovery struct {
	runrecovery.DefaultHandlers
	tx *store.Tx
	at time.Time
}

func (h grantRunRecovery) GrantFreshAttempt(_ context.Context, in runrecovery.SettleInvestigationInput) (runrecovery.SettleInvestigationOutput, error) {
	return runrecovery.SettleInvestigationOutput{}, runhistory.RecordRunRecoveryGrant(h.tx, in, h.at)
}
