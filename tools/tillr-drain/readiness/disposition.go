package readiness

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr/store"
)

// QueueDisposition is a full planner pass, bound to the store revision it read.
// A missing item entry is unknown, never implicitly runnable.
type QueueDisposition struct {
	InputSeq int64                           `json:"input_seq"`
	ReadAtMS int64                           `json:"read_at_ms,omitempty"`
	Complete bool                            `json:"complete"`
	Items    map[string]QueueDispositionItem `json:"items"`
}

type QueueDispositionItem struct {
	Runnable bool             `json:"runnable"`
	Hold     QueueHoldSummary `json:"hold"`
}

// PlannerQueueDisposition classifies an explicit planner decision. Capacity waits
// (lane, pool and cap holds, see isCapacityWait) do not make an otherwise eligible item held.
func PlannerQueueDisposition(action, reason string) (QueueDispositionItem, bool) {
	base := holdrules.BaseReason(reason)
	switch action {
	case "dispatch", "retry":
		return QueueDispositionItem{Runnable: true}, true
	case "hold":
		if isCapacityWait(base) {
			return QueueDispositionItem{Runnable: true}, true
		}
		if base == "" {
			return QueueDispositionItem{}, false
		}
		kind := ClassifyCircuitBreakerKind(reason)
		rule := holdrules.For(reason)
		return QueueDispositionItem{Hold: QueueHoldSummary{Reason: base, Kind: kind, Label: queueHoldLabel(base, kind), Class: rule.Class, Scope: rule.Where}}, true
	default:
		return QueueDispositionItem{}, false
	}
}

// QueueDispositionCurrent rejects changes after the snapshot, except bookkeeping.
// Runtime observations that only feed diagnostics do not invalidate readiness.
// Run reservations, lifecycle changes, quota changes and unknown kinds do.
func QueueDispositionCurrent(r *store.Reader, inputSeq int64) (bool, error) {
	var changed bool
	err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE seq > ?
  AND kind NOT GLOB 'watch.alert.*'
  AND kind NOT IN ('drain.loop-pass','drain.ready-step-held','drain.capacity','drain.slot-idle','drain.slot-idle-cleared',
   'drain.process-cpu','drain.tmp-usage','drain.store-busy','drain.read-face-timing',
   'drain.checkpoint-not-restarted','drain.run-scratch-process','whale.duty.decided',
   'whale.duty.delivered','whale.escalation','drain.build-started',
   'run.child-session','run.activity','run.progress','run.children-recorded','statemachine.transition',
   'drain.examination-claimed','drain.examination-released','drain.examination.owner',
   'boundary.check','drain.lane-cpu','drain.cgroup-pids',
   'drain.fast-gate-timing','drain.heavy-progress','drain.run-committed','drain.run-committed-cleared',
   'run.worker-started','run.offer-check'))`, inputSeq).Scan(&changed)
	return !changed, err
}

// ReadQueueDisposition returns a partition only if the full pass is still current
// and has an explicit classification for every queued candidate on this read.
func ReadQueueDisposition(r *store.Reader, ids []string) (QueueSummary, *int64, error) {
	summary, seq, _, err := ReadQueueDispositionAt(r, ids, time.Time{})
	return summary, seq, err
}

// ReadQueueDispositionAt also permits a recent historical partition of the
// classified candidates, with Total counting only those covered. A nonzero age
// means it is not current. A zero clock requests strictly current data, with no
// age check.
func ReadQueueDispositionAt(r *store.Reader, ids []string, now time.Time) (QueueSummary, *int64, time.Duration, error) {
	const maxAge = 5 * time.Minute
	var raw string
	err := r.QueryRow(`SELECT payload FROM queue_disposition WHERE singleton=1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || IsMissingTable(err) {
		return QueueSummary{}, nil, 0, nil
	}
	if err != nil {
		return QueueSummary{}, nil, 0, err
	}
	var p QueueDisposition
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return QueueSummary{}, nil, 0, err
	}
	if !p.Complete {
		return QueueSummary{}, nil, 0, nil
	}
	current, err := QueueDispositionCurrent(r, p.InputSeq)
	if err != nil {
		return QueueSummary{}, nil, 0, err
	}
	var age time.Duration
	if !now.IsZero() && p.ReadAtMS != 0 {
		age = now.Sub(time.UnixMilli(p.ReadAtMS))
		if age < 0 || age > maxAge {
			return QueueSummary{}, nil, 0, nil
		}
	}
	if current {
		age = 0
	} else if now.IsZero() || p.ReadAtMS == 0 {
		return QueueSummary{}, nil, 0, nil
	} else if age == 0 {
		age = time.Nanosecond // A race in the same millisecond is still historical.
	}
	var out QueueSummary
	counts := map[QueueHoldSummary]int{}
	for _, id := range ids {
		it, ok := p.Items[id]
		if !ok || (!it.Runnable && it.Hold.Reason == "") {
			if current {
				return QueueSummary{}, nil, 0, nil
			}
			continue
		}
		out.Total++
		if it.Runnable {
			out.Runnable++
			continue
		}
		out.Held++
		counts[it.Hold]++
	}
	if !current && out.Total == 0 {
		return QueueSummary{}, nil, 0, nil
	}
	for h, n := range counts {
		h.Count = n
		out.Holds = append(out.Holds, h)
	}
	sort.Slice(out.Holds, func(i, j int) bool {
		a, b := out.Holds[i], out.Holds[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Label != b.Label {
			return a.Label < b.Label
		}
		if a.Reason != b.Reason {
			return a.Reason < b.Reason
		}
		return a.Kind < b.Kind
	})
	return out, &p.InputSeq, age, nil
}
