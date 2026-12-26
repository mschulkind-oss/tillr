package item

import (
	"github.com/mschulkind-oss/tillr/handaction"
	"strings"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// MoveReceipt records why a finished state is entered or left and who decided.
// ResolvesVia points to the evidence for entering a finished state.
type MoveReceipt struct {
	Reason      string
	By          string
	ResolvesVia string
	// RequireVerdicts checks stored text-bound verdicts in the move transaction.
	RequireVerdicts bool
	// FinishExistingLanding records an operator's disposition of the remaining work,
	// not a judgement of criteria or a new landing.
	FinishExistingLanding bool
	// FiledBy names who filed an item the move creates. Empty leaves any `filed_by`
	// field of the record itself.
	FiledBy string
	// DedupKey is the idempotence key a created item records on its item.add event.
	DedupKey string
	// IncidentClass names the incident class recorded on the created item's item.add event.
	IncidentClass string
	// IntakeSource names the door that created an item when the record itself omits
	// intake_source. Ignored on updates to existing items.
	IntakeSource string
	// RepairKind names the repair kind of an item the loop files. Only ApplyFiledAsRepair
	// sets it, with IntakeSource generated; it is written once (see cutoffadmission.Decide).
	RepairKind string
	// ReserveApplyIntakeSource is set by the CLI apply face so records claiming any
	// intake_source other than "apply" are refused as intake-source-reserved.
	ReserveApplyIntakeSource bool
	// HandAction is the operator hand-action kind (1 to 7) the caller states. Zero lets
	// the face choose a default when By is the operator; it is never required.
	HandAction handaction.Kind
	// Flags preserves explicit empty CLI arguments for flag-not-stored refusals.
	Flags []string
	// DenyList checks declared allowed_paths read before the store transaction opened.
	DenyList DenyList
	// Checklists holds tracked checklists pre-loaded before the store transaction opened.
	Checklists []Checklist
	// Root is the repository root used when a Go caller omits pre-loaded Checklists.
	Root string
	// conflictRelease permits RecordConflict to return an item to the queue in the same
	// transaction that answers, publishes, or closes its conflict.
	conflictRelease bool
	// WaitReleasedBlocker permits tillr-drain to release a blocked item back to the
	// queue when its holding item closed with a reason naming a landed fix.
	WaitReleasedBlocker string
	// reopenFinished permits tillr-item/sync to reopen a finished item-design-* row
	// when its design document still has an outstanding stage role.
	reopenFinished bool
	// reconcileSyncLanding repairs the item state from a final receipt, not new verdicts.
	reconcileSyncLanding bool
}

func itemDefinition(r *store.Reader) (definition.Definition, error) {
	rec, err := definition.ForReader(r)
	if err != nil {
		return definition.Definition{}, Internalf("reading item lifecycle definition: %v", err)
	}
	return rec.Parsed, nil
}

func checkState(d definition.Definition, lc definition.Lifecycle, itemID, state string) error {
	if frozenStates[state] {
		return Rejectionf("state-frozen", itemID, "%q is a frozen legacy state no transition may write", state)
	}
	if lc.HasState(state) {
		return nil
	}
	return Usagef("%q is not a state in definition %q: want one of %s", state, d.Name, strings.Join(lc.States, ", "))
}

// New items and same-state writes do not move between states. Legacy rows can be
// migrated out of their frozen vocabulary, but no write can move back into it.
func checkMove(d definition.Definition, lc definition.Lifecycle, id, from, to string, receipt MoveReceipt) error {
	if from == "" || from == to || frozenStates[from] {
		return nil
	}
	if !lc.Allows(from, to) {
		// Keep the established Git-landing terminal refusal (including malformed targets).
		// Its policy still comes from the declaration's absence of outgoing moves.
		if d.Name == definition.GitLeanName && lc.IsFinished(from) && from != lc.Closed {
			return terminalRejection(id, from)
		}
		return Rejectionf("transition-not-allowed", id, "item %q cannot move from %q to %q: definition %q does not list that transition", id, from, to, d.Name)
	}
	if lc.IsFinished(from) {
		if strings.TrimSpace(receipt.Reason) == "" {
			return Rejectionf("transition-reason-missing", id, "leaving finished state %q needs --reason", from)
		}
		if strings.TrimSpace(receipt.By) == "" {
			return Usagef("leaving finished state %q needs --by <who>", from)
		}
	}
	return nil
}

// Closed-role moves use the dedicated commands, which preserve the saved state.
func checkClosedTransition(lc definition.Lifecycle, id, from, to string, apply bool) error {
	if from == lc.Closed && (!apply || to != from) {
		return Rejectionf("closed-use-reopen", id, "item %q is closed; use tillr item reopen --item %s --reason <text> --by <who>", id, id)
	}
	if to == lc.Closed && from != lc.Closed {
		return Rejectionf("closed-use-close", id, "use tillr item close --item %s --reason <text> --by <who>", id)
	}
	return nil
}

// FinishHandAction is the hand-action kind an operator's move into a finished state
// records when the command states none: a landing finished from an existing landing,
// or a resolved-elsewhere item, is an item whose fix had already landed (kind 3); any
// other close is the closing of a refused item (kind 2).
func FinishHandAction(state string, receipt MoveReceipt) handaction.Kind {
	if receipt.FinishExistingLanding || state == "resolved-elsewhere" {
		return handaction.CloseLanded
	}
	return handaction.CloseSliced
}
