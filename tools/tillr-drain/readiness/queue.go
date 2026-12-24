package readiness

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr/store"
)

// queueReadChunk bounds the IDs in one `dispatches` lookup, matching the owner-criteria read.
const queueReadChunk = 400

// ReadLatestDecisionsForItems returns the newest recorded non-audit decision for each named
// item, ordered by (dispatched_at DESC, decision_id DESC). It issues no query for an empty
// input and reads `dispatches` by its item_id index in bounded chunks. A store without the
// `dispatches` table answers an empty map.
func ReadLatestDecisionsForItems(r *store.Reader, itemIDs []string) (map[string]ItemDecision, error) {
	out := map[string]ItemDecision{}
	seen := map[string]bool{}
	var ids []string
	for _, id := range itemIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	have := map[string]bool{}
	info, err := r.Query(`SELECT name FROM pragma_table_info('dispatches')`)
	if err != nil {
		return nil, err
	}
	for info.Next() {
		var name string
		if err := info.Scan(&name); err != nil {
			info.Close()
			return nil, err
		}
		have[name] = true
	}
	err = info.Err()
	info.Close()
	if err != nil {
		return nil, err
	}
	if len(have) == 0 {
		return out, nil
	}
	column := func(name string) string {
		if have[name] {
			return "COALESCE(" + name + ",'')"
		}
		return "''"
	}
	for start := 0; start < len(ids); start += queueReadChunk {
		end := min(start+queueReadChunk, len(ids))
		batch := ids[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := r.Query(latestDecisionsQuery(column, len(batch)), args...)
		if IsMissingTable(err) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var d ItemDecision
			if err := rows.Scan(&id, &d.DecisionID, &d.Action, &d.Reason, &d.DispatchedMS, &d.LaneID, &d.RunID, &d.Seat, &d.PassID, &d.DeferredBy); err != nil {
				rows.Close()
				return nil, err
			}
			d.SinceMS = d.DispatchedMS
			out[id] = d
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// latestDecisionsQuery selects the newest non-audit decision for n item IDs; column renders an
// optional column this store may lack.
func latestDecisionsQuery(column func(string) string, n int) string {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", n), ",")
	return `SELECT item_id, decision_id, action, reason, dispatched_at, ` + column("lane_id") + `, ` + column("run_id") + `,
 ` + column("seat") + `, ` + column("pass_id") + `, ` + column("deferred_by") + ` FROM (
  SELECT d.*, ROW_NUMBER() OVER (PARTITION BY d.item_id ORDER BY d.dispatched_at DESC, d.decision_id DESC) AS n
  FROM dispatches d WHERE d.item_id IN (` + placeholders + `)
   AND d.reason <> 'judge-grant-absent'
   AND NOT (d.action = 'hold' AND (d.reason = 'trunk-foreign-identity' OR d.reason GLOB 'trunk-foreign-identity: *'))
 ) WHERE n = 1`
}

// QueueItem is one non-running, edge-unblocked in-queue item to classify. OwnerOwed is true
// when the item carries an unanswered owner-only criterion.
type QueueItem struct {
	ItemID       string
	BehindCutoff bool
	OwnerOwed    bool
}

// QueueHoldSummary is one group of held queue items sharing a reason, kind, label and class.
type QueueHoldSummary struct {
	Reason string
	Kind   string
	Label  string
	Class  string
	Scope  string
	Count  int
}

// QueueSummary partitions a queue into runnable and held items. Runnable + Held == Total and
// the counts in Holds sum to Held.
type QueueSummary struct {
	Total    int
	Runnable int
	Held     int
	Holds    []QueueHoldSummary
}

const (
	reasonMilestoneCutoff = "held behind milestone cutoff"
	reasonOwnerOnlyOwed   = "owner-only-owed"
	reasonCircuitBreaker  = "retry-circuit-breaker"
)

var breakerCeiling = regexp.MustCompile(`(\d+) failed attempts, (\d+) tokens in generation \(ceiling: (\d+) attempts / (\d+) tokens\)`)

// ClassifyCircuitBreakerKind names the sub-kind of a retry-circuit-breaker reason as
// runhistory.CircuitBreakerState.Reason formats it. A reason that is not a breaker, or one
// whose detail names no trip, has kind "".
func ClassifyCircuitBreakerKind(reason string) string {
	if !strings.HasPrefix(reason, reasonCircuitBreaker) {
		return ""
	}
	tokenTripped, attemptTripped := false, false
	if m := breakerCeiling.FindStringSubmatch(reason); m != nil {
		failed, _ := strconv.Atoi(m[1])
		tokens, _ := strconv.ParseInt(m[2], 10, 64)
		maxAttempts, _ := strconv.Atoi(m[3])
		maxTokens, _ := strconv.ParseInt(m[4], 10, 64)
		tokenTripped = maxTokens > 0 && tokens >= maxTokens
		attemptTripped = maxAttempts > 0 && failed >= maxAttempts
	}
	switch {
	case tokenTripped && attemptTripped:
		return "attempts+token-budget"
	case tokenTripped:
		return "token-budget"
	case attemptTripped:
		return "failed-attempts"
	case strings.Contains(reason, "design-churn:"):
		return "design-churn"
	case strings.Contains(reason, "ping-pong cycles"):
		return "ping-pong"
	case strings.Contains(reason, "non-converging attempts"):
		return "non-converging"
	}
	return ""
}

// queueHoldLabel is the compact token a queue hold is shown by.
func queueHoldLabel(reason, kind string) string {
	switch {
	case reason == reasonMilestoneCutoff:
		return "milestone-cutoff"
	case reason == reasonCircuitBreaker && kind != "":
		return kind
	}
	return reason
}

// isCapacityWait reports whether a base hold reason only waits for a lane or a running agent.
func isCapacityWait(base string) bool {
	switch base {
	case "agent-limit", "backend-capped", "seat-capped", "work-capped", "no-lane":
		return true
	}
	return false
}

// ClassifyQueue partitions items into runnable and held, using the item's recorded decision
// from decisions. A cutoff member is held first. A recorded hold is active unless it is a
// stale owner-only-owed, a ready or moving class, or a live agent-limit, concurrency-cap or
// no-lane capacity wait; an item with an unanswered owner-only criterion is held under owner-only-owed when no
// active hold applies. It is pure: it reads no store.
func ClassifyQueue(items []QueueItem, decisions map[string]ItemDecision) QueueSummary {
	type group struct{ reason, kind, label, class string }
	counts := map[group]int{}
	out := QueueSummary{Total: len(items)}
	hold := func(g group) {
		counts[g]++
		out.Held++
	}
	for _, it := range items {
		if it.BehindCutoff {
			rule := holdrules.For(reasonMilestoneCutoff)
			hold(group{reasonMilestoneCutoff, "", queueHoldLabel(reasonMilestoneCutoff, ""), rule.Class})
			continue
		}
		if d, ok := decisions[it.ItemID]; ok && d.Action == "hold" {
			lifted := d.Reason == reasonOwnerOnlyOwed && !it.OwnerOwed
			if !lifted {
				rule := holdrules.For(d.Reason)
				base := holdrules.BaseReason(d.Reason)
				capacityWait := isCapacityWait(base)
				if rule.Class != "ready" && rule.Class != "moving" && !capacityWait {
					if base == "" {
						base = "unknown"
					}
					kind := ""
					if base == reasonCircuitBreaker {
						kind = ClassifyCircuitBreakerKind(d.Reason)
					}
					hold(group{base, kind, queueHoldLabel(base, kind), rule.Class})
					continue
				}
			}
		}
		if it.OwnerOwed {
			rule := holdrules.For(reasonOwnerOnlyOwed)
			hold(group{reasonOwnerOnlyOwed, "", queueHoldLabel(reasonOwnerOnlyOwed, ""), rule.Class})
			continue
		}
		out.Runnable++
	}
	for g, n := range counts {
		out.Holds = append(out.Holds, QueueHoldSummary{Reason: g.reason, Kind: g.kind, Label: g.label, Class: g.class, Count: n})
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
	if len(out.Holds) == 0 {
		out.Holds = nil
	}
	return out
}
