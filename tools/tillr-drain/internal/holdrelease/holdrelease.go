package holdrelease

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// ReleasedKind is appended once per hold reason that held one or more open
// items before a loop start and no longer applies on the first pass.
const ReleasedKind = "drain.hold-released"

func init() {
	if err := event.Register(ReleasedKind, "drain"); err != nil {
		panic(err)
	}
}

// PlannedDecision is the planner's current decision for one open item.
type PlannedDecision struct {
	ItemID string
	Action string
	Reason string
	Seat   string
}

// Outcome records what now decides one released item.
type Outcome struct {
	ItemID string `json:"item_id"`
	Action string `json:"action"`
	Reason string `json:"reason"`
	Seat   string `json:"seat,omitempty"`
}

// DecisionCount summarizes how many released items moved to each (action, reason).
type DecisionCount struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// Release describes all open items released from one prior hold reason.
type Release struct {
	Reason    string          `json:"reason"`
	Count     int             `json:"count"`
	Items     []string        `json:"items"`
	Decisions []DecisionCount `json:"decisions"`
	Outcomes  []Outcome       `json:"outcomes"`
}

// FormatLine renders the single operator-visible report line for one released hold reason.
func (r Release) FormatLine() string {
	itemWord := "items"
	if r.Count == 1 {
		itemWord = "item"
	}
	parts := make([]string, 0, len(r.Decisions))
	for _, d := range r.Decisions {
		parts = append(parts, fmt.Sprintf("%d %s (%s)", d.Count, d.Action, d.Reason))
	}
	return fmt.Sprintf("loop: hold reason %s no longer applies to %d %s (%s): now %s",
		r.Reason, r.Count, itemWord, strings.Join(r.Items, ", "), strings.Join(parts, ", "))
}

// Detect compares each open item's latest recorded decision in dispatches with
// the planner's current decision, returning one Release per prior hold reason
// that no longer holds at least one open item.
func Detect(r *store.Reader, open []PlannedDecision) ([]Release, error) {
	if len(open) == 0 {
		return nil, nil
	}
	rows, err := r.Query(`WITH latest AS (
  SELECT item_id, action, reason,
         row_number() OVER (PARTITION BY item_id ORDER BY dispatched_at DESC, rowid DESC) AS newest
  FROM dispatches
)
SELECT item_id, action, reason FROM latest WHERE newest = 1`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") && strings.Contains(err.Error(), "dispatches") {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()

	lastHold := make(map[string]string)
	for rows.Next() {
		var itemID, action, reason string
		if err := rows.Scan(&itemID, &action, &reason); err != nil {
			return nil, err
		}
		if action == "hold" && reason != "" {
			lastHold[itemID] = reason
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(lastHold) == 0 {
		return nil, nil
	}

	byReason := make(map[string][]PlannedDecision)
	for _, d := range open {
		prev, ok := lastHold[d.ItemID]
		if !ok {
			continue
		}
		if d.Action == "hold" && d.Reason == prev {
			continue
		}
		byReason[prev] = append(byReason[prev], d)
	}
	if len(byReason) == 0 {
		return nil, nil
	}

	reasons := make([]string, 0, len(byReason))
	for reason := range byReason {
		reasons = append(reasons, reason)
	}
	slices.Sort(reasons)

	releases := make([]Release, 0, len(reasons))
	for _, reason := range reasons {
		group := byReason[reason]
		items := make([]string, 0, len(group))
		outcomes := make([]Outcome, 0, len(group))
		type decKey struct{ action, reason string }
		counts := make(map[decKey]int)
		for _, d := range group {
			items = append(items, d.ItemID)
			outcomes = append(outcomes, Outcome{
				ItemID: d.ItemID,
				Action: d.Action,
				Reason: d.Reason,
				Seat:   d.Seat,
			})
			counts[decKey{d.Action, d.Reason}]++
		}
		decisions := make([]DecisionCount, 0, len(counts))
		for k, n := range counts {
			decisions = append(decisions, DecisionCount{
				Action: k.action,
				Reason: k.reason,
				Count:  n,
			})
		}
		slices.SortFunc(decisions, func(a, b DecisionCount) int {
			if a.Count != b.Count {
				return b.Count - a.Count
			}
			if a.Action != b.Action {
				return strings.Compare(a.Action, b.Action)
			}
			return strings.Compare(a.Reason, b.Reason)
		})
		releases = append(releases, Release{
			Reason:    reason,
			Count:     len(group),
			Items:     items,
			Decisions: decisions,
			Outcomes:  outcomes,
		})
	}
	return releases, nil
}

// Record appends one ReleasedKind event per Release inside tx.
func Record(tx *store.Tx, releases []Release, at time.Time) error {
	for _, rel := range releases {
		body, err := json.Marshal(rel)
		if err != nil {
			return err
		}
		reason := rel.Reason
		if _, err := tx.Append(event.Event{
			Kind:       ReleasedKind,
			ObjectType: "hold-reason",
			ObjectID:   &reason,
			Payload:    body,
			At:         at.UTC(),
		}); err != nil {
			return err
		}
	}
	return nil
}
