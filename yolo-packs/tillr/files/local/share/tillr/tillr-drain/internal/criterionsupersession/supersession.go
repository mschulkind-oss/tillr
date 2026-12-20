package criterionsupersession

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
)

// Format renders every replacement as replaced text, standing text, reason and which
// replacement replaced which, in criterion-id order. It says "replaced" and never "added":
// the prior text is what makes a weakening visible. It answers "" when none exists.
func Format(history map[string][]item.CriterionSupersession) string {
	ids := make([]string, 0, len(history))
	for id, list := range history {
		if len(list) > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	item.SortCriteria(ids, func(id string) string { return id })
	var b strings.Builder
	b.WriteString("\n## Replaced criteria\n\n")
	b.WriteString("These criteria had their text replaced after they were frozen. The replacement is not an added criterion: the standing text below is the bar, and the replaced text is shown so you can see whether the replacement weakens it. Judge the standing text.\n")
	for _, id := range ids {
		list := history[id]
		fmt.Fprintf(&b, "\n### Criterion %s\n", id)
		for _, s := range list {
			fmt.Fprintf(&b, "\n- Replacement %d (by %s at %s): replaced criterion text (hash=%s) with new text (hash=%s)\n", s.Seq, s.By, s.At, s.PriorHash, s.NewHash)
			fmt.Fprintf(&b, "  - Replaced text: %s\n", s.PriorText)
			fmt.Fprintf(&b, "  - Replacing text: %s\n", s.NewText)
			fmt.Fprintf(&b, "  - Reason: %s\n", s.Reason)
		}
		last := list[len(list)-1]
		fmt.Fprintf(&b, "\nStanding text of %s: %s\n", id, last.NewText)
	}
	return b.String()
}

// VerdictStale reports whether a raw judge verdict names, for some criterion, the hash of
// a text that a supersession has since replaced. Such a verdict judged a world that no
// longer stands, so it is discarded and the item judged again.
func VerdictStale(raw []byte, history map[string][]item.CriterionSupersession) bool {
	var out struct {
		Verdicts []struct {
			CriterionID   string `json:"criterion_id"`
			CriterionHash string `json:"criterion_hash"`
		} `json:"verdicts"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return false
	}
	for _, v := range out.Verdicts {
		for _, s := range history[v.CriterionID] {
			if v.CriterionHash != "" && v.CriterionHash == s.PriorHash {
				return true
			}
		}
	}
	return false
}
