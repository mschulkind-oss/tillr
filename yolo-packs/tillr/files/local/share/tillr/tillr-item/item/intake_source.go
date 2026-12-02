package item

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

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
	cols, err := itemColumns(r)
	if err != nil {
		return "", err
	}
	var stored, workflow, bodyRef string
	err = r.QueryRow(
		`SELECT `+itemTextColumnExpr(cols, "intake_source")+`, `+
			itemTextColumnExpr(cols, "workflow")+`, COALESCE(body_ref, '')
		   FROM items WHERE item_id = ?`,
		itemID,
	).Scan(&stored, &workflow, &bodyRef)
	if errors.Is(err, sql.ErrNoRows) {
		return "", Rejectionf("not-found", itemID, "no item %q in this store", itemID)
	}
	if err != nil {
		return "", Internalf("reading intake_source for %q: %v", itemID, err)
	}
	if stored != "" {
		return stored, nil
	}

	// 1. comment
	if IsCommentItem(itemID) {
		return IntakeSourceComment, nil
	}
	// 2. idea
	hasIdea, err := tableHasItemRow(r, "idea_intake", itemID)
	if err != nil {
		return "", err
	}
	if hasIdea {
		return IntakeSourceIdea, nil
	}
	// 3. split (checked before request because split parts also have request_words rows)
	hasSplit, err := isSplitPartRow(r, itemID)
	if err != nil {
		return "", err
	}
	if hasSplit {
		return IntakeSourceSplit, nil
	}
	// 4. request
	hasRequest, err := tableHasItemRow(r, "request_words", itemID)
	if err != nil {
		return "", err
	}
	if hasRequest {
		return IntakeSourceRequest, nil
	}
	// 5. doc-triage
	if workflow == DocTriageWorkflow {
		return IntakeSourceDocTriage, nil
	}
	// 6. sync-design
	if isDesignItemID(itemID) {
		return IntakeSourceSyncDesign, nil
	}
	// 7. generated
	if isGeneratedIntakeID(itemID) {
		return IntakeSourceGenerated, nil
	}
	// 8. sync-plan
	if syncPlanIDs[itemID] || isCompanionPlanBodyRef(bodyRef) {
		return IntakeSourceSyncPlan, nil
	}
	hasPlanWait, err := hasCompanionPlanWait(r, itemID)
	if err != nil {
		return "", err
	}
	if hasPlanWait {
		return IntakeSourceSyncPlan, nil
	}
	// 9. sync-block
	if syncBlockIDs[itemID] {
		return IntakeSourceSyncBlock, nil
	}
	hasSyncAdd, err := hasSyncFiledAddEvent(r, itemID)
	if err != nil {
		return "", err
	}
	if hasSyncAdd {
		return IntakeSourceSyncBlock, nil
	}
	// 10. apply
	return IntakeSourceApply, nil
}

func isNoSuchTableErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

func tableHasItemRow(r *store.Reader, table, itemID string) (bool, error) {
	var found bool
	err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM `+table+` WHERE item_id = ?)`, itemID).Scan(&found)
	if isNoSuchTableErr(err) {
		return false, nil
	}
	if err != nil {
		return false, Internalf("checking %s for %q: %v", table, itemID, err)
	}
	return found, nil
}

func isSplitPartRow(r *store.Reader, itemID string) (bool, error) {
	splits, err := ReadAllSplits(r)
	if err != nil {
		return false, Internalf("reading item_splits for %q: %v", itemID, err)
	}
	for parentID, st := range splits {
		for _, p := range st.Parts {
			if "item-part-"+splitKey(parentID, p.Label) == itemID {
				return true, nil
			}
		}
	}
	return false, nil
}

var generatedItemPrefixes = []string{
	"fixer-main-",
	"flaky-",
	"revert-main-",
	"disable-main-",
	"defect-",
	"gate-budget-",
	"sync-remote-",
	"rebase-fork-",
	"item-help-",
}

func isGeneratedIntakeID(itemID string) bool {
	for _, prefix := range generatedItemPrefixes {
		if strings.HasPrefix(itemID, prefix) {
			return true
		}
	}
	return IsDisabledRepairID(itemID) || ProseRewriteOriginal(itemID) != ""
}

func isCompanionPlanBodyRef(bodyRef string) bool {
	if bodyRef == "" {
		return false
	}
	doc := strings.SplitN(bodyRef, "#", 2)[0]
	return companionParentPath(doc) != ""
}

func hasCompanionPlanWait(r *store.Reader, itemID string) (bool, error) {
	var found bool
	err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM item_question_waits WHERE item_id = ? AND source = 'plan')`, itemID).Scan(&found)
	if isNoSuchTableErr(err) {
		return false, nil
	}
	if err != nil {
		return false, Internalf("checking item_question_waits for %q: %v", itemID, err)
	}
	return found, nil
}

func hasSyncFiledAddEvent(r *store.Reader, itemID string) (bool, error) {
	var raw string
	err := r.QueryRow(
		`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq ASC LIMIT 1`,
		AddKind, itemID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || isNoSuchTableErr(err) {
		return false, nil
	}
	if err != nil {
		return false, Internalf("reading item.add event for %q: %v", itemID, err)
	}
	var payload struct {
		FiledBy string `json:"filed_by"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return false, nil
	}
	return payload.FiledBy == SyncFiler, nil
}
