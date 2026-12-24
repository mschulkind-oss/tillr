package main

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/ownercriteria"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/store"
)

// statuslineMaxHoldReasons bounds the hold reasons the text line names; the rest are summed.
const statuslineMaxHoldReasons = 3

// statuslineQueueHold is one group of queued items the planner or an unanswered owner-only
// criterion holds for the same reason.
type statuslineQueueHold struct {
	Reason string `json:"reason"`
	Kind   string `json:"kind,omitempty"`
	Label  string `json:"label"`
	Class  string `json:"class"`
	Count  int    `json:"count"`
}

// readStatuslineQueueHolds splits the queue into runnable and held items. It reads the
// planner's recorded decisions and the current owner-only criteria by item ID, and leaves the
// meaning of each hold to the readiness package. Owner criteria are read for every queued item:
// an unanswered one holds its item before the planner has recorded any decision.
func readStatuslineQueueHolds(r *store.Reader, queue []readiness.QueueItem, out *statuslinePayload) error {
	if len(queue) == 0 {
		return nil
	}
	ids := make([]string, len(queue))
	for i, it := range queue {
		ids[i] = it.ItemID
	}
	decisions, err := readiness.ReadLatestDecisionsForItems(r, ids)
	if err != nil {
		return err
	}
	owed, err := ownercriteria.ReadOwnerCriteriaForItems(r, ids)
	if err != nil {
		return err
	}
	for i := range queue {
		queue[i].OwnerOwed = owed[queue[i].ItemID] != nil
	}
	summary := readiness.ClassifyQueue(queue, decisions)
	out.RunnableQueued, out.HeldQueued = summary.Runnable, summary.Held
	for _, h := range summary.Holds {
		out.QueueHolds = append(out.QueueHolds, statuslineQueueHold(h))
	}
	return nil
}

// formatStatuslineQueueHolds names the largest hold groups; its counts always sum to the held
// total.
func formatStatuslineQueueHolds(holds []statuslineQueueHold) string {
	var parts []string
	rest := 0
	for i, h := range holds {
		if i < statuslineMaxHoldReasons {
			parts = append(parts, fmt.Sprintf("%d %s", h.Count, h.Label))
		} else {
			rest += h.Count
		}
	}
	if rest > 0 {
		parts = append(parts, fmt.Sprintf("+%d other", rest))
	}
	return strings.Join(parts, ", ")
}
