package amendment

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
)

// OutputPath returns the amendment statement output path inside durableDir.
func OutputPath(durableDir string) string {
	return filepath.Join(durableDir, AmendmentStatementFile)
}

// SplitOutputPath returns the split statement output path inside durableDir.
func SplitOutputPath(durableDir string) string {
	return filepath.Join(durableDir, SplitStatementFile)
}

// BriefTask builds the task section for a design-seat rewrite-call run.
func BriefTask(ctx BriefContext) string {
	amendPath := OutputPath(ctx.DurableDir)
	splitPath := SplitOutputPath(ctx.DurableDir)
	return fmt.Sprintf(
		"Answer rewrite call %s (called by %s for flaws %s). Read the whole request against the flaw list (`config/tillr/request-flaws.json`), not only the reported sentence (P6).\n\n"+
			"No repository edits or commits are required unless a design document decision is missing, changes, or collides with standing rulings.\n\n"+
			"End with exactly one of these four answers:\n"+
			"1. Write an amendment statement JSON (`item.AmendmentStatement`) to `%s`.\n"+
			"2. Write a split statement JSON (`item.SplitStatement`) to `%s` when F5 holds or the candidate must be carved.\n"+
			"3. Answer no-change when the request is right as written by ending your report with:\n"+
			"   NO-AMENDMENT: <non-empty reason>\n"+
			"4. When the request collides with standing rulings or needs an owner product decision, amend the owning design or author and commit a `status: draft` (`stage: DESIGN`) design doc under `docs/design/` with contextualized Vantage `OQ-*` open questions. The roadmap then holds on question-open; never emit conflict-owner or obstacle-owner. Route access and machinery failures to a typed drain-handled reason or deduplicated repair item.",
		ctx.Call.CallID, ctx.Call.Caller, strings.Join(ctx.Call.Flaws, ", "), amendPath, splitPath,
	)
}

// BriefCriteria formats the item's criteria for the design seat, marking any frozen ones.
func BriefCriteria(criteria []Criterion) string {
	var b strings.Builder
	b.WriteString("Account for every non-standard criterion (c5+) in `criteria` (`keep`, `replace`, or `move` to a deferred follow-up); leave c1–c4 unchanged:")
	for _, c := range criteria {
		if c.State != "" {
			fmt.Fprintf(&b, "\n- %s [frozen: %s]: %s", c.CriterionID, c.State, c.Text)
		} else {
			fmt.Fprintf(&b, "\n- %s: %s", c.CriterionID, c.Text)
		}
	}
	return b.String()
}

// BriefFacts builds the facts section for a design-seat rewrite-call run.
func BriefFacts(ctx BriefContext) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Rewrite call: id=%s caller=%s flaws=%s\n", ctx.Call.CallID, ctx.Call.Caller, strings.Join(ctx.Call.Flaws, ", "))
	fmt.Fprintf(&b, "Evidence:\n%s\n", strings.TrimSpace(ctx.Call.Evidence))
	if strings.TrimSpace(ctx.LastRejectionReason) != "" {
		fmt.Fprintf(&b, "\nPrevious malformed-statement rejection reason (fix this before resubmitting):\n%s\n", strings.TrimSpace(ctx.LastRejectionReason))
	}
	if len(ctx.Flaws) > 0 {
		b.WriteString("\nFlaw catalog (config/tillr/request-flaws.json):\n")
		for _, f := range ctx.Flaws {
			kind := "amendable"
			if !f.Amendable {
				kind = "split only (not amendable)"
			}
			fmt.Fprintf(&b, "- %s (%s): %s\n", f.ID, kind, f.Title)
		}
	}
	if len(ctx.EarlierAmendments) > 0 {
		b.WriteString("\nEarlier amendments (newest first):\n")
		for _, am := range ctx.EarlierAmendments {
			fmt.Fprintf(&b, "- %s (seq %d, run %s):\n", am.AmendmentID, am.Seq, am.DesignRunID)
			for _, r := range am.Statement.Reasons {
				fmt.Fprintf(&b, "  reason %s: %s\n", r.Flaw, r.Evidence)
			}
			for _, s := range am.Statement.Scope {
				fmt.Fprintf(&b, "  scope: %s\n", s)
			}
		}
	}
	if strings.TrimSpace(ctx.CandidateDiff) != "" {
		fmt.Fprintf(&b, "\nCandidate diff:\n```diff\n%s\n```\n", strings.TrimSpace(ctx.CandidateDiff))
	}
	if strings.TrimSpace(ctx.RequestWords) != "" {
		fmt.Fprintf(&b, "\nOwner's saved request words (verbatim):\n%s\n", strings.TrimSpace(ctx.RequestWords))
	}
	return strings.TrimSpace(b.String())
}

// BriefSettled builds the settled-rules reminder for a design-seat rewrite-call run.
func BriefSettled(durableDir string) string {
	return fmt.Sprintf(
		"Rules for this amendment run:\n"+
			"- P1: Saved request words never change; every `readings[].quote` must match the saved words byte for byte.\n"+
			"- P3: Nothing is dropped and nothing is added; every non-standard criterion (c5+) must be `keep`, `replace`, or `move` (when deferring cases with `deferred_cases` and mandatory `remaining_followup`).\n"+
			"- Standard criteria (c1–c4) and verdict-frozen criteria may not be replaced.\n"+
			"- On a design/ruling collision, amend the owning design and commit a `status: draft` (`stage: DESIGN`) design doc under `docs/design/` with contextualized Vantage `OQ-*` open questions. The roadmap holds on question-open; never emit conflict-owner or obstacle-owner.\n"+
			"- Write `amendment-statement.json` to `%s`, `split-statement.json` to `%s`, or end with `NO-AMENDMENT: <reason>` or `OBSTACLE: owner`.",
		OutputPath(durableDir), SplitOutputPath(durableDir),
	)
}

