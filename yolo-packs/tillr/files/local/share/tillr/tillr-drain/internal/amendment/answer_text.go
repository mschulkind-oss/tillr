package amendment

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
)

// AnswerText renders a recorded amendment for the worker that resumes on it: its header,
// the criteria it keeps, replaces or moves (with the replacement text), the readings of the
// saved words and the scope. A resumed worker reads this text, not only the amendment ID.
func AnswerText(am item.Amendment) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Recorded amendment %s (seq %d)", am.AmendmentID, am.Seq)
	s := am.Statement
	if len(s.DesignSections) > 0 {
		b.WriteString(" (design_sections: " + strings.Join(s.DesignSections, ", ") + ")")
	}
	if len(s.Criteria) > 0 {
		ids := make([]string, 0, len(s.Criteria))
		for id := range s.Criteria {
			ids = append(ids, id)
		}
		item.SortCriteria(ids, func(s string) string { return s })
		b.WriteString("\nCriteria (the amended text replaces the criterion of the same ID):")
		for _, id := range ids {
			c := s.Criteria[id]
			fmt.Fprintf(&b, "\n- %s %s", id, c.Action)
			if strings.TrimSpace(c.NewText) != "" {
				b.WriteString(": " + strings.TrimSpace(c.NewText))
			}
		}
	}
	if len(s.Readings) > 0 {
		b.WriteString("\nReadings of the saved words:")
		for _, r := range s.Readings {
			fmt.Fprintf(&b, "\n- %q: %s", r.Quote, r.Reading)
		}
	}
	if len(s.Scope) > 0 {
		b.WriteString("\nScope:")
		for _, sc := range s.Scope {
			b.WriteString("\n- " + sc)
		}
	}
	return b.String()
}
