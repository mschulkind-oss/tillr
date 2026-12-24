package escalation

import (
	"reflect"

	"github.com/mschulkind-oss/tillr-item/intakemeta"
)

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

// NoSplitConflictPrefix starts the conflict_id of every boundary-no-split conflict. Such a
// conflict never names a document: its remedy is the item's fence. tillr-view reads the
// same prefix from the stored record.
const NoSplitConflictPrefix = "boundary-no-split-"

// NoSplitFenceFix is the fence edit a boundary-no-split hold needs before any retry; see
// NoSplitFenceRemedy for why it depends on the intake source.
func NoSplitFenceFix(intakeSource string) string {
	if intakeSource == intakemeta.SyncDesign || intakeSource == intakemeta.SyncPlan {
		return "update the governing document's tillr:item directive so the item's fence (allowed_paths) covers the whole change"
	}
	return "widen the item's allowed_paths to cover the whole change (tillr item apply)"
}

// NoSplitFenceRemedy is the command line a boundary-no-split hold names for its item. A
// sync-design or sync-plan item's intake_source is reserved by its roadmap sync: tillr item
// apply rejects any intake_source but apply (intake-source-reserved), so the remedy never
// names it for those items. Their fence lives in the governing document's tillr:item
// directive, which the designer or operator updates before a retry.
func NoSplitFenceRemedy(itemID, intakeSource string) string {
	if intakeSource == intakemeta.SyncDesign || intakeSource == intakemeta.SyncPlan {
		return "the designer or owner; update the governing document's tillr:item directive so the item's fence covers the whole change, or retry with the right scope: tillr drain retry --item " + itemID + "; or close the item"
	}
	return "widen the item's allowed_paths to cover the whole change (tillr item apply), then tillr drain retry --item " + itemID + "; or close the item"
}

// BoundaryNoSplitPresentation is how a boundary-scope-escape hold reads once the
// design seat has answered SPLIT-ANSWER: no-split: the candidate is cohesive and the
// item's fence cannot hold it, so the hold climbs the ladder past the designer to
// the whale when one is active and to the owner otherwise. intakeSource is the item's
// intake_source (empty when unknown); see NoSplitFenceRemedy.
func BoundaryNoSplitPresentation(route Route, itemID, intakeSource string) (class, where, mover string) {
	fix := NoSplitFenceRemedy(itemID, intakeSource)
	if route.WaitingOn == Whale {
		return "waits on work", "fence", "whale; " + fix + "; promoted to the owner if the whale does not act within the escalation bound"
	}
	return "needs you", "fence", "owner; " + fix
}
