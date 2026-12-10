// Package handaction names the seven kinds of operator hand action of
// docs/design/operator-decisions-inside-tillr.md (section 5) and counts the ones an
// event log records.
//
// An operator hand action is a change the operator made by hand that a tillr program
// is meant to take over. Each event such an action writes carries a `hand_action`
// field holding the kind's number, `1` to `7`. Recording the kind never refuses a
// command: a command whose actor is not the operator records no kind, and an
// operator's command records one without needing a flag.
package handaction

import (
	"fmt"
	"strconv"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// Operator is the actor name whose actions are hand actions.
const Operator = "operator"

// Field is the payload key every recording event carries.
const Field = "hand_action"

// Kind is one of the seven hand-action kinds, numbered as in the design's table.
type Kind int

// The seven kinds.
const (
	Answer        Kind = 1 // answering a hold with a technical decision
	CloseSliced   Kind = 2 // closing an item refused on unrelated findings and refiling it in slices
	CloseLanded   Kind = 3 // closing an item whose fix had already landed
	ClearFault    Kind = 4 // clearing a fault, or closing an item whose fault returned
	ClearStuck    Kind = 5 // clearing a stuck state by hand
	MoveBlocker   Kind = 6 // moving a blocking defect to the front
	FileReadyWork Kind = 7 // filing ready work when no item waited for a lane
)

var names = map[Kind]string{
	Answer:        "answer-hold",
	CloseSliced:   "close-sliced",
	CloseLanded:   "close-landed",
	ClearFault:    "clear-fault",
	ClearStuck:    "clear-stuck-state",
	MoveBlocker:   "move-blocker",
	FileReadyWork: "file-ready-work",
}

// Kinds lists every kind in order.
func Kinds() []Kind {
	return []Kind{Answer, CloseSliced, CloseLanded, ClearFault, ClearStuck, MoveBlocker, FileReadyWork}
}

// Valid reports whether k is one of the seven.
func (k Kind) Valid() bool { return k >= Answer && k <= FileReadyWork }

// String names the kind for status output.
func (k Kind) String() string {
	if n, ok := names[k]; ok {
		return n
	}
	return "kind-" + strconv.Itoa(int(k))
}

// IsOperator reports whether by names the operator, ignoring case.
func IsOperator(by string) bool {
	return len(by) == len(Operator) && lower(by) == Operator
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// For answers the kind to record: k when by is the operator, otherwise zero (nothing
// recorded). An operator action with an unset or invalid kind records def.
func For(by string, k, def Kind) Kind {
	if !IsOperator(by) {
		return 0
	}
	if k.Valid() {
		return k
	}
	return def
}

// Parse reads a `--hand-action` flag value: empty is zero, otherwise 1 to 7.
func Parse(s string) (Kind, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || !Kind(n).Valid() {
		return 0, fmt.Errorf("hand action %q is not a kind: want a number from 1 to 7", s)
	}
	return Kind(n), nil
}

// Counts is the number of recorded hand actions of each kind.
type Counts map[Kind]int

// Total sums every kind.
func (c Counts) Total() (n int) {
	for _, v := range c {
		n += v
	}
	return n
}

// Summary is one line naming each kind with a nonzero count, or "none" when no hand
// action was recorded.
func (c Counts) Summary() string {
	out := ""
	for _, k := range Kinds() {
		if c[k] == 0 {
			continue
		}
		if out != "" {
			out += ", "
		}
		out += fmt.Sprintf("%d %s (%d)", c[k], k, int(k))
	}
	if out == "" {
		return "none"
	}
	return out
}

// DayBounds returns the UTC day containing now as [start, end).
func DayBounds(now time.Time) (time.Time, time.Time) {
	u := now.UTC()
	start := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 0, 1)
}

// EventKinds lists every event kind whose payload can carry a hand_action field.
// Scoping CountDay to these kinds lets SQLite use events_by_kind instead of
// scanning the entire events table (which is dominated by run.child-session and
// periodic telemetry rows).
var EventKinds = []string{
	"item.add",
	"item.update",
	"drain.item-fault-cleared",
	"drain.verify-triage.reset",
	"drain.candidate-regate",
}

// CountDayQuery is the indexed SQL query used by CountDay.
const CountDayQuery = `SELECT CAST(json_extract(payload, '$.hand_action') AS INTEGER), count(*)
		   FROM events
		  WHERE kind IN (?, ?, ?, ?, ?)
		    AND ts >= ? AND ts < ?
		    AND json_type(payload, '$.hand_action') = 'integer'
		  GROUP BY 1`

// CountDay counts the hand actions recorded in the UTC day containing now.
func CountDay(r *store.Reader, now time.Time) (Counts, error) {
	start, end := DayBounds(now)
	rows, err := r.Query(
		CountDayQuery,
		EventKinds[0], EventKinds[1], EventKinds[2], EventKinds[3], EventKinds[4],
		start.UnixMilli(), end.UnixMilli(),
	)
	if err != nil {
		return nil, fmt.Errorf("counting hand actions: %w", err)
	}
	defer rows.Close()
	out := Counts{}
	for rows.Next() {
		var k, n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		if Kind(k).Valid() {
			out[Kind(k)] += n
		}
	}
	return out, rows.Err()
}
