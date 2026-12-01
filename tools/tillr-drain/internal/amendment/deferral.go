package amendment

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// ReadDeferralSummariesForItems reads deferred-case summaries for the given item IDs.
func ReadDeferralSummariesForItems(r *store.Reader, itemIDs []string) (map[string]*item.DeferralSummary, error) {
	out := map[string]*item.DeferralSummary{}
	for _, id := range itemIDs {
		sum, err := item.ReadDeferralSummary(r, id)
		if err != nil {
			return nil, err
		}
		if sum != nil {
			out[id] = sum
		}
	}
	return out, nil
}

// ReadDeferralOriginsForItems reads origin request & case metadata for any deferred follow-ups.
func ReadDeferralOriginsForItems(r *store.Reader, itemIDs []string) (map[string]*item.DeferralOrigin, error) {
	out := map[string]*item.DeferralOrigin{}
	for _, id := range itemIDs {
		orig, err := item.ReadDeferralOrigin(r, id)
		if err != nil {
			return nil, err
		}
		if orig != nil {
			out[id] = orig
		}
	}
	return out, nil
}

// FormatAmendmentGapsBrief renders recorded item.amendment-gap entries for a follow-up's verifier brief.
func FormatAmendmentGapsBrief(gaps []item.RecordedAmendmentGap) string {
	if len(gaps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Recorded deferred-case gaps for this follow-up\n\n")
	b.WriteString("Verify that each gap recorded against this follow-up is addressed:\n")
	for _, g := range gaps {
		fmt.Fprintf(&b, "- From %s (%s, %s): %s (evidence: %s)\n",
			g.ItemID, g.AmendmentID, g.FollowupLabel, g.Case, strings.Join(g.Evidence, ", "))
	}
	return b.String()
}
