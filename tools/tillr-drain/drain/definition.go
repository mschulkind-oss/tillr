package drain

import (
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// Direct planner unit fixtures predate definitions. Public Plan always supplies
// the declaration read from its pinned transaction; only those fixtures use this default.
func (p *planner) rules() definition.Definition {
	if p.definition != nil {
		return *p.definition
	}
	return defaultDefinition()
}

func defaultDefinition() definition.Definition { return docintake.DefaultDefinition() }

func lifecycleFor(d definition.Definition, kind string) definition.Lifecycle {
	if lc, ok := d.LifecycleFor(kind); ok {
		return lc
	}
	return definition.Lifecycle{
		States:      d.States,
		Ready:       d.Ready,
		Blocked:     d.Blocked,
		Closed:      d.Closed,
		Finished:    d.Finished,
		Transitions: d.Transitions,
	}
}

func isDesignItem(kind, itemID string) bool {
	if kind != "" {
		return kind == "design"
	}
	return strings.HasPrefix(itemID, "item-design-")
}

func (p *planner) lands() bool                { return p.rules().Completes == "landing" }
func (p *planner) finished(state string) bool { return finishedState(p.rules(), state) }
func (p *planner) finishedFor(kind, state string) bool {
	return lifecycleFor(p.rules(), kind).IsFinished(state)
}

func hasItemsKindColumn(r *store.Reader) (bool, error) {
	if r == nil {
		return false, nil
	}
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return false, err
	}
	return hasKind, nil
}

func readItemStateAndKind(r *store.Reader, itemID string) (state, kind string, err error) {
	hasKind, err := hasItemsKindColumn(r)
	if err != nil {
		return "", "", err
	}
	if hasKind {
		err = r.QueryRow(`SELECT state, COALESCE(kind, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &kind)
		return state, kind, err
	}
	err = r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
	return state, "", err
}

// Ignore persisted landing checks that are not part of this definition, without
// mutating the store or the pending record. Settlement/completion remains the loop's job.
func definitionWork(d definition.Definition, work *pendingWork) *pendingWork {
	copy := *work
	if !holdEnabled(d, ReasonRepairStagingFailed) {
		copy.RepairHold = nil
	}
	if !holdEnabled(d, ReasonGateStallRerun) {
		copy.GateStall = nil
	}
	if !holdEnabled(d, ReasonRedCap) {
		copy.RedCapHold = nil
	}
	if !holdEnabled(d, ReasonTrunkPathDirty) {
		copy.DirtyHold = nil
	}
	if !holdEnabled(d, ReasonTrunkRewritten) {
		copy.Gated = false
	}
	return &copy
}
