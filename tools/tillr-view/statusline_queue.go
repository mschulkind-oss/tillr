package main

import (
	"fmt"
	"strings"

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
	Scope  string `json:"scope,omitempty"`
	Count  int    `json:"count"`
}

// readStatuslineQueueHolds trusts only a current, complete planner projection.
func readStatuslineQueueHolds(r *store.Reader, queue []readiness.QueueItem, out *statuslinePayload) error {
	if len(queue) == 0 {
		return nil
	}
	ids := make([]string, len(queue))
	for i, it := range queue {
		ids[i] = it.ItemID
	}
	summary, seq, err := readiness.ReadQueueDisposition(r, ids)
	if err != nil || seq == nil {
		return err
	}
	out.QueueInputSeq = seq
	out.RunnableQueued, out.HeldQueued = summary.Runnable, summary.Held
	for _, h := range summary.Holds {
		out.QueueHolds = append(out.QueueHolds, statuslineQueueHold(h))
	}
	return nil
}

func formatStatuslineCutoff(cutoff string, pastCutoff int) string {
	if cutoff == "" {
		return ""
	}
	if pastCutoff > 0 {
		return fmt.Sprintf("cutoff %s (%d past cutoff)", cutoff, pastCutoff)
	}
	return "cutoff " + cutoff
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
