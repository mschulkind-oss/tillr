// Package cutoffsplit splits the drain's planned items into those above an active release
// cutoff and those held behind it. Cutoff membership is decided by the planner's rank predicate
// (planner.BelowMilestoneCutoffIDs), never by the hold reason the planner reports, so an item
// below the cutoff that carries a competing hold still counts as below. `tillr-drain why`
// summaries and the stalled-drain telemetry both classify through Add, so they cannot disagree.
package cutoffsplit

import (
	"sort"
	"strconv"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// Outcome names where one planned item falls relative to an active milestone cutoff.
type Outcome string

const (
	Running      Outcome = "running"
	Ready        Outcome = "ready"
	Blocked      Outcome = "blocked"
	CapacityWait Outcome = "capacity_wait"
	Stuck        Outcome = "stuck"
	Below        Outcome = "below"
	// Skip is an item that counts nowhere in the split (not-due clock holds).
	Skip Outcome = ""
)

// Classify names the outcome of one item. below is whether the cutoff holds the item behind it
// (membership, independent of its hold reason); isHold is whether the decision holds the item,
// reason is its hold reason, running is whether the item has a live run, and declined is whether
// the last dispatch on it was refused by a lane.
func Classify(below, isHold bool, reason string, running, declined bool) Outcome {
	switch {
	case below:
		return Below
	case isHold && (drainmodel.IsAgentCapacityReason(reason) || reason == drainmodel.ReasonNoLane):
		return CapacityWait
	case declined:
		return Stuck
	case running:
		return Running
	case !isHold:
		return Ready
	case reason == drainmodel.ReasonNotDue:
		return Skip
	case reason == drainmodel.ReasonBlocked:
		return Blocked
	default:
		return Stuck
	}
}

// AboveCounts is the above-cutoff half of the split. CapacityWait counts items waiting for a pool
// slot, separate from StuckHeld, the genuine broken holds. StuckHeldIDs lists the stuck item IDs
// in the order they were added.
type AboveCounts struct {
	Running      int      `json:"running"`
	Ready        int      `json:"ready"`
	CapacityWait int      `json:"capacity_wait"`
	StuckHeld    int      `json:"stuck_held"`
	Blocked      int      `json:"blocked"`
	StuckHeldIDs []string `json:"stuck_held_ids,omitempty"`
}

// BelowCounts is the below-cutoff half of the split: items held behind the cutoff.
type BelowCounts struct {
	Held int `json:"held"`
}

// Add counts one item with its outcome into the above and below halves. It does nothing when
// either half is nil (no cutoff is active).
func Add(above *AboveCounts, below *BelowCounts, itemID string, outcome Outcome) {
	if above == nil || below == nil {
		return
	}
	switch outcome {
	case Running:
		above.Running++
	case Ready:
		above.Ready++
	case Blocked:
		above.Blocked++
	case CapacityWait:
		above.CapacityWait++
	case Stuck:
		above.StuckHeld++
		above.StuckHeldIDs = append(above.StuckHeldIDs, itemID)
	case Below:
		below.Held++
	}
}

// Stalled reports whether the drain is stalled above the cutoff: nothing runs or is ready
// there, and stuck holds remain.
func (a AboveCounts) Stalled() bool {
	return a.Running == 0 && a.Ready == 0 && a.StuckHeld > 0
}

// Banner is the line an operator sees while stuck holds remain above the cutoff, or "" when the
// cutoff is reached.
func (a AboveCounts) Banner() string {
	if a.StuckHeld == 0 {
		return ""
	}
	return "Cutoff NOT reached: " + strconv.Itoa(a.StuckHeld) + " items stuck in holds above cutoff"
}

// TopStuck returns up to n stuck item IDs in sorted order, for alerts.
func (a AboveCounts) TopStuck(n int) []string {
	ids := append([]string(nil), a.StuckHeldIDs...)
	sort.Strings(ids)
	if len(ids) > n {
		ids = ids[:n]
	}
	return ids
}
