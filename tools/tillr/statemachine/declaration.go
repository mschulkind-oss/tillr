// Package statemachine declares a table's state machine once and enforces it twice:
// in Go, where Transition checks the edge and its guard, and in SQLite, where
// compiled CHECK and trigger DDL refuse any write that bypasses Go. The package
// knows no particular vocabulary; a utility derives a Declaration from its own.
package statemachine

import (
	"fmt"
	"regexp"
	"slices"

	"github.com/mschulkind-oss/tillr/store"
)

// Guard is the Go-side condition on one edge. It runs inside the transition's
// transaction after the compare-and-swap row is known to match, and an error
// refuses the move.
type Guard func(tx *store.Tx, id, from, to string) error

// Edge is one declared move between two states, optionally guarded.
type Edge struct {
	From  string
	To    string
	Guard Guard
}

// Declaration is one table's machine. Table, IDColumn, StateColumn and
// GenerationColumn name SQL identifiers; the rest is the vocabulary.
type Declaration struct {
	Table            string
	IDColumn         string
	StateColumn      string
	GenerationColumn string
	// States is the closed vocabulary, in declaration order.
	States []string
	// Initial states are the only ones a row may be inserted in.
	Initial []string
	// Terminal states mark finished work. Edges may still leave them.
	Terminal []string
	// Reclaimable states are the only ones a row may be deleted in.
	Reclaimable []string
	Edges       []Edge
}

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Validate refuses a declaration that cannot be compiled or enforced.
func (d Declaration) Validate() error {
	for name, value := range map[string]string{
		"Table": d.Table, "IDColumn": d.IDColumn, "StateColumn": d.StateColumn, "GenerationColumn": d.GenerationColumn,
	} {
		if !identifier.MatchString(value) {
			return fmt.Errorf("statemachine: %s %q is not a SQL identifier", name, value)
		}
	}
	if len(d.States) == 0 {
		return fmt.Errorf("statemachine: %s declares no states", d.Table)
	}
	seen := map[string]bool{}
	for _, s := range d.States {
		if s == "" {
			return fmt.Errorf("statemachine: %s declares an empty state", d.Table)
		}
		if seen[s] {
			return fmt.Errorf("statemachine: %s declares state %q twice", d.Table, s)
		}
		seen[s] = true
	}
	if len(d.Initial) == 0 {
		return fmt.Errorf("statemachine: %s declares no initial state", d.Table)
	}
	for name, subset := range map[string][]string{"initial": d.Initial, "terminal": d.Terminal, "reclaimable": d.Reclaimable} {
		for _, s := range subset {
			if !seen[s] {
				return fmt.Errorf("statemachine: %s %s state %q is not in the vocabulary", d.Table, name, s)
			}
		}
	}
	edges := map[[2]string]bool{}
	for _, e := range d.Edges {
		if !seen[e.From] || !seen[e.To] {
			return fmt.Errorf("statemachine: %s edge %q -> %q leaves the vocabulary", d.Table, e.From, e.To)
		}
		if e.From == e.To {
			return fmt.Errorf("statemachine: %s edge %q -> %q is not a move", d.Table, e.From, e.To)
		}
		key := [2]string{e.From, e.To}
		if edges[key] {
			return fmt.Errorf("statemachine: %s edge %q -> %q is declared twice", d.Table, e.From, e.To)
		}
		edges[key] = true
	}
	return nil
}

// Edge answers the declared edge for a move.
func (d Declaration) Edge(from, to string) (Edge, bool) {
	i := slices.IndexFunc(d.Edges, func(e Edge) bool { return e.From == from && e.To == to })
	if i < 0 {
		return Edge{}, false
	}
	return d.Edges[i], true
}

// HasState reports whether the vocabulary holds the state.
func (d Declaration) HasState(state string) bool { return slices.Contains(d.States, state) }
