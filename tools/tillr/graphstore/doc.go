// Package graphstore is the narrow interface the rest of tillr sees when it reads or
// writes an item graph (tillr-storage.md Section 6), the pure checks that decide
// whether a write is allowed (tillr-graph-is-the-path.md Section 4.3), and a SQLite
// implementation over tools/tillr/store.
//
// The interface names no engine. No method takes a callback, a SQL statement or a
// transaction handle, so a caller cannot put git, file or process work between a
// check and the write it guards: the checks run inside the implementation, as pure
// functions of the graph in memory and the change (fog.go, ready.go).
//
// Every write carries a request id chosen by the caller. A request applied before
// answers with its first answer, both times. A refusal is recorded as an event with
// its reason and does not advance the item's revision.
//
// storetest holds the conformance suite every implementation runs.
package graphstore