// FormatWorkerAmendmentSection renders the current amendment to place above the
// byte-counted saved request words suffix in a worker brief.
func FormatWorkerAmendmentSection(ams []item.Amendment, reps map[string][]item.CriterionReplacement) string {
	if len(ams) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nFollow the newest amendment where readings overlap. Earlier amendments still apply where not superseded.\n")
	for i, am := range ams {
		body := formatAmendmentBody(am, reps[am.AmendmentID], false)
		if i > 0 {
			body = strings.Replace(body, "## Current amendment", "## Earlier amendment", 1)
		}
		b.WriteString(body)
	}
	return b.String()
}

// FormatVerifierAmendmentSection renders the current amendment and every replaced
// criterion's old text, new text, and reason marked *replaced* for a verifier brief.
func FormatVerifierAmendmentSection(ams []item.Amendment, reps map[string][]item.CriterionReplacement) string {
	if len(ams) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(formatAmendmentBody(ams[0], reps[ams[0].AmendmentID], true))
	if len(ams) > 1 {
		b.WriteString("\n### Earlier amendments\n")
		for _, am := range ams[1:] {
			fmt.Fprintf(&b, "- %s (seq %d, run %s)\n", am.AmendmentID, am.Seq, am.DesignRunID)
			for _, rc := range reps[am.AmendmentID] {
				fmt.Fprintf(&b, "  - %s (*replaced*): old=%q -> new=%q (reason: %s)\n", rc.CriterionID, rc.OldText, rc.NewText, rc.Reason)
			}
		}
	}
	return b.String()
}

func formatAmendmentBody(am item.Amendment, replaced []item.CriterionReplacement, includeOld bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n## Current amendment (%s, seq %d)\n", am.AmendmentID, am.Seq)
	fmt.Fprintf(&b, "- Design run: %s\n", am.DesignRunID)
	if len(am.CallIDs) > 0 {
		fmt.Fprintf(&b, "- Calls settled: %s\n", strings.Join(am.CallIDs, ", "))
	}
	if len(am.Statement.Reasons) > 0 {
		b.WriteString("- Reasons:\n")
		for _, r := range am.Statement.Reasons {
			fmt.Fprintf(&b, "  - %s: %s\n", r.Flaw, r.Evidence)
		}
	}
	if len(am.Statement.Readings) > 0 {
		b.WriteString("- Readings:\n")
		for _, rd := range am.Statement.Readings {
			if rd.ShareSeat != "" {
				fmt.Fprintf(&b, "  - Quote %q -> %s (share: %s)\n", rd.Quote, rd.Reading, rd.ShareSeat)
			} else {
				fmt.Fprintf(&b, "  - Quote %q -> %s\n", rd.Quote, rd.Reading)
			}
		}
	}
	if len(am.Statement.Scope) > 0 {
		b.WriteString("- Scope:\n")
		for _, s := range am.Statement.Scope {
			fmt.Fprintf(&b, "  - %s\n", s)
		}
	}
	if len(am.Statement.DeferredCases) > 0 {
		b.WriteString("- Deferred cases:\n")
		for _, dc := range am.Statement.DeferredCases {
			if dc.ExistingItemID != "" {
				fmt.Fprintf(&b, "  - %s (existing item %s): %s\n", dc.Label, dc.ExistingItemID, dc.CaseText)
			} else {
				fmt.Fprintf(&b, "  - %s: %s\n", dc.Label, dc.CaseText)
			}
		}
	}
	if am.Statement.RemainingFollowup != nil {
		rf := am.Statement.RemainingFollowup
		fmt.Fprintf(&b, "- Remaining followup: %s (%s): %s\n", rf.Label, rf.Title, rf.CaseText)
	}
	if len(am.Statement.DesignSections) > 0 {
		fmt.Fprintf(&b, "- Design sections: %s\n", strings.Join(am.Statement.DesignSections, ", "))
	}
	if len(replaced) > 0 {
		b.WriteString("- Replaced/moved criteria:\n")
		for _, rc := range replaced {
			if rc.Action == item.AmendActionMove {
				fmt.Fprintf(&b, "  - %s (*moved* to %s): %s (reason: %s)\n", rc.CriterionID, rc.FollowupID, rc.OldText, rc.Reason)
			} else if includeOld {
				fmt.Fprintf(&b, "  - %s (*replaced*):\n    - Old text: %s\n    - New text: %s\n    - Reason: %s\n", rc.CriterionID, rc.OldText, rc.NewText, rc.Reason)
			} else {
				fmt.Fprintf(&b, "  - %s (*replaced*): %s (reason: %s)\n", rc.CriterionID, rc.NewText, rc.Reason)
			}
		}
	}
	if includeOld && (len(am.Statement.DeferredCases) > 0 || am.Statement.RemainingFollowup != nil) {
		b.WriteString("\n### Deferred-case gap routing\n")
		b.WriteString("Do not refuse this item for a deferred case or an unnamed case outside `scope` when trunk behavior with the candidate matches trunk behavior without it.\n")
		b.WriteString("Record any such gap in the top-level \"deferred_gaps\" array (omit when none):\n")
		b.WriteString("  \"deferred_gaps\": [{\"followup\": \"<label-or-item-id>\", \"case\": \"<one sentence>\", \"evidence\": [\"diff:candidate.diff\"]}]\n")
		b.WriteString("against the owning follow-up (or the remaining_followup for unnamed cases outside `scope`), and mark the criteria done if the stated `scope` is met.\n")
		b.WriteString("DO refuse (not-done) for any regression, unasked-change, missing test, or unmet stated `scope`.\n")
	}
	return b.String()
}
