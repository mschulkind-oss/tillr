package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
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

type statuslineLastPlannedQueue struct {
	InputSeq int64 `json:"input_seq"`
	AgeMS    int64 `json:"age_ms"`
	Covered  int   `json:"covered"`
	Runnable int   `json:"runnable"`
	Held     int   `json:"held"`
}

// Keep historical counts separate from the current queue partition.
func readStatuslineQueueHolds(r *store.Reader, queue []readiness.QueueItem, now time.Time, out *statuslinePayload) error {
	status, _, err := readiness.DispositionCacheStatus(r, now)
	if err != nil {
		return err
	}
	out.DispositionStatus = status
	ids := make([]string, len(queue))
	bucketIDs := make([]string, 0, len(queue))
	for i, it := range queue {
		ids[i] = it.ItemID
		if out.Cutoff == "" || !it.BehindCutoff {
			bucketIDs = append(bucketIDs, it.ItemID)
		}
	}
	if len(ids) == 0 && out.Blocked == 0 {
		return nil
	}
	summary, seq, age, err := readiness.ReadQueueDispositionAt(r, ids, now)
	if err != nil {
		return err
	}
	plan, err := readiness.ReadQueueDispositionSnapshot(r)
	if err != nil {
		return err
	}
	if seq == nil && status != "stale" {
		return nil
	}
	if seq != nil && age != 0 {
		out.QueueLastPlanned = &statuslineLastPlannedQueue{InputSeq: *seq, AgeMS: age.Milliseconds(), Covered: summary.Total, Runnable: summary.Runnable, Held: summary.Held}
		return nil
	}
	if seq != nil {
		out.QueueInputSeq = seq
		out.RunnableQueued, out.HeldQueued = summary.Runnable, summary.Held
	}
	if plan == nil || !plan.Complete {
		return nil
	}
	buckets := readiness.QueueBuckets()
	for _, id := range bucketIDs {
		entry, ok := plan.Items[id]
		if !ok || (!entry.Runnable && entry.Hold.Reason == "") {
			continue
		}
		bucket := holdrules.BucketReady
		if !entry.Runnable {
			bucket = holdrules.For(entry.Hold.Reason).Bucket
		}
		readiness.AddQueueBucket(buckets, bucket, 1)
	}
	if out.Cutoff != "" {
		readiness.AddQueueBucket(buckets, holdrules.BucketWaiting, out.Blocked)
	}
	if seq != nil {
		for _, h := range summary.Holds {
			out.QueueHolds = append(out.QueueHolds, statuslineQueueHold(h))
		}
	}
	out.QueueBuckets = make(map[string]int, len(buckets))
	for bucket, count := range buckets {
		out.QueueBuckets[string(bucket)] = count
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
