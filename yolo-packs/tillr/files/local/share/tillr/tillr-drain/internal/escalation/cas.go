package escalation

import (
	"slices"

	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// Column names of an escalation row: one row per item, its current rung or hold
// in state, and the generation the compare-and-swap checks.
const (
	escalationIDColumn         = "item_id"
	escalationStateColumn      = "escalation_state"
	escalationGenerationColumn = "generation"
)

// EscalationDeclaration derives the statemap machine an escalation row in table
// obeys from a compiled rung path and the hold IDs a ladder may activate. A rung
// moves forward to any later rung on path, so a [retry] on_exhausted escalation or
// a mid-walk direct_to_owner can skip rungs. Any rung may activate any hold. A hold
// returns to any rung on path (a cleared hold resuming the rung it interrupted) or
// promotes to owner on timeout. Holds that already appear in path and duplicate
// holds are ignored. The path must end at owner, as LadderPath guarantees; an
// empty path declares only the holds and has no initial rung.
func EscalationDeclaration(table string, path, holds []string) statemachine.Declaration {
	var uniqueHolds []string
	for _, hold := range holds {
		if !slices.Contains(path, hold) && !slices.Contains(uniqueHolds, hold) {
			uniqueHolds = append(uniqueHolds, hold)
		}
	}
	states := slices.Concat(path, uniqueHolds)
	var edges []statemachine.Edge
	seen := map[[2]string]bool{}
	addEdge := func(from, to string) {
		if from == to || seen[[2]string{from, to}] {
			return
		}
		seen[[2]string{from, to}] = true
		edges = append(edges, statemachine.Edge{From: from, To: to})
	}
	for i := range path {
		for _, later := range path[i+1:] {
			addEdge(path[i], later)
		}
	}
	for _, rung := range path {
		for _, hold := range uniqueHolds {
			addEdge(rung, hold)
		}
	}
	for _, hold := range uniqueHolds {
		addEdge(hold, Owner)
		for _, rung := range path {
			addEdge(hold, rung)
		}
	}
	d := statemachine.Declaration{
		Table:            table,
		IDColumn:         escalationIDColumn,
		StateColumn:      escalationStateColumn,
		GenerationColumn: escalationGenerationColumn,
		States:           states,
		Edges:            edges,
	}
	if len(path) > 0 {
		d.Initial = []string{path[0]}
	}
	return d
}

// EscalationMoveTx makes one rung promotion, hold activation, or timeout promotion
// inside tx. The move swaps the row only when it is still at req.From with
// req.ExpectedGen, so a second event that read the same generation is refused
// rather than double-promoting or clobbering a hold that already moved. A refusal
// returns *statemachine.RefusalError and the caller's transaction must roll back.
func EscalationMoveTx(tx *store.Tx, d statemachine.Declaration, req statemachine.Request) error {
	return statemachine.TransitionTx(tx, d, req)
}
