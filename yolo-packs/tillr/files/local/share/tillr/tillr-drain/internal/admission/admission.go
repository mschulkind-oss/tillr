package admission

import "github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"

// Outcome is what admission decided for one fault.
type Outcome string

const (
	// Create files a new investigation under Decision.Key.
	Create Outcome = "create"
	// Join links the fault to an open investigation that already has its cause key.
	Join Outcome = "join"
	// AlreadyLinked means the fault already clears on an open investigation.
	AlreadyLinked Outcome = "already-linked"
)

// Seats that work an investigation item.
const (
	SeatBuild    = "build"
	SeatMechanic = "mechanic"
	SeatDesign   = "design"
)

// SharedSelfKey is the one deduplication key every repair or investigation self-fault joins.
const SharedSelfKey = "drain-self-fault:shared"

// Open is an unfinished investigation item and the deduplication key it was filed under.
type Open struct {
	ItemID string
	Key    string
}

// Input is everything Decide needs; the caller gathers it inside the admission transaction.
type Input struct {
	FaultedItem string
	// Key is the deduplication key the fault's cause files under.
	Key string
	// Linked is the investigation the active fault already clears on, if any.
	Linked string
	// Open lists the unfinished investigation items.
	Open []Open
	// WouldCycle reports whether the investigation already waits on the faulted item, so that
	// a blocked_by edge from the faulted item to it would close a cycle. Nil means never.
	WouldCycle func(investigation string) bool
}

// Decision is the result: the investigation the fault links to and the key it is filed under.
type Decision struct {
	Outcome Outcome
	// ItemID is the investigation joined or already linked; empty for Create.
	ItemID string
	// Key is the deduplication key the investigation is filed under. It is the per-item key
	// when joining the shared key would close a blocked_by cycle.
	Key string
}

// Decide applies the admission rules. It returns AlreadyLinked when the fault's clearing item
// is still open, Join when an open investigation has the cause key and does not cycle, and
// Create otherwise. A cycle on the shared key falls back to a key per faulted item.
func Decide(in Input) Decision {
	if in.Linked != "" {
		if key, ok := keyOf(in.Open, in.Linked); ok {
			return Decision{Outcome: AlreadyLinked, ItemID: in.Linked, Key: key}
		}
	}
	if id, ok := joinable(in, in.Key); ok {
		return Decision{Outcome: Join, ItemID: id, Key: in.Key}
	}
	perItem := in.Key + ":" + in.FaultedItem
	if id, ok := joinable(in, perItem); ok {
		return Decision{Outcome: Join, ItemID: id, Key: perItem}
	}
	for _, o := range in.Open {
		if o.Key == in.Key {
			// An open investigation holds the cause key but joining it would close a cycle.
			return Decision{Outcome: Create, Key: perItem}
		}
	}
	return Decision{Outcome: Create, Key: in.Key}
}

// joinable returns the first open investigation under key that does not cycle back to the
// faulted item.
func joinable(in Input, key string) (string, bool) {
	for _, o := range in.Open {
		if o.Key != key {
			continue
		}
		if in.WouldCycle != nil && in.WouldCycle(o.ItemID) {
			continue
		}
		return o.ItemID, true
	}
	return "", false
}

func keyOf(open []Open, id string) (string, bool) {
	for _, o := range open {
		if o.ItemID == id {
			return o.Key, true
		}
	}
	return "", false
}

// RouteInput says who should work the investigation.
type RouteInput struct {
	// HasDrainSource is whether the repository holds tillr-drain's source.
	HasDrainSource bool
	// SelfFault is whether the faulted item is itself a repair or investigation item.
	SelfFault bool
	// StaleBase is whether the fault is a stale-base hold on a lane. Its investigation is the
	// mechanic's to restage (statemap-liveness section 8.7), whether or not the source is held.
	StaleBase bool
	// Prior lists the investigations already filed for this cause on this item, oldest first.
	Prior []string
}

// Route says which seat works the investigation, and which earlier investigation a returning
// fault names.
type Route struct {
	Seat   string
	Citing string
}

// Routing picks the seat. A repository without the drain's source goes to mechanic, except
// that a stale-base return still follows the third-return rule. A self-fault, or a third
// investigation of one cause on one item, goes to design. A stale-base fault goes to mechanic.
// Every return after the first names the previous investigation (statemap-liveness section
// 8.6).
func Routing(in RouteInput) Route {
	citing := ""
	if n := len(in.Prior); n > 0 {
		citing = in.Prior[n-1]
	}
	switch {
	case in.SelfFault:
		return Route{Seat: SeatDesign, Citing: citing}
	case !in.HasDrainSource && !in.StaleBase:
		return Route{Seat: SeatMechanic, Citing: citing}
	case len(in.Prior) >= 2:
		return Route{Seat: SeatDesign, Citing: citing}
	case in.StaleBase:
		return Route{Seat: SeatMechanic, Citing: citing}
	}
	return Route{Seat: SeatBuild, Citing: citing}
}

// FaultFacts is what the admission rule reads about one active item fault.
type FaultFacts struct {
	Reason    string
	ItemID    string
	ClearKind string
	// NonLanding is set for a loop that does not land work; such a loop admits nothing.
	NonLanding bool
}

// Admits reports whether a fault is admitted to an investigation item (statemap-liveness section
// 8.6). Every reason that holdlifecycle.ClassifyFaultState places in a *_fault_held state is
// admitted, so a reason added later needs no edit here. A fault already linked to a clearing item
// or a check-and-commit fact, a non-landing loop and an item-less fault are not admitted.
func Admits(f FaultFacts) bool {
	return faultHeld(f.Reason) && (f.ClearKind == "" || f.ClearKind == "none") && !f.NonLanding && f.ItemID != ""
}

// faultHeld reports whether reason is an item fault that sits in one of the five *_fault_held
// states. The empty reason and the retry refusals are not item faults.
func faultHeld(reason string) bool {
	if reason == "" {
		return false
	}
	switch holdlifecycle.ClassifyFaultState(reason) {
	case holdlifecycle.StateTransientFaultHeld, holdlifecycle.StateCandidateFaultHeld,
		holdlifecycle.StateTriageFaultHeld, holdlifecycle.StateStaleBaseFaultHeld,
		holdlifecycle.StateNonRetryableFaultHeld:
		return true
	default:
		return false
	}
}

// DeferredAtRaise reports whether a fault is not admitted when it is raised but on a later pass.
// An infrastructure repeat waits for its own automatic recovery first (D-OD21).
func DeferredAtRaise(reason string) bool {
	return reason == holdlifecycle.ReasonInfrastructureRepeat
}

// PassWaits reports whether the per-pass step leaves a fault for now. An infrastructure repeat
// whose recorded backend reads closed waits for its probe. A repeat with no recorded backend does
// not wait, because no probe can then clear it.
func PassWaits(reason, backend string, backendClosed bool) bool {
	return reason == holdlifecycle.ReasonInfrastructureRepeat && backend != "" && backendClosed
}
