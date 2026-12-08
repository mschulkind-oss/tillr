package item

import (
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr-item/intakemeta"
	"github.com/mschulkind-oss/tillr/store"
)

// IntakeSourceLabel returns the human-readable door name in words for an intake_source value (Section 4).
func IntakeSourceLabel(source string) string {
	return intakemeta.Label(source)
}

// ResolveIntakeSource answers an item's stored intake_source or, when empty on a legacy
// row, resolves it deterministically using the Section 4 first-match backfill order:
// comment -> idea -> split -> request -> doc-triage -> sync-design -> generated -> sync-plan -> sync-block -> apply.
func ResolveIntakeSource(r *store.Reader, itemID string) (string, error) {
	return ResolveIntakeSourceWithDeclared(r, itemID, nil, nil)
}

// ResolveIntakeSourceWithDeclared is ResolveIntakeSource with optional declared-id sets
// from companion plans and item-comment blocks.
func ResolveIntakeSourceWithDeclared(r *store.Reader, itemID string, syncPlanIDs, syncBlockIDs map[string]bool) (string, error) {
	if r == nil {
		return "", Usagef("a store reader is required")
	}
	source, err := intakemeta.ResolveWithDeclared(r, itemID, syncPlanIDs, syncBlockIDs)
	if errors.Is(err, intakemeta.ErrNotFound) {
		return "", Rejectionf("not-found", itemID, "no item %q in this store", itemID)
	}
	if err != nil {
		return "", Internalf("%v", err)
	}
	return source, nil
}

func intakeSourceCommand(source string) string {
	switch source {
	case IntakeSourceSyncDesign, IntakeSourceSyncPlan, IntakeSourceSyncBlock:
		return "tillr item sync"
	case IntakeSourceIdea:
		return "tillr item idea"
	case IntakeSourceComment:
		return "tillr item comments take"
	case IntakeSourceRequest:
		return "tillr item request"
	case IntakeSourceDocTriage:
		return "tillr item doc-triage"
	case IntakeSourceSplit:
		return "split"
	case IntakeSourceGenerated:
		return "generated"
	case IntakeSourceApply:
		return "tillr item apply"
	case IntakeSourceAlertTriage:
		return "alert-triage"
	default:
		return source
	}
}

func acceptedIntakeCommands(sources []string) string {
	seen := make(map[string]bool, len(sources))
	cmds := make([]string, 0, len(sources))
	for _, src := range sources {
		cmd := intakeSourceCommand(src)
		if cmd == "" || seen[cmd] {
			continue
		}
		seen[cmd] = true
		cmds = append(cmds, cmd)
	}
	return strings.Join(cmds, ", ")
}
