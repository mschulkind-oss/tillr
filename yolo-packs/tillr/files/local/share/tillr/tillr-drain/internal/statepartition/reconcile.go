package statepartition

import (
	"fmt"
	"sort"
)

// The kinds of contradictory tuple.
const (
	FaultBlockedRunning       = "blocked-with-running-attempt"
	FaultBlockedLeased        = "blocked-with-leased-checkout"
	FaultLandedNoReceipt      = "landed-without-final-receipt"
	FaultFinalReceiptOpen     = "final-receipt-on-open-item"
	FaultHoldViolatedByRun    = "hold-violated-by-newer-attempt"
	itemLanded                = "landed"
	receiptLanded             = "landed"
	receiptFinal              = "final"
	stateBlocked, statePaused = "blocked", "paused"
)

// Fault is one contradictory tuple: what kind, of which item, why, and the rows that show it.
type Fault struct {
	Kind     string   `json:"kind"`
	ItemID   string   `json:"item_id"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence"`
}

var openStates = map[string]bool{"open": true, "running": true, "in-queue": true, "in-progress": true, "not-started": true}

// terminalStates are the item states that end an item.
var terminalStates = map[string]bool{"landed": true, "resolved-elsewhere": true, "closed": true, "completed": true}

func heldState(s string) bool { return s == stateBlocked || s == statePaused }

// Reconcile answers the contradictory tuples in s, ordered by item and kind. It passes the
// legitimate in-flight shapes: a worker running on an open item, a candidate awaiting verify
// (a retained checkout), an early landing on an open item, and a restart examination (a
// retained checkout on a held item). Only a live lease or a running attempt on a blocked or
// paused item contradicts it.
func Reconcile(s Snapshot) []Fault {
	var out []Fault
	runs := map[string][]string{}
	for _, r := range s.Runs {
		runs[r.ItemID] = append(runs[r.ItemID], fmt.Sprintf("runs:%s", r.RunID))
	}
	newest := map[string]int{}
	for _, a := range s.Attempts {
		runs[a.ItemID] = append(runs[a.ItemID], fmt.Sprintf("node_runs:%s/%d", a.ItemID, a.Attempt))
		if a.Attempt > newest[a.ItemID] {
			newest[a.ItemID] = a.Attempt
		}
	}
	leases := map[string][]string{}
	for _, c := range s.Checkouts {
		if !c.Retained && c.ItemID != "" {
			leases[c.ItemID] = append(leases[c.ItemID], fmt.Sprintf("lanes:%s", c.LaneID))
		}
	}
	final := map[string][]string{}
	for _, c := range s.Receipts {
		if c.Result == receiptLanded && c.Kind == receiptFinal {
			final[c.ItemID] = append(final[c.ItemID], "landings:"+c.ItemID)
		}
	}
	for _, it := range s.Items {
		if heldState(it.State) {
			if ev := runs[it.ItemID]; len(ev) > 0 {
				out = append(out, Fault{FaultBlockedRunning, it.ItemID, fmt.Sprintf("item is %s while an attempt is running", it.State), withItem(it.ItemID, ev)})
			}
			if ev := leases[it.ItemID]; len(ev) > 0 {
				out = append(out, Fault{FaultBlockedLeased, it.ItemID, fmt.Sprintf("item is %s while its checkout holds a live lease", it.State), withItem(it.ItemID, ev)})
			}
		}
		if it.State == itemLanded && len(final[it.ItemID]) == 0 {
			out = append(out, Fault{FaultLandedNoReceipt, it.ItemID, "item is landed with no final landed receipt", []string{"items:" + it.ItemID}})
		}
		if openStates[it.State] && len(final[it.ItemID]) > 0 {
			out = append(out, Fault{FaultFinalReceiptOpen, it.ItemID, fmt.Sprintf("item is %s but a final landed receipt exists", it.State), withItem(it.ItemID, final[it.ItemID])})
		}
	}
	for _, h := range s.Holds {
		if newest[h.ItemID] > h.AfterAttempt {
			out = append(out, Fault{FaultHoldViolatedByRun, h.ItemID, fmt.Sprintf("hold releases after attempt %d but attempt %d is running", h.AfterAttempt, newest[h.ItemID]),
				[]string{"holds:" + h.HoldID, fmt.Sprintf("node_runs:%s/%d", h.ItemID, newest[h.ItemID])}})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ItemID != out[j].ItemID {
			return out[i].ItemID < out[j].ItemID
		}
		return out[i].Kind < out[j].Kind
	})
	return out
}

func withItem(id string, evidence []string) []string {
	return append([]string{"items:" + id}, evidence...)
}

// ReconcileSnapshot reads one snapshot through r and answers its contradictory tuples. It
// writes nothing; pass a reader from one read transaction for a consistent view.
func ReconcileSnapshot(r Reader) ([]Fault, error) {
	s, err := ReadSnapshot(r)
	if err != nil {
		return nil, err
	}
	return Reconcile(s), nil
}
