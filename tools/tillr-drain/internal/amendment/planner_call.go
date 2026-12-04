package amendment

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// FlawCallFile is the optional sidecar written by the plan stage on a filed request
// to report flaws from config/tillr/request-flaws.json.
const FlawCallFile = "flaw-call.json"

// PlannerFlawEntry is one flaw reported by the plan stage in flaw-call.json.
type PlannerFlawEntry struct {
	Flaw     string `json:"flaw"`
	Quote    string `json:"quote"`
	Evidence string `json:"evidence"`
}

// PlannerFlawCall is the parsed contents of flaw-call.json.
type PlannerFlawCall struct {
	Flaws []PlannerFlawEntry `json:"flaws"`
}

// PlannerFlawCallError marks an invalid flaw-call.json so settlement refuses it
// immediately back to the plan stage (RefusalPlanOutput).
type PlannerFlawCallError struct {
	Err error
}

func (e PlannerFlawCallError) Error() string { return e.Err.Error() }
func (e PlannerFlawCallError) Unwrap() error { return e.Err }

// ParsePlannerFlawCall decodes and validates flaw-call.json against config/tillr/request-flaws.json.
func ParsePlannerFlawCall(raw []byte) (PlannerFlawCall, error) {
	var call PlannerFlawCall
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&call); err != nil {
		return PlannerFlawCall{}, PlannerFlawCallError{Err: fmt.Errorf("%s: %w", FlawCallFile, err)}
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return PlannerFlawCall{}, PlannerFlawCallError{Err: fmt.Errorf("%s: trailing content", FlawCallFile)}
	}
	if len(call.Flaws) == 0 {
		return PlannerFlawCall{}, PlannerFlawCallError{Err: fmt.Errorf("%s: flaws must name at least one flaw from config/tillr/request-flaws.json", FlawCallFile)}
	}
	for i := range call.Flaws {
		flaw := strings.TrimSpace(call.Flaws[i].Flaw)
		if _, ok := item.LookupFlaw(flaw); !ok {
			return PlannerFlawCall{}, PlannerFlawCallError{Err: fmt.Errorf("%s: flaws[%d].flaw %q is not a flaw in config/tillr/request-flaws.json", FlawCallFile, i, call.Flaws[i].Flaw)}
		}
		call.Flaws[i].Flaw = flaw
		call.Flaws[i].Quote = strings.TrimSpace(call.Flaws[i].Quote)
		call.Flaws[i].Evidence = strings.TrimSpace(call.Flaws[i].Evidence)
		if call.Flaws[i].Evidence == "" {
			return PlannerFlawCall{}, PlannerFlawCallError{Err: fmt.Errorf("%s: flaws[%d].evidence must be non-empty", FlawCallFile, i)}
		}
	}
	return call, nil
}

// FlawIDs returns the deduplicated, sorted flaw IDs from call.
func (c PlannerFlawCall) FlawIDs() []string {
	var out []string
	for _, e := range c.Flaws {
		if !slices.Contains(out, e.Flaw) {
			out = append(out, e.Flaw)
		}
	}
	slices.Sort(out)
	return out
}

// FormatEvidence renders all flaw entries into the rewrite call's evidence string.
func (c PlannerFlawCall) FormatEvidence() string {
	lines := make([]string, 0, len(c.Flaws))
	for _, e := range c.Flaws {
		if e.Quote != "" {
			lines = append(lines, fmt.Sprintf("[%s] %q: %s", e.Flaw, e.Quote, e.Evidence))
		} else {
			lines = append(lines, fmt.Sprintf("[%s]: %s", e.Flaw, e.Evidence))
		}
	}
	return strings.Join(lines, "\n")
}

// RecordPlannerFlawCall records a "planner" rewrite call for a valid flaw-call.json.
func RecordPlannerFlawCall(ctx context.Context, tx *store.Tx, itemID string, call PlannerFlawCall, at time.Time) (item.RewriteCall, bool, error) {
	rc, suppressed, err := RecordRewriteCallIfNew(ctx, tx, item.RewriteCallInput{
		ItemID:   itemID,
		Caller:   item.RewriteCallerPlanner,
		Flaws:    call.FlawIDs(),
		Evidence: call.FormatEvidence(),
		At:       at,
	})
	if err != nil {
		return item.RewriteCall{}, false, PlannerFlawCallError{Err: err}
	}
	return rc, suppressed, nil
}

// AmendmentAltersPlan reports whether an amendment changes scope, criteria, or deferred
// cases in a way that invalidates an existing plan's proposal.json.
func AmendmentAltersPlan(st item.AmendmentStatement) bool {
	if len(st.Scope) > 0 || len(st.DeferredCases) > 0 || st.RemainingFollowup != nil {
		return true
	}
	for _, c := range st.Criteria {
		if c.Action != "" && c.Action != item.AmendActionKeep {
			return true
		}
	}
	return false
}

// FormatPlannerFlawCallInstruction returns the node-brief instruction for flaw-call.json.
// documentBlock marks an item declared by a block in a document: it keeps its existing path,
// so the instruction forbids the request-only flaw call and amendment edits.
func FormatPlannerFlawCallInstruction(flawCallPath string, documentBlock bool) string {
	if documentBlock {
		return fmt.Sprintf(
			"This item is declared by a block in a document, not a filed request: it keeps its existing path. Do not write `%s`, and do not emit amendments, criteria edits, scope edits or any other request-only path edit for it; the loop rejects them as \"not a filed request\". Plan the work as written.\n",
			flawCallPath,
		)
	}
	return fmt.Sprintf(
		"On a filed request, if the request's words or criteria have a flaw from `config/tillr/request-flaws.json` (F1–F7), write `%s` (`{\"flaws\": [{\"flaw\": \"F...\", \"quote\": \"...\", \"evidence\": \"...\"}]}`) to `%s` — either alongside `proposal.json` (planning the rest of the work) or alone when `F5` or a whole-request flaw prevents cutting pieces. No write piece starts until the design seat answers the flaw call.\n",
		FlawCallFile, flawCallPath,
	)
}
