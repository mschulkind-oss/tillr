package drain

import (
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-item/item"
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
	return isDesignItemWithSource(kind, "", itemID)
}

func isDesignItemWithSource(kind, intakeSource, itemID string) bool {
	if kind != "" {
		return kind == "design"
	}
	if intakeSource != "" {
		return intakeSource == item.IntakeSourceSyncDesign
	}
	return strings.HasPrefix(itemID, "item-design-")
}

func isCompanionPlanBodyRef(bodyRef string) bool {
	file, _, _ := strings.Cut(bodyRef, "#")
	return strings.HasSuffix(strings.TrimSpace(file), "-plan.md")
}

func isCompanionTaskIDForDoc(itemID, designDoc string) bool {
	if designDoc == "" {
		return false
	}
	prefix := "item-" + companionSlug(designDoc) + "-"
	if !strings.HasPrefix(itemID, prefix) {
		return false
	}
	return itemID != "item-design-"+designSlug(designDoc)
}

func isDesignItemRow(row itemRow) bool {
	if row.Kind != "" {
		return row.Kind == "design"
	}
	if row.IntakeSource != "" {
		return row.IntakeSource == item.IntakeSourceSyncDesign
	}
	if isCompanionPlanBodyRef(row.BodyRef) {
		return false
	}
	if isCompanionTaskIDForDoc(row.ItemID, row.DesignDoc) {
		return false
	}
	return strings.HasPrefix(row.ItemID, "item-design-")
}

func isDesignItemStaged(it stagedItem) bool {
	if it.Kind != "" {
		return it.Kind == "design"
	}
	if it.IntakeSource != "" {
		return it.IntakeSource == item.IntakeSourceSyncDesign
	}
	if isCompanionPlanBodyRef(it.BodyRef) {
		return false
	}
	if isCompanionTaskIDForDoc(it.ItemID, it.DesignDoc) {
		return false
	}
	return strings.HasPrefix(it.ItemID, "item-design-")
}

func (p *planner) lands() bool                { return p.rules().Completes == "landing" }
func (p *planner) finished(state string) bool { return finishedState(p.rules(), state) }
func (p *planner) finishedFor(kind, state string) bool {
	return lifecycleFor(p.rules(), kind).IsFinished(state)
}

func hasItemsColumn(r *store.Reader, name string) (bool, error) {
	if r == nil {
		return false, nil
	}
	var has bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = ?)`, name).Scan(&has); err != nil {
		return false, err
	}
	return has, nil
}

func hasItemsKindColumn(r *store.Reader) (bool, error) {
	return hasItemsColumn(r, "kind")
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
