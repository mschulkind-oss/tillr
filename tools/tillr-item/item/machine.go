package item

import (
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/statemachine"
)

// DeclaredItemMachine derives the Item state machine from a definition's
// vocabulary. The first declared state, and the ready state, are where an item
// may start; the finished states are terminal. No item state is reclaimable.
//
// Nothing applies the compiled DDL to a live items table yet: live stores stay
// unmigrated until the store adjudication task activates it, so this is only
// ever exercised against isolated fixture stores.
func DeclaredItemMachine(d definition.Definition) statemachine.Declaration {
	if lc, ok := d.LifecycleFor(""); ok {
		return DeclaredItemMachineFor(lc)
	}
	m := statemachine.Declaration{
		Table: "items", IDColumn: "item_id", StateColumn: "state", GenerationColumn: "generation",
		States:   d.AllStates(),
		Terminal: d.AllFinished(),
	}
	return m
}

// DeclaredItemMachineFor derives the Item state machine from one resolved Lifecycle.
func DeclaredItemMachineFor(lc definition.Lifecycle) statemachine.Declaration {
	m := statemachine.Declaration{
		Table: "items", IDColumn: "item_id", StateColumn: "state", GenerationColumn: "generation",
		States:   append([]string(nil), lc.States...),
		Terminal: append([]string(nil), lc.Finished...),
	}
	if len(lc.States) > 0 {
		m.Initial = append(m.Initial, lc.States[0])
	}
	if lc.Ready != "" && (len(lc.States) == 0 || lc.Ready != lc.States[0]) {
		m.Initial = append(m.Initial, lc.Ready)
	}
	for _, t := range lc.Transitions {
		m.Edges = append(m.Edges, statemachine.Edge{From: t.From, To: t.To})
	}
	return m
}
