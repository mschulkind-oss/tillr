package amendment

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// AmendedSplitCall pairs a settled "amended" split_calls row with the
// amendment's candidate-change requirement so the planner can route the item
// directly to verify or back to the worker's own session.
type AmendedSplitCall struct {
	Call                    item.SplitCall
	AmendmentID             string
	RequiresCandidateChange bool
}

// ReadAmendedSplitCallsForPlanner reads the latest "amended" split call per item
// (filtered by itemIDs when non-empty) and whether its amendment requires a
// candidate edit.
func ReadAmendedSplitCallsForPlanner(r *store.Reader, itemIDs []string) (map[string]AmendedSplitCall, error) {
	out := map[string]AmendedSplitCall{}
	ok, err := tableExists(r, "split_calls")
	if err != nil || !ok {
		return out, err
	}
	var q strings.Builder
	args := []any{item.SplitCallStatusAmended}
	q.WriteString(`SELECT call_id, item_id, caller, run_id, donor_ref, donor_sha, base_sha, signals, status, design_run_id, amendment_id, created_at, answered_at
		FROM split_calls WHERE status=?`)
	if len(itemIDs) > 0 {
		q.WriteString(` AND item_id IN (`)
		for i, id := range itemIDs {
			if i > 0 {
				q.WriteByte(',')
			}
			q.WriteByte('?')
			args = append(args, id)
		}
		q.WriteByte(')')
	}
	q.WriteString(` ORDER BY call_id ASC`)

	rows, err := r.Query(q.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c item.SplitCall
		var rawSignals []byte
		var createdAt, answeredAt string
		if err := rows.Scan(
			&c.CallID, &c.ItemID, &c.Caller, &c.RunID, &c.DonorRef, &c.DonorSHA, &c.BaseSHA,
			&rawSignals, &c.Status, &c.DesignRunID, &c.AmendmentID, &createdAt, &answeredAt,
		); err != nil {
			return nil, err
		}
		if len(rawSignals) > 0 {
			if err := json.Unmarshal(rawSignals, &c.Signals); err != nil {
				return nil, err
			}
		}
		if createdAt != "" {
			if t, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
				c.Timestamp = t
			}
		}
		if answeredAt != "" {
			if t, err := time.Parse(time.RFC3339Nano, answeredAt); err == nil {
				c.AnsweredAt = &t
			}
		}
		out[c.ItemID] = AmendedSplitCall{
			Call:        c,
			AmendmentID: c.AmendmentID,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	amOK, err := tableExists(r, "request_amendments")
	if err != nil || !amOK {
		return out, err
	}
	for id, ac := range out {
		if ac.AmendmentID == "" {
			continue
		}
		var rawStmt []byte
		if err := r.QueryRow(`SELECT statement_json FROM request_amendments WHERE amendment_id=?`, ac.AmendmentID).Scan(&rawStmt); err == nil {
			var st item.AmendmentStatement
			if json.Unmarshal(rawStmt, &st) == nil {
				ac.RequiresCandidateChange = st.RequiresCandidateChange
				out[id] = ac
			}
		}
	}
	return out, nil
}

// SplitCallBriefTaskAddendum appends the amendment answer option to a filed
// request's split-call task prompt.
func SplitCallBriefTaskAddendum(durableDir string) string {
	return fmt.Sprintf(
		"3. Answer with an amendment statement JSON (`item.AmendmentStatement`) written to `%s` when the request has an amendable flaw (F1–F4, F6, F7) or cases to defer (`deferred_cases` with mandatory `remaining_followup`).\n"+
			"   Set `requires_candidate_change` to `false` if the candidate in the lane already meets the amended scope and should go straight to `verify`, or `true` if the worker needs another turn on its own session to edit the candidate.",
		OutputPath(durableDir),
	)
}

// SplitCallBriefFactsAddendum appends the flaw catalog and earlier amendments
// to a filed request's split-call facts section.
func SplitCallBriefFactsAddendum(flaws []item.Flaw, earlier []item.Amendment) string {
	var b strings.Builder
	if len(flaws) > 0 {
		b.WriteString("Flaw catalog (config/tillr/request-flaws.json):\n")
		for _, f := range flaws {
			kind := "amendable"
			if !f.Amendable {
				kind = "split only (not amendable)"
			}
			fmt.Fprintf(&b, "- %s (%s): %s\n", f.ID, kind, f.Title)
		}
	}
	if len(earlier) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("Earlier amendments (newest first):\n")
		for _, am := range earlier {
			fmt.Fprintf(&b, "- %s (seq %d, run %s):\n", am.AmendmentID, am.Seq, am.DesignRunID)
			for _, r := range am.Statement.Reasons {
				fmt.Fprintf(&b, "  reason %s: %s\n", r.Flaw, r.Evidence)
			}
			for _, s := range am.Statement.Scope {
				fmt.Fprintf(&b, "  scope: %s\n", s)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// SplitCallBriefSettledAddendum appends the amendment contract alongside the
// split contract for a filed request's split-call design run.
func SplitCallBriefSettledAddendum(durableDir string) string {
	return fmt.Sprintf(
		"Amendment contract (if answering with `%s` instead of splitting or no-split):\n"+
			"- P1: Saved request words never change; every `readings[].quote` must match the saved words byte for byte.\n"+
			"- P3: Nothing is dropped and nothing is added; every non-standard criterion (c5+) must be `keep`, `replace`, or `move` (when deferring cases with `deferred_cases` and mandatory `remaining_followup`).\n"+
			"- Standard criteria (c1–c4) and verdict-frozen criteria may not be replaced.\n"+
			"- Set `requires_candidate_change: false` to send the kept candidate directly to `verify`, or `requires_candidate_change: true` to return to the worker's own session.",
		OutputPath(durableDir),
	)
}

// ParseSplitCallAmendment inspects a split-call design run's outputs to see
// whether the design seat answered with an amendment statement.
func ParseSplitCallAmendment(amendRaw, splitRaw []byte, noSplit bool, log string) (isAmendment bool, raw []byte, conflictErr string) {
	if len(amendRaw) > 0 {
		if len(splitRaw) > 0 || noSplit {
			return true, nil, "cannot provide both amendment-statement.json and a split or no-split answer"
		}
		return true, amendRaw, ""
	}
	if len(splitRaw) == 0 && !noSplit {
		if fenced, ok := extractFencedJSON(log); ok {
			var probe map[string]json.RawMessage
			if json.Unmarshal(fenced, &probe) == nil {
				_, hasReasons := probe["reasons"]
				_, hasParts := probe["parts"]
				_, hasDecision := probe["decision"]
				if hasReasons && !hasParts && !hasDecision {
					return true, fenced, ""
				}
			}
		}
	}
	return false, nil, ""
}
