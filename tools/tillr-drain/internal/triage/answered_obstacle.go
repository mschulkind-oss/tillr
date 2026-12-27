package triage

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// RepeatedObstacleMarker marks the loop-appended previous obstacle section in a conflict.
const RepeatedObstacleMarker = "\n\nPrevious obstacle before the design answer"

// WorkerConflictReport isolates the worker's own report from loop-appended notes or design
// turns inside a conflict's text.
func WorkerConflictReport(text string) string {
	if strings.HasPrefix(text, runhistory.IdenticalRepeatPrefix) || strings.HasPrefix(text, "Second failed attempt:") {
		if _, blocked, ok := strings.Cut(text, "\n\nBlocked finding:\n"); ok {
			text = blocked
		}
	}
	for _, marker := range []string{
		RepeatedObstacleMarker,
		"\n\nDesign run ",
		"\n\nOwner question: ",
		"\n\nNo item block reference",
		"\n\nThe backend policy",
		"\n\nDeliver the answer",
		"\n\nThis item is a filed request",
		"\n\nQuestion for the owner",
		"\n\nStale base:",
		"\n\nThe worker named a ",
	} {
		if before, _, ok := strings.Cut(text, marker); ok {
			text = before
		}
	}
	return strings.TrimSpace(text)
}

// CollapseSingleLine normalizes whitespace runs to single spaces.
func CollapseSingleLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// RepeatedObstacleActor answers the actor ("owner" or "operator") for a repeated obstacle conflict.
func RepeatedObstacleActor(c item.Conflict) string {
	if ParseObstacle(WorkerConflictReport(c.Text)).Kind == ObstacleOwner {
		return "owner"
	}
	return "operator"
}

// RepeatedAnsweredObstacle answers whether current repeats a previously answered obstacle conflict.
func RepeatedAnsweredObstacle(previous, next item.Conflict, current Obstacle) bool {
	if previous.Status != "closed" || previous.WaitingOn != "build" || previous.QuestionRef != "" ||
		(previous.AnswerHead == "" && previous.DesignRunID == "") || previous.RunID == next.RunID || current.Kind == "" || current.Problem != "" {
		return false
	}
	first := ParseObstacle(WorkerConflictReport(previous.Text))
	if first.Kind != current.Kind || first.Problem != "" {
		return false
	}
	criteria := func(c item.Conflict, o Obstacle) []string {
		if ids := o.List("CRITERIA"); len(ids) != 0 {
			slices.Sort(ids)
			return slices.Compact(ids)
		}
		return c.BlockedCriteria
	}
	if !slices.Equal(criteria(previous, first), criteria(next, current)) {
		return false
	}
	switch current.Kind {
	case ObstacleOwner:
		return sameProse(first, current, "QUESTION")
	case ObstacleSeat:
		return sameProse(first, current, "TRIED") && sameProse(first, current, "MISSING")
	case ObstacleAccess:
		return sameProse(first, current, "MISSING") && sameProse(first, current, "EVIDENCE")
	case ObstacleTrunk:
		return sameProse(first, current, "BASE") && sameList(first, current, "CHECKS") && sameProse(first, current, "EVIDENCE")
	case ObstacleTooling:
		return sameProse(first, current, "COMMAND") && sameProse(first, current, "EVIDENCE") && sameList(first, current, "PATHS")
	default:
		// A distinct obstacle on the same criteria (different evidence, paths or checks)
		// is a new finding the design seat has not answered, not a repeat.
		return sameProse(first, current, "EVIDENCE") && sameList(first, current, "PATHS") && sameList(first, current, "CHECKS")
	}
}

// sameProse reports whether two obstacles state the same prose field, whitespace-normalized.
func sameProse(a, b Obstacle, name string) bool {
	return CollapseSingleLine(a.Field(name)) == CollapseSingleLine(b.Field(name))
}

// sameList reports whether two obstacles list the same entries for a list field.
func sameList(a, b Obstacle, name string) bool {
	return slices.Equal(sortedList(a, name), sortedList(b, name))
}

// sortedList answers a list field's entries sorted and without duplicates.
func sortedList(o Obstacle, name string) []string {
	ids := o.List(name)
	slices.Sort(ids)
	return slices.Compact(ids)
}

// AnsweredObstacleCounts counts answered-obstacle transitions once per conflict.
// The existing conflict journal records the landed answer and its later consumption
// separately. Count the answer transition, once per conflict, not its closure.
func AnsweredObstacleCounts(r *store.Reader) (map[string]int, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind=?
 AND json_extract(payload,'$.status')='answered'
 AND COALESCE(json_extract(payload,'$.answer_head'),'')!=''
 AND COALESCE(json_extract(payload,'$.question_ref'),'')=''`, item.ConflictKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	seen := map[[2]string]bool{}
	for rows.Next() {
		var raw []byte
		var c item.Conflict
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		o := ParseObstacle(WorkerConflictReport(c.Text))
		key := [2]string{c.ItemID, c.ConflictID}
		if !seen[key] && o.Kind != "" && o.Problem == "" {
			seen[key] = true
			counts[c.ItemID]++
		}
	}
	return counts, rows.Err()
}

// AnsweredObstacleCountsForItems counts answered-obstacle transitions once per conflict for itemIDs.
func AnsweredObstacleCountsForItems(r *store.Reader, itemIDs []string) (map[string]int, error) {
	counts := map[string]int{}
	if len(itemIDs) == 0 {
		return counts, nil
	}
	events, err := r.EventsForObjects(0, itemIDs, item.ConflictKind)
	if err != nil {
		return nil, err
	}
	seen := map[[2]string]bool{}
	for _, e := range events {
		var c item.Conflict
		if err := json.Unmarshal(e.Payload, &c); err != nil {
			return nil, err
		}
		if c.Status != "answered" || c.AnswerHead == "" || c.QuestionRef != "" {
			continue
		}
		o := ParseObstacle(WorkerConflictReport(c.Text))
		key := [2]string{c.ItemID, c.ConflictID}
		if !seen[key] && o.Kind != "" && o.Problem == "" {
			seen[key] = true
			counts[c.ItemID]++
		}
	}
	return counts, nil
}
