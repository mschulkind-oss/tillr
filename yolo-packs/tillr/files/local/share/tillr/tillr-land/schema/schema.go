// Package schema registers land's SQLite tables and columns. It is a leaf package that
// imports only the store substrate, so a process that needs land's schema (tillr-store
// init) links it without linking the landing transaction.
package schema

import (
	"github.com/mschulkind-oss/tillr-land/schema/ddl"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// Utility is the owner name land's registrations carry.
const Utility = "land"

// LandDDL is land's tables: design §5.1's logical ownership.
//
// `landings` is the landing record, and it is queue-free: a landing names the item and the
// run it is for, never a candidate row, so a landing is one stateless squash of one
// judged head and there is no queue entry between the gate and the trunk. It carries no
// foreign key at all — items and runs are other utilities' tables, and land's standalone
// faces must not fail in a process where their DDL was never registered, which is exactly
// the independence §5.11 measures.
//
// `candidates` and `landing_attempts` are the retired queue's tables. They are kept, and
// only for a reader: `serveread.go` reads both and the drain reads the attempt chain, and
// a store created before this change hands them a shape they already understand. Nothing
// in this utility writes either one, so a fresh store is created with them empty and a
// reader treats them as history rather than as state. They are retired with the epoch.
const LandDDL = ddl.LandDDL

// init registers land's DDL and columns at package load because the store composes its
// migration list from what was registered.
func init() {
	if err := store.RegisterDDL("land", LandDDL); err != nil {
		panic(err)
	}
	// kind joined landings after it shipped: CREATE TABLE IF NOT EXISTS leaves an existing
	// table alone, so a store written before it gets the column on its next write-open.
	// Every earlier row is a final landing.
	if err := store.RegisterColumn(Utility, "landings", "kind", "TEXT NOT NULL DEFAULT 'final'"); err != nil {
		panic(err)
	}
	for _, col := range []struct{ name, def string }{
		{"kind", "TEXT NOT NULL DEFAULT 'final'"},
		{"state", "TEXT NOT NULL DEFAULT 'prepared'"},
		{"generation", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := store.RegisterColumn(Utility, "landing_claims", col.name, col.def); err != nil {
			panic(err)
		}
	}
	if err := statemachine.RegisterMachine(Utility, "candidate", DeclaredCandidateMachine()); err != nil {
		panic(err)
	}
	if err := statemachine.RegisterMachine(Utility, "landing", DeclaredLandingMachine()); err != nil {
		panic(err)
	}
}
