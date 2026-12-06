package item

import (
	"slices"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

// DeclaredItemMachine derives the Item state machine from a definition's
// vocabulary. The first declared state, and the ready state, are where an item
// may start; the finished states are terminal. No item state is reclaimable.
func DeclaredItemMachine(d definition.Definition) statemachine.Declaration {
	if len(d.Kinds) == 0 {
		if lc, ok := d.LifecycleFor(""); ok {
			return DeclaredItemMachineFor(lc)
		}
	}
	m := statemachine.Declaration{
		Table: "items", IDColumn: "item_id", StateColumn: "state", GenerationColumn: "generation",
		States:   d.AllStates(),
		Terminal: d.AllFinished(),
	}
	seenInitial := map[string]bool{}
	seenEdge := map[[2]string]bool{}
	addLifecycle := func(lc definition.Lifecycle) {
		if len(lc.States) > 0 && !seenInitial[lc.States[0]] {
			seenInitial[lc.States[0]] = true
			m.Initial = append(m.Initial, lc.States[0])
		}
		if lc.Ready != "" && !seenInitial[lc.Ready] {
			seenInitial[lc.Ready] = true
			m.Initial = append(m.Initial, lc.Ready)
		}
		for _, t := range lc.Transitions {
			key := [2]string{t.From, t.To}
			if !seenEdge[key] {
				seenEdge[key] = true
				m.Edges = append(m.Edges, statemachine.Edge{From: t.From, To: t.To})
			}
		}
	}
	if lc, ok := d.LifecycleFor(""); ok {
		addLifecycle(lc)
	}
	for kind := range d.Kinds {
		if lc, ok := d.LifecycleFor(kind); ok {
			addLifecycle(lc)
		}
	}
	slices.Sort(m.Initial)
	return m
}

func reinstallItemTriggersIfActivated(tx *store.Tx, d definition.Definition) error {
	var activated int
	if err := tx.QueryRow(`SELECT count(*) FROM machine_activations WHERE machine_name = 'item'`).Scan(&activated); err != nil {
		return nil // pre-activation or minimal table
	}
	if activated == 0 {
		return nil
	}
	ddl, err := statemachine.CompileSQLiteDDL(DeclaredItemMachine(d))
	if err != nil {
		return err
	}
	for _, name := range []string{"items_sm_insert", "items_sm_update", "items_sm_delete"} {
		if _, err := tx.Exec("DROP TRIGGER IF EXISTS " + name); err != nil {
			return err
		}
	}
	for _, trig := range ddl.Triggers {
		if _, err := tx.Exec(trig); err != nil {
			return err
		}
	}
	return nil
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
