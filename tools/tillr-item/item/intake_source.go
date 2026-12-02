package item

import (
	"errors"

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
