package amendment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

var errDryRunValidationOK = errors.New("amendment dry-run validation succeeded")

// ObstacleBriefTask builds the task section for a filed-request conflict-design run.
func ObstacleBriefTask(c item.Conflict, conflictJSONPath, durableDir string) string {
	amendPath := OutputPath(durableDir)
	splitPath := SplitOutputPath(durableDir)
	return fmt.Sprintf(
		"Answer conflict %s raised by run %s against a filed request. Your brief is the complete conflict record at %s, and the request's words are saved in the item's request record. Read both before acting.\n\n"+
			"Read the whole request against `config/tillr/request-flaws.json` (P6), not only the reported sentence. This item is a filed request and has no item block: do not add, edit or remove any `<!-- tillr: item … -->` comment, edit a design document under docs/ only when a design decision is missing or changes (§6.4), and do not implement the build work.\n\n"+
			"End with one of these four answers:\n"+
			"1. Write an amendment statement JSON (`item.AmendmentStatement`) to `%s` (naming any changed `design_sections` when a docs/ design document also changed).\n"+
			"2. Write a split statement JSON (`item.SplitStatement`) to `%s` when F5 holds.\n"+
			"3. End with `NO-AMENDMENT: <reason>` (or `NEXT-ACTOR: build`) when the request stands as written.\n"+
			"4. When the request collides with standing rulings or needs owner design rulings, author and commit a `status: draft` (`stage: DESIGN`) design doc under `docs/design/` with explicit Vantage `OQ-*` open questions and end with `NEXT-ACTOR: owner` (or `OBSTACLE: owner` naming the doc); reserve raw `OBSTACLE: owner` (`QUESTION: <question>`) without a draft design doc for genuine non-design operational/access blockers.",
		c.ConflictID, c.RunID, conflictJSONPath, amendPath, splitPath,
	)
}

// ObstacleBriefFacts builds the amendment-context facts for a filed-request conflict-design run.
func ObstacleBriefFacts(c item.Conflict, criteria []Criterion, earlier []item.Amendment, flaws []item.Flaw) string {
	var b strings.Builder
	if len(criteria) > 0 {
		b.WriteString(BriefCriteria(criteria))
		b.WriteString("\n")
	}
	if len(flaws) > 0 {
		b.WriteString("\nFlaw catalog (config/tillr/request-flaws.json):\n")
		for _, f := range flaws {
			kind := "amendable"
			if !f.Amendable {
				kind = "split only (not amendable)"
			}
			fmt.Fprintf(&b, "- %s (%s): %s\n", f.ID, kind, f.Title)
		}
	}
	if len(earlier) > 0 {
		b.WriteString("\nEarlier amendments (newest first):\n")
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

// ObstacleBriefSettled builds the settled-rules reminder for a filed-request conflict-design run.
func ObstacleBriefSettled(durableDir string) string {
	return fmt.Sprintf(
		"Amendment rules for this filed-request conflict:\n"+
			"- P1: Saved request words never change; every `readings[].quote` must match the saved words byte for byte.\n"+
			"- P3: Nothing is dropped and nothing is added; every non-standard criterion (c5+) must be `keep`, `replace`, or `move`.\n"+
			"- P6: Read the whole request against `config/tillr/request-flaws.json`, not only the reported sentence.\n"+
			"- Edit a design document under docs/ only when a design decision is missing or changes (§6.4); cite any changed sections in `design_sections`.\n"+
			"- On a design/ruling collision, author and commit a `status: draft` (`stage: DESIGN`) design doc under `docs/design/` with Vantage `OQ-*` open questions rather than raising raw `OBSTACLE: owner` without a draft doc (reserve raw `OBSTACLE: owner` for non-design operational/access blockers).\n"+
			"- Write `amendment-statement.json` to `%s`, `split-statement.json` to `%s`, or end with `NO-AMENDMENT: <reason>` / `NEXT-ACTOR: build` or `OBSTACLE: owner` / `NEXT-ACTOR: owner`.",
		OutputPath(durableDir), SplitOutputPath(durableDir),
	)
}

// ValidateAmendmentStatement validates raw amendment-statement.json against the store
// without committing any writes.
func ValidateAmendmentStatement(ctx context.Context, dbPath string, in item.AmendmentInput) error {
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.RecordAmendment(ctx, tx, in); err != nil {
			return err
		}
		return errDryRunValidationOK
	})
	if errors.Is(err, errDryRunValidationOK) {
		return nil
	}
	return err
}

// RecordObstacleAmendment records an amendment and marks the conflict answered for build
// in the caller's transaction. Callers set c.AnswerHead beforehand when a docs/ commit landed.
func RecordObstacleAmendment(ctx context.Context, tx *store.Tx, c item.Conflict, runID string, raw []byte, at time.Time) (item.Amendment, item.Conflict, error) {
	am, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
		ItemID:      c.ItemID,
		DesignRunID: runID,
		Statement:   raw,
		At:          at,
	})
	if err != nil {
		return item.Amendment{}, c, err
	}
	c.Status = "answered"
	c.WaitingOn = "build"
	c.DesignRunID = runID
	c.AnswerDetail = fmt.Sprintf("Recorded amendment %s (seq %d)", am.AmendmentID, am.Seq)
	if len(am.Statement.DesignSections) > 0 {
		c.AnswerDetail += " (design_sections: " + strings.Join(am.Statement.DesignSections, ", ") + ")"
	}
	if err := item.RecordConflict(tx, c, at); err != nil {
		return item.Amendment{}, c, err
	}
	return am, c, nil
}

// RecordObstacleNoAmendment marks the conflict answered for build with a NO-AMENDMENT reason
// and no trunk commit.
func RecordObstacleNoAmendment(ctx context.Context, tx *store.Tx, c item.Conflict, runID, reason string, at time.Time) (item.Conflict, error) {
	c.Status = "answered"
	c.WaitingOn = "build"
	c.DesignRunID = runID
	c.AnswerHead = ""
	c.AnswerDetail = "NO-AMENDMENT: " + strings.TrimSpace(reason)
	if err := item.RecordConflict(tx, c, at); err != nil {
		return c, err
	}
	return c, nil
}

// RefuseObstacleStatement raises the conflict again for the design seat with the malformed
// statement error reason.
func RefuseObstacleStatement(ctx context.Context, tx *store.Tx, c item.Conflict, runID, kind, errReason string, at time.Time) (item.Conflict, error) {
	c.Status = "raised"
	c.WaitingOn = "design"
	c.DesignRunID = ""
	c.Text += fmt.Sprintf("\n\nDesign run %s wrote a malformed %s: %s. The design seat is dispatched again on the next pass with this reason in its brief; no retry command is accepted while it waits (tillr drain why).", runID, kind, strings.TrimSpace(errReason))
	if err := item.RecordConflict(tx, c, at); err != nil {
		return c, err
	}
	return c, nil
}
