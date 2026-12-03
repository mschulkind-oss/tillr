// dispatchorder derives each item's dispatch place from the waits recorded on it.
//
// An item that others wait on, through any number of blocked_by edges or item:<id> waits,
// is dispatched ahead of every one of them and inherits their express standing. Nothing
// here writes: the stored rank and express columns are the input and are left alone, and
// the inherited place ends when the waiters finish or release.
package dispatchorder

import "sort"

// PriorityClass orders coarse dispatch buckets. Higher values take precedence;
// ordinary (0) is the zero value.
const (
	ClassOrdinary = 0
	ClassExpress  = 1
	ClassRewrite  = 2
	ClassComment  = 3
	ClassFixer    = 4
)

// ReadyStep orders ready workflow steps by remaining distance to landing within a
// priority class. Higher values are closer to landing; unstarted (0) is the zero value.
const (
	StepUnstarted = 0
	StepWork      = 1
	StepVerify    = 2
)

// Item is one queue row as the planner reads it, in stored queue order.
type Item struct {
	ID             string
	Class          int
	Express        bool
	Finished       bool
	ConflictReturn bool
	ReadyStep      int
}

// Result is the dispatch order and the express standing each item holds for it.
type Result struct {
	// Order lists item ids by dispatch place.
	Order []string
	// Express is each item's own flag or the flag of an unfinished transitive waiter.
	Express map[string]bool
}

// Promote orders items, given in stored queue order, so that every blocker precedes its
// waiters. Waits maps a waiter to the items it waits on. Waiters that are finished and
// blockers that are finished carry no wait. Two items that wait on each other, directly or
// through others, inherit nothing from one another.
//
// The stored position's class (which the caller already encoded in the input order) is
// kept: an item inherits the earliest position among itself and its waiters, so an item a
// trunk repair waits on takes that repair's place ahead of ordinary builds.
func Promote(items []Item, waits map[string][]string) Result {
	pos := make(map[string]int, len(items))
	byID := make(map[string]Item, len(items))
	for i, it := range items {
		pos[it.ID] = i
		byID[it.ID] = it
	}
	// waiters[b] lists the unfinished items waiting on unfinished b.
	waiters := map[string][]string{}
	for w, blockers := range waits {
		wi, ok := byID[w]
		if !ok || wi.Finished {
			continue
		}
		for _, b := range blockers {
			if bi, ok := byID[b]; ok && !bi.Finished && b != w {
				waiters[b] = append(waiters[b], w)
			}
		}
	}
	reach := map[string]map[string]bool{}
	var reachOf func(id string) map[string]bool
	reachOf = func(id string) map[string]bool {
		if r, ok := reach[id]; ok {
			return r
		}
		r := map[string]bool{}
		stack := append([]string(nil), waiters[id]...)
		for len(stack) > 0 {
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if r[n] {
				continue
			}
			r[n] = true
			stack = append(stack, waiters[n]...)
		}
		reach[id] = r
		return r
	}
	selfClass := func(it Item) int {
		c := it.Class
		if it.Express && c < ClassExpress {
			c = ClassExpress
		}
		return c
	}
	place := make(map[string]int, len(items))
	count := make(map[string]int, len(items))
	express := make(map[string]bool, len(items))
	effClass := make(map[string]int, len(items))
	effStep := make(map[string]int, len(items))
	for _, it := range items {
		place[it.ID] = pos[it.ID]
		express[it.ID] = it.Express
		effClass[it.ID] = selfClass(it)
		if !it.Finished {
			effStep[it.ID] = it.ReadyStep
		}
		for w := range reachOf(it.ID) {
			// A waiter that this item also waits on is in a cycle with it: no inheritance.
			if w == it.ID || reachOf(w)[it.ID] {
				continue
			}
			count[it.ID]++
			if pos[w] < place[it.ID] {
				place[it.ID] = pos[w]
			}
			if byID[w].Express {
				express[it.ID] = true
			}
			if wc := selfClass(byID[w]); wc > effClass[it.ID] {
				effClass[it.ID] = wc
			}
			if ws := byID[w].ReadyStep; !byID[w].Finished && ws > effStep[it.ID] {
				effStep[it.ID] = ws
			}
		}
	}
	hasConflictReturn := false
	hasReadyStep := false
	for _, it := range items {
		if !it.Finished && it.ConflictReturn {
			hasConflictReturn = true
		}
		if !it.Finished && it.ReadyStep > StepUnstarted {
			hasReadyStep = true
		}
	}
	separateExpress := hasConflictReturn || hasReadyStep
	tier := func(id string) int {
		if !hasConflictReturn {
			return 0
		}
		if express[id] || count[id] > 0 {
			return 0
		}
		if byID[id].ConflictReturn && !byID[id].Finished {
			return 1
		}
		return 2
	}
	order := make([]string, len(items))
	for i, it := range items {
		order[i] = it.ID
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		ca, cb := effClass[a], effClass[b]
		if !separateExpress {
			if ca == ClassExpress {
				ca = ClassOrdinary
			}
			if cb == ClassExpress {
				cb = ClassOrdinary
			}
		}
		if ca != cb {
			return ca > cb
		}
		if effStep[a] != effStep[b] {
			return effStep[a] > effStep[b]
		}
		if ta, tb := tier(a), tier(b); ta != tb {
			return ta < tb
		}
		if place[a] != place[b] {
			return place[a] < place[b]
		}
		if count[a] != count[b] {
			return count[a] > count[b]
		}
		return pos[a] < pos[b]
	})
	return Result{Order: order, Express: express}
}
