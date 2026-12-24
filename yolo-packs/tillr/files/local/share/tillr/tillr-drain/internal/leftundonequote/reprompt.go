package leftundonequote

import (
	"context"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// Reprompt returns one re-prompt containing every worker-fixable validation error in a
// left_undone list. It returns "" when the list is accepted or rejected for a reason the worker
// cannot fix in this continuation, such as a non-request item.
func Reprompt(ctx context.Context, storePath, itemID string, entries []item.LeftUndoneEntryInput) (string, error) {
	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer db.Close()
	var prompt string
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		rejection, ok := item.RejectionOf(item.ValidateLeftUndoneEntries(r, itemID, entries))
		if !ok || rejection.Rule == "not-a-request" {
			return nil
		}
		problems, err := validationProblems(r, itemID, entries)
		if err != nil || len(problems) == 0 {
			return err
		}
		words, err := item.RequestWords(r, itemID)
		if err != nil {
			return err
		}
		prompt = fmt.Sprintf(
			"Your LEFT-UNDONE list has %d validation error(s). Fix every error in this one continuation, then end with RESULT: done:\n- %s\n\nAllowed reason values (use exactly one): %s.\n\nSaved request words:\n%s",
			len(problems), strings.Join(problems, "\n- "), allowedReasons(), words,
		)
		return nil
	})
	return prompt, err
}

func validationProblems(r *store.Reader, itemID string, entries []item.LeftUndoneEntryInput) ([]string, error) {
	var problems []string
	for i, entry := range entries {
		if entry.Quote == "" && strings.TrimSpace(entry.CriterionID) == "" {
			problems = append(problems, fmt.Sprintf("left_undone[%d] must name a quote from request_words or a filer criterion_id", i))
		}
		if entry.Quote != "" {
			probe := entry
			probe.CriterionID = ""
			probe.Reason = item.LeftUndoneReasonOtherSeat
			probe.Evidence = "validation probe"
			rej, err := entryRejection(r, itemID, probe)
			if err != nil {
				return nil, err
			}
			if rej == "quote-mismatch" {
				problems = append(problems, fmt.Sprintf("left_undone[%d].quote %q is not found in the saved request words (inline Markdown backticks and whitespace may be omitted)", i, entry.Quote))
			}
		}
		if strings.TrimSpace(entry.CriterionID) != "" {
			probe := entry
			probe.Quote = ""
			probe.Reason = item.LeftUndoneReasonOtherSeat
			probe.Evidence = "validation probe"
			rej, err := entryRejection(r, itemID, probe)
			if err != nil {
				return nil, err
			}
			switch rej {
			case "criterion-standard":
				problems = append(problems, fmt.Sprintf("left_undone[%d].criterion_id %q is a standard criterion; use a filer criterion_id from the request", i, entry.CriterionID))
			case "criterion-unknown":
				problems = append(problems, fmt.Sprintf("left_undone[%d].criterion_id %q is not a filer criterion of this item", i, entry.CriterionID))
			}
		}
		if !item.IsValidLeftUndoneReason(entry.Reason) {
			problems = append(problems, fmt.Sprintf("left_undone[%d].reason %q is invalid; choose exactly one of %s", i, entry.Reason, allowedReasons()))
		}
		if strings.TrimSpace(entry.Evidence) == "" {
			problems = append(problems, fmt.Sprintf("left_undone[%d].evidence must be non-empty", i))
		}
	}
	return problems, nil
}

func entryRejection(r *store.Reader, itemID string, entry item.LeftUndoneEntryInput) (string, error) {
	err := item.ValidateLeftUndoneEntries(r, itemID, []item.LeftUndoneEntryInput{entry})
	if err == nil {
		return "", nil
	}
	if rej, ok := item.RejectionOf(err); ok {
		return rej.Rule, nil
	}
	return "", err
}

func allowedReasons() string {
	return strings.Join([]string{
		item.LeftUndoneReasonOtherSeat,
		item.LeftUndoneReasonTreeDoesNotEstablish,
		item.LeftUndoneReasonTreeContradicts,
		item.LeftUndoneReasonRulingForbids,
	}, ", ")
}
