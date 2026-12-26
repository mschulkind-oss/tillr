package admission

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
	// Prior lists the investigations already filed for this cause on this item, oldest first.
	Prior []string
}

// Route says which seat works the investigation, and for a third return which earlier
// investigation it cites.
type Route struct {
	Seat   string
	Citing string
}

// Routing picks the seat. A repository without the drain's source goes to mechanic. A
// self-fault, or a third investigation of one cause on one item, goes to design, and the third
// cites the previous investigation.
func Routing(in RouteInput) Route {
	if !in.HasDrainSource {
		return Route{Seat: SeatMechanic}
	}
	if in.SelfFault {
		return Route{Seat: SeatDesign}
	}
	if len(in.Prior) >= 2 {
		return Route{Seat: SeatDesign, Citing: in.Prior[len(in.Prior)-1]}
	}
	return Route{Seat: SeatBuild}
}
