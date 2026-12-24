package intakemeta

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr/store"
)

// Closed set of intake_source values recording which door created an item (D-IN2).
const (
	SyncDesign  = "sync-design"
	SyncPlan    = "sync-plan"
	SyncBlock   = "sync-block"
	Idea        = "idea"
	Comment     = "comment"
	Request     = "request"
	DocTriage   = "doc-triage"
	Split       = "split"
	Generated   = "generated"
	Apply       = "apply"
	AlertTriage = "alert-triage"
)

const (
	docTriageWorkflow    = "doc-triage@v1"
	designItemPrefix     = "item-design-"
	disabledRepairPrefix = "repair-disabled-"
	addKind              = "item.add"
	syncFiler            = "sync"
)

var itemIDShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

var validSources = map[string]bool{
	SyncDesign:  true,
	SyncPlan:    true,
	SyncBlock:   true,
	Idea:        true,
	Comment:     true,
	Request:     true,
	DocTriage:   true,
	Split:       true,
	Generated:   true,
	Apply:       true,
	AlertTriage: true,
}

var sourceLabels = map[string]string{
	SyncDesign:  "Roadmap design sync",
	SyncPlan:    "Companion-plan task sync",
	SyncBlock:   "Item-comment sync",
	Idea:        "Saved idea",
	Comment:     "Owner review comment",
	Request:     "Request",
	DocTriage:   "Document triage",
	Split:       "Split part",
	Generated:   "Loop repair",
	Apply:       "Structured record",
	AlertTriage: "Alert triage",
}

// Sources returns the closed set of intake_source values in canonical order.
func Sources() []string {
	return []string{
		SyncDesign,
		SyncPlan,
		SyncBlock,
		Idea,
		Comment,
		Request,
		DocTriage,
		Split,
		Generated,
		Apply,
		AlertTriage,
	}
}

// Valid reports whether v is one of the closed intake_source values.
func Valid(v string) bool {
	return validSources[v]
}

// Label returns the human-readable door name in words for an intake_source value (Section 4).
func Label(v string) string {
	if label, ok := sourceLabels[v]; ok {
		return label
	}
	if v == "" {
		return "Unknown"
	}
	return v
}

// ErrNotFound is returned by Resolve / ResolveWithDeclared when the item does not exist.
var ErrNotFound = errors.New("item not found")

// Resolve answers an item's stored intake_source or, when empty on a legacy
// row, resolves it deterministically using the Section 4 first-match backfill order:
// comment -> idea -> split -> request -> doc-triage -> sync-design -> generated -> sync-plan -> sync-block -> apply.
func Resolve(r *store.Reader, itemID string) (string, error) {
	return ResolveWithDeclared(r, itemID, nil, nil)
}

// ResolveWithDeclared is Resolve with optional declared-id sets
// from companion plans and item-comment blocks.
func ResolveWithDeclared(r *store.Reader, itemID string, syncPlanIDs, syncBlockIDs map[string]bool) (string, error) {
	if r == nil {
		return "", errors.New("a store reader is required")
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
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reading intake_source for %q: %w", itemID, err)
	}
	if stored != "" {
		return stored, nil
	}

	// 1. comment
	if docshare.IsCommentItem(itemID) {
		return Comment, nil
	}
	// 2. idea
	hasIdea, err := tableHasItemRow(r, "idea_intake", itemID)
	if err != nil {
		return "", err
	}
	if hasIdea {
		return Idea, nil
	}
	// 3. split (checked before request because split parts also have request_words rows)
	hasSplit, err := isSplitPartRow(r, itemID)
	if err != nil {
		return "", err
	}
	if hasSplit {
		return Split, nil
	}
	// 4. request
	hasRequest, err := tableHasItemRow(r, "request_words", itemID)
	if err != nil {
		return "", err
	}
	if hasRequest {
		return Request, nil
	}
	// 5. doc-triage
	if workflow == docTriageWorkflow {
		return DocTriage, nil
	}
	// 6. sync-design
	if strings.HasPrefix(itemID, designItemPrefix) {
		return SyncDesign, nil
	}
	// 7. generated
	if isGeneratedIntakeID(itemID) {
		return Generated, nil
	}
	// 8. sync-plan
	if syncPlanIDs[itemID] || isCompanionPlanBodyRef(bodyRef) {
		return SyncPlan, nil
	}
	hasPlanWait, err := hasCompanionPlanWait(r, itemID)
	if err != nil {
		return "", err
	}
	if hasPlanWait {
		return SyncPlan, nil
	}
	// 9. sync-block
	if syncBlockIDs[itemID] {
		return SyncBlock, nil
	}
	hasSyncAdd, err := hasSyncFiledAddEvent(r, itemID)
	if err != nil {
		return "", err
	}
	if hasSyncAdd {
		return SyncBlock, nil
	}
	// 10. apply
	return Apply, nil
}

