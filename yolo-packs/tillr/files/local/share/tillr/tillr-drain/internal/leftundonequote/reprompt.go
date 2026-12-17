package leftundonequote

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// Reprompt returns the re-prompt for a left_undone list that ValidateLeftUndoneEntries rejects
// for a quote not found byte for byte in the saved request words of itemID (quote-mismatch), or
// for a criterion_id that is a standard criterion (criterion-standard) or not a filer criterion
// of the item (criterion-unknown), in the store at storePath. The list is validated whole first,
// so the rejection selected is the one the refusal would carry. It returns "" when the list is
// accepted or rejected for another reason; those refuse as before.
func Reprompt(ctx context.Context, storePath, itemID string, entries []item.LeftUndoneEntryInput) (string, error) {
	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer db.Close()
	var prompt string
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		rej, ok := item.RejectionOf(item.ValidateLeftUndoneEntries(r, itemID, entries))
		if !ok {
			return nil
		}
		switch rej.Rule {
		case "quote-mismatch":
			words, err := item.RequestWords(r, itemID)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if e.Quote != "" && !bytes.Contains(words, []byte(e.Quote)) {
					prompt = quotePrompt(e.Quote, words)
					break
				}
			}
		case "criterion-standard", "criterion-unknown":
			cid := failingCriterion(r, itemID, entries)
			if cid == "" {
				return nil
			}
			words, err := item.RequestWords(r, itemID)
			if err != nil {
				return err
			}
			prompt = criterionPrompt(cid, words)
		}
		return nil
	})
	return prompt, err
}

// failingCriterion names the criterion_id of the first entry that ValidateLeftUndoneEntries
// rejects as a standard or unknown criterion. Entries before it passed the whole-list check, so
// the entry found here is the one the whole-list rejection named.
func failingCriterion(r *store.Reader, itemID string, entries []item.LeftUndoneEntryInput) string {
	for _, e := range entries {
		rej, ok := item.RejectionOf(item.ValidateLeftUndoneEntries(r, itemID, []item.LeftUndoneEntryInput{e}))
		if !ok {
			continue
		}
		if rej.Rule == "criterion-standard" || rej.Rule == "criterion-unknown" {
			return strings.TrimSpace(e.CriterionID)
		}
	}
	return ""
}

// quotePrompt names the failing quote and carries the saved request words so the worker can
// copy a quote exactly or name a filer criterion instead.
func quotePrompt(quote string, words []byte) string {
	return fmt.Sprintf(
		"Your LEFT-UNDONE quote %q is not found byte for byte in the saved request words below. "+
			"Copy each quote exactly from these words, or name a filer criterion_id instead, then end with RESULT: done.\n\nSaved request words:\n%s",
		quote, words,
	)
}

// criterionPrompt names the failing criterion_id. Standard criteria (c1..c4) are the same for
// every request and never name a left-undone entry; the worker names a filer criterion or
// omits criterion_id and names the sentence by its quote alone.
func criterionPrompt(criterionID string, words []byte) string {
	return fmt.Sprintf(
		"Your LEFT-UNDONE criterion_id %q is not a filer criterion of this item. Standard criteria (c1..c4) are the same for every request and cannot be named in left_undone. "+
			"Name a filer criterion_id of this item, or omit criterion_id and name the sentence by its quote alone from the saved request words below, then end with RESULT: done.\n\nSaved request words:\n%s",
		criterionID, words,
	)
}
