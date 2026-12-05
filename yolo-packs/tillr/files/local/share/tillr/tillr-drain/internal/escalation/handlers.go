package escalation

import "reflect"

// HandlerRef binds one HandlerID to the live Go function the loop runs for it. Fn is
// a function value (a package function or a method expression), never nil, so a
// registry entry cannot name code that does not exist.
type HandlerRef struct {
	// Doc says in one line what the handler does on a pass.
	Doc string
	Fn  any
}

// LoopHandler is a drain:* handler: a transition Loop.Pass or the planner runs.
type LoopHandler = HandlerRef

// SeatHandler is a seat:* handler: the dispatch builder of a worker or designer seat.
type SeatHandler = HandlerRef

// Bound reports whether the reference carries a non-nil function value.
func (h HandlerRef) Bound() bool {
	if h.Fn == nil {
		return false
	}
	v := reflect.ValueOf(h.Fn)
	return v.Kind() == reflect.Func && !v.IsNil()
}

// NilEntries lists, in map order, the keys of refs whose function is missing.
func NilEntries(refs map[string]HandlerRef) []string {
	var bad []string
	for id, h := range refs {
		if !h.Bound() {
			bad = append(bad, id)
		}
	}
	return bad
}

// BoundaryNoSplitPresentation is how a boundary-scope-escape hold reads once the
// design seat has answered SPLIT-ANSWER: no-split: the candidate is cohesive and the
// item's fence cannot hold it, so the hold climbs the ladder past the designer to
// the whale when one is active and to the owner otherwise.
func BoundaryNoSplitPresentation(route Route, itemID string) (class, where, mover string) {
	fix := "widen the item's allowed_paths to cover the whole change (tillr item apply), then tillr drain retry --item " + itemID + "; or close the item"
	if route.WaitingOn == Whale {
		return "waits on work", "fence", "whale; " + fix + "; promoted to the owner if the whale does not act within the escalation bound"
	}
	return "needs you", "fence", "owner; " + fix
}