func itemColumns(r *store.Reader) (map[string]bool, error) {
	rows, err := r.Query(`SELECT name FROM pragma_table_info('items')`)
	if err != nil {
		return nil, fmt.Errorf("checking items columns: %w", err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scanning items columns: %w", err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading items columns: %w", err)
	}
	return cols, nil
}

func itemTextColumnExpr(cols map[string]bool, name string) string {
	if cols[name] {
		return `COALESCE(` + name + `, '')`
	}
	return `''`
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
		return false, fmt.Errorf("checking %s for %q: %w", table, itemID, err)
	}
	return found, nil
}

func isSplitPartRow(r *store.Reader, itemID string) (bool, error) {
	rows, err := r.Query(`SELECT parent_id, statement FROM item_splits`)
	if isNoSuchTableErr(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading item_splits for %q: %w", itemID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var parentID, raw string
		if err := rows.Scan(&parentID, &raw); err != nil {
			return false, fmt.Errorf("scanning item_splits for %q: %w", itemID, err)
		}
		var st struct {
			Parts []struct {
				Label  string `json:"label"`
				ItemID string `json:"item_id,omitempty"`
			} `json:"parts"`
		}
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			return false, fmt.Errorf("decoding item_splits for %q: %w", parentID, err)
		}
		for _, p := range st.Parts {
			candidate := p.ItemID
			if candidate == "" {
				sum := sha256.Sum256([]byte(parentID + "\x00" + p.Label))
				candidate = fmt.Sprintf("item-part-%x", sum)
			}
			if candidate == itemID {
				return true, nil
			}
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("reading item_splits for %q: %w", itemID, err)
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
	if strings.HasPrefix(itemID, disabledRepairPrefix) {
		return true
	}
	original, ok := strings.CutPrefix(itemID, "rewrite-")
	return ok && itemIDShape.MatchString(original)
}

func isCompanionPlanBodyRef(bodyRef string) bool {
	if bodyRef == "" {
		return false
	}
	doc := strings.SplitN(bodyRef, "#", 2)[0]
	return strings.HasSuffix(doc, "-plan.md")
}

func hasCompanionPlanWait(r *store.Reader, itemID string) (bool, error) {
	var found bool
	err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM item_question_waits WHERE item_id = ? AND source = 'plan')`, itemID).Scan(&found)
	if isNoSuchTableErr(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("checking item_question_waits for %q: %w", itemID, err)
	}
	return found, nil
}

func hasSyncFiledAddEvent(r *store.Reader, itemID string) (bool, error) {
	var raw string
	err := r.QueryRow(
		`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq ASC LIMIT 1`,
		addKind, itemID,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || isNoSuchTableErr(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading item.add event for %q: %w", itemID, err)
	}
	var payload struct {
		FiledBy string `json:"filed_by"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return false, nil
	}
	return payload.FiledBy == syncFiler, nil
}
