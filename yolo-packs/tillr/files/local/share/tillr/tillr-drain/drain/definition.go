package drain

import (
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr/definition"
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

func (p *planner) lands() bool                { return p.rules().Completes == "landing" }
func (p *planner) finished(state string) bool { return finishedState(p.rules(), state) }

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
