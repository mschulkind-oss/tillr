package trunkclaim

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Criterion is one criterion of the item the claim says the trunk satisfies.
type Criterion struct {
	ID   string
	Text string
}

// Claim is everything the verifier is given: the item's words and criteria, the
// ancestor commits the claim named, and the trunk tip it judges.
type Claim struct {
	ItemID   string
	RunID    string
	Target   string
	Head     string
	Tree     string
	Output   string
	Seats    string
	Commits  []string
	Words    string
	Criteria []Criterion
	// Trigger names what raised the claim. Empty keeps the post-obstacle wording.
	Trigger string
}

// Brief writes the verifier's brief. The verifier is read-only: its one
// deliverable is the verdict file.
func Brief(c Claim) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Already-on-trunk Closing Check\n\n## Header\nItem: %s; run: %s; seat: verify; target: %s (read-only)\n\n", c.ItemID, c.RunID, c.Target)
	trigger := "A worker or a design seat claims the trunk already satisfies this item."
	if strings.TrimSpace(c.Trigger) != "" {
		trigger = strings.TrimSpace(c.Trigger)
	}
	fmt.Fprintf(&b, "## Task\n%s Act as an independent read-only verifier: judge every criterion below against the trunk tip, and do not take the claim on trust.\n", trigger)
	fmt.Fprintf(&b, "Write your JSON verdict to %s.\n", c.Output)
	fmt.Fprintf(&b, "The object has evaluated_head=%q and verdicts: one entry per criterion with criterion_id, verdict (\"done\" or \"not-done\"), reason, and evidence (the command you ran and its result, or a file locator, non-empty for a done entry).\n", c.Head)
	fmt.Fprintf(&b, "Pass requires every criterion done.\n\n")
	fmt.Fprintf(&b, "## Scope and boundaries\nDo not commit, edit the worktree, modify git refs, or write the store. %s is your only deliverable.\n\n", c.Output)
	fmt.Fprintf(&b, "## Seats\nThese are seats tillr runs as nodes; a worker cannot start one.\n\n%s\n\n", c.Seats)
	fmt.Fprintf(&b, "## Settled decisions\nEvaluate the exact trunk tip %s, accept the claim only if every criterion is independently verified, and remain read-only.\n\n", c.Head)
	fmt.Fprintf(&b, "## Facts carried\n\n### Claimed ancestor commits\n")
	for _, sha := range c.Commits {
		fmt.Fprintf(&b, "- %s\n", sha)
	}
	fmt.Fprintf(&b, "\n### Trunk tip\nevaluated_head=%s, evaluated_tree=%s\n\n### Criteria\n", c.Head, c.Tree)
	for _, cr := range c.Criteria {
		fmt.Fprintf(&b, "- %s: %s\n", cr.ID, cr.Text)
	}
	if strings.TrimSpace(c.Words) != "" {
		fmt.Fprintf(&b, "\n### The item's words\n%s\n", strings.TrimSpace(c.Words))
	}
	fmt.Fprintf(&b, "\n## Method\nInspect the named trunk state and run focused commands that independently establish each criterion. Treat the claim and its commits as leads, not proof.\n\n")
	fmt.Fprintf(&b, "## Verification commands\nRun the checks you need yourself against the trunk tip (%s) using named tests (the specific package and targeted `-run` pattern) that cover the claim. Do not run a whole module suite in a lane or call `go test ./...` on a whole suite directly; leave whole-suite runs to the landing gate. Do not start a test in the background and wait on it. Give your verdict from the commands you ran; a criterion the claim's commits do not satisfy is not-done, with a reason naming what is missing.\n\n", c.Head)
	fmt.Fprintf(&b, "## Report shape\nWrite the verdict JSON to %s, then report RESULT: done.\n\n", c.Output)
	fmt.Fprintf(&b, "## Stop conditions\nStop after writing the verdict with a result for every criterion. If verification cannot establish a criterion, record it as not-done; never modify the worktree, trunk, refs, or store to repair the claim.\n")
	return b.String()
}

// Unmet is one criterion the check did not find met.
type Unmet struct {
	CriterionID string
	Reason      string
}

// Outcome is a reading of the verdict: Pass only when every criterion is done.
type Outcome struct {
	Pass  bool
	Unmet []Unmet
}

type verdictFile struct {
	EvaluatedHead string `json:"evaluated_head"`
	Verdicts      []struct {
		CriterionID string `json:"criterion_id"`
		Verdict     string `json:"verdict"`
		Reason      string `json:"reason"`
		Evidence    string `json:"evidence"`
	} `json:"verdicts"`
}

// Parse reads a verdict file against the item's criteria and the head it must
// evaluate. A malformed file, a file for another head, or an item with no
// criteria is an error: it settles nothing, so nothing closes. A criterion with
// no verdict, a verdict that is not "done", or a done verdict with no evidence is
// unmet.
func Parse(raw []byte, head string, criteria []Criterion) (Outcome, error) {
	if len(criteria) == 0 {
		return Outcome{}, errors.New("the item has no criteria to check")
	}
	var v verdictFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&v); err != nil {
		return Outcome{}, fmt.Errorf("verdict is not JSON: %w", err)
	}
	if v.EvaluatedHead != head {
		return Outcome{}, fmt.Errorf("verdict evaluated %q, not the trunk tip %q", v.EvaluatedHead, head)
	}
	byID := map[string]int{}
	for i, e := range v.Verdicts {
		if _, dup := byID[e.CriterionID]; !dup {
			byID[e.CriterionID] = i
		}
	}
	var out Outcome
	for _, c := range criteria {
		i, ok := byID[c.ID]
		if !ok {
			out.Unmet = append(out.Unmet, Unmet{c.ID, "the check gave no verdict for this criterion"})
			continue
		}
		e := v.Verdicts[i]
		switch {
		case e.Verdict != "done":
			reason := strings.TrimSpace(e.Reason)
			if reason == "" {
				reason = "verdict " + e.Verdict
			}
			out.Unmet = append(out.Unmet, Unmet{c.ID, reason})
		case strings.TrimSpace(e.Evidence) == "":
			out.Unmet = append(out.Unmet, Unmet{c.ID, "marked done with no evidence"})
		}
	}
	out.Pass = len(out.Unmet) == 0
	return out, nil
}

// Findings is the text the item's next worker brief carries after an unmet check.
func Findings(o Outcome, runID string, commits []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The claim that the trunk already satisfies this item (commits %s) was checked by read-only run %s and not upheld. The item stays open; these criteria are unmet:\n", strings.Join(commits, ", "), runID)
	for _, u := range o.Unmet {
		fmt.Fprintf(&b, "- %s: %s\n", u.CriterionID, u.Reason)
	}
	return strings.TrimRight(b.String(), "\n")
}
