package drain

import (
	"bytes"
	"context"
	"fmt"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// leftUndoneQuoteReprompt returns the re-prompt for a left_undone list that names a quote not
// found byte for byte in the saved request words. It returns "" when the quote check accepts
// the list or rejects it for another reason; those refuse as before.
func (l *Loop) leftUndoneQuoteReprompt(ctx context.Context, itemID string, entries []item.LeftUndoneEntryInput) (string, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer db.Close()
	var prompt string
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		rej, ok := item.RejectionOf(item.ValidateLeftUndoneEntries(r, itemID, entries))
		if !ok || rej.Rule != "quote-mismatch" {
			return nil
		}
		words, err := item.RequestWords(r, itemID)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Quote != "" && !bytes.Contains(words, []byte(e.Quote)) {
				prompt = leftUndoneQuotePrompt(e.Quote, words)
				break
			}
		}
		return nil
	})
	return prompt, err
}

// leftUndoneQuotePrompt names the failing quote and carries the saved request words so the
// worker can copy a quote exactly or name a filer criterion instead.
func leftUndoneQuotePrompt(quote string, words []byte) string {
	return fmt.Sprintf(
		"Your LEFT-UNDONE quote %q is not found byte for byte in the saved request words below. "+
			"Copy each quote exactly from these words, or name a filer criterion_id instead, then end with RESULT: done.\n\nSaved request words:\n%s",
		quote, words,
	)
}
