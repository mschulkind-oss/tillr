// Package land is the land utility's contract: its tables, its record kind, and the one
// landing transaction the trunk moves through. It is a package rather than part of main
// because a main package cannot be imported, and the landing transaction is what every
// face composes rather than reimplements.
package land

import (
	"github.com/mschulkind-oss/tillr-gate/gate"
	_ "github.com/mschulkind-oss/tillr-land/schema"
	"github.com/mschulkind-oss/tillr/event"
)

// The record kinds this utility owns or consumes.
const (
	// LandingKind is the record `pass` and `one` emit, and the event the landing
	// transaction appends in the same write as the row. One spelling for both carriers
	// because they name the same fact: the row is what a reader queries, and the event is
	// what a reader follows in stream order.
	LandingKind = "land.landing"
	// ReconciliationFaultKind is the structured reconciliation fault event emitted after
	// startup landing recovery and during publication preflight when ReconcileSnapshot
	// detects (or clears) contradictory tuples.
	ReconciliationFaultKind = "land.reconciliation-fault"
	// VerdictKind is the record `pass` consumes. It is gate's kind, not land's: land reads
	// it from a file and never appends it, so it is deliberately not registered here —
	// registering it would claim a transition land does not make, and would collide with
	// gate's own registration in any process linking both.
	VerdictKind = gate.VerdictKind
)

// Utility is the producer name every record this utility emits carries.
const Utility = "land"

// Version is this utility's producer version. The version set is released together
// (design §11), so this moves with the set rather than on its own.
const Version = "0.1.0"

// Land's tables and columns are registered by the leaf schema package, which this package
// links so every process that links land has them.
//
// init registers land's event kinds. There is no seed materializer: a landing is a
// transaction the lander performs against a repository, so a fixture that seeded one would
// be describing a trunk move that never happened. A store a reader inspects is written by a
// real landing or not at all.
func init() {
	if err := event.Register(LandingKind, "land"); err != nil {
		panic(err)
	}
	if err := event.Register(FaultKind, "land"); err != nil {
		panic(err)
	}
	if err := event.Register(ReconciliationFaultKind, "land"); err != nil {
		panic(err)
	}
}
