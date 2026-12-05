package item

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// generatedRepairPrefixes are the ids of items the loop files itself. They carry no
// request words and no verifier of their own, so a split of one follows
// docs/design/tillr-item-split.md section 7.7 (items with no verifier, trunk fixers first).
var generatedRepairPrefixes = []string{"fixer-main-", "defect-", "flaky-", "revert-main-", "disable-main-", "gate-budget-", "sync-remote-", "rebase-fork-", "item-help-"}

// IsGeneratedRepair reports whether itemID names a loop-generated repair item: one that
// has no saved request words and may be split directly by cause.
func IsGeneratedRepair(itemID string) bool {
	for _, p := range generatedRepairPrefixes {
		if strings.HasPrefix(itemID, p) {
			return true
		}
	}
	return false
}

var redListPattern = regexp.MustCompile(`\(red: ([^)]*)\)`)

// parentFailingSet is the failing checks and tests a generated parent divides: the
// `(red: a, b)` list its criteria name, else the statement's own failing list.
func parentFailingSet(p itemPayload, statement SplitStatement) []string {
	for _, c := range p.Criteria {
		if m := redListPattern.FindStringSubmatch(c.Text); m != nil {
			var out []string
			for _, f := range strings.Split(m[1], ",") {
				if f = strings.TrimSpace(f); f != "" {
					out = append(out, f)
				}
			}
			return out
		}
	}
	return statement.Failing
}

// checkGeneratedSplit holds a split of a generated parent to section 7.7: no part takes
// the donor whole, and every failing check or test the parent divides is owned by exactly
// one part. An unowned or unknown entry refuses the statement whole.
func checkGeneratedSplit(parent string, p itemPayload, statement SplitStatement) error {
	for _, part := range statement.Parts {
		if part.Takes == SplitTakesWhole {
			return Rejectionf("split-generated-whole", parent, "part %q takes the donor whole; a split of generated repair %q may name paths or take nothing", part.Label, parent)
		}
	}
	want := parentFailingSet(p, statement)
	if len(want) == 0 {
		return nil
	}
	owner := map[string]string{}
	for _, part := range statement.Parts {
		for _, f := range part.Failing {
			if !slices.Contains(want, f) {
				return Rejectionf("split-generated-failing", parent, "part %q names %q, which is not among the failing set %s", part.Label, f, strings.Join(want, ", "))
			}
			if prev, ok := owner[f]; ok {
				return Rejectionf("split-generated-failing", parent, "failing entry %q is owned by both %q and %q", f, prev, part.Label)
			}
			owner[f] = part.Label
		}
	}
	for _, f := range want {
		if owner[f] == "" {
			return Rejectionf("split-generated-failing", parent, "failing entry %q is owned by no part", f)
		}
	}
	return nil
}

// generatedSplitWords is the request text a part of a generated parent carries: the
// parent has no words of its own, so the words name the parent, its criteria, and what
// the part leaves to its siblings.
func generatedSplitWords(p itemPayload) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Part of the loop-generated repair %s (%s).\n", p.ItemID, p.Title)
	for _, c := range p.Criteria {
		fmt.Fprintf(&b, "Parent criterion %s: %s\n", c.CriterionID, c.Text)
	}
	b.WriteString("Never edit gate code or check declarations to make a red check disappear, and never add or touch a `tillr: item` declaration block.\n")
	return b.Bytes()
}

// splitPartWordsGenerated adds the part's assigned failing checks to the shared words.
func splitPartWordsGenerated(words []byte, part SplitPart) []byte {
	out := splitPartWords(words, part)
	if len(part.Failing) > 0 {
		out = append(out, []byte(fmt.Sprintf("Assigned failing checks and tests: %s\nThis part's assigned checks and tests must pass with no new failures introduced.\n", strings.Join(part.Failing, ", ")))...)
	}
	return out
}

// isSyncPlanParent reports whether an item came from a plan document: it carries a
// body_ref or its intake source is sync-plan. Such an item has no saved request words.
func isSyncPlanParent(r *store.Reader, p itemPayload) bool {
	if p.BodyRef != "" {
		return true
	}
	src, err := ResolveIntakeSource(r, p.ItemID)
	return err == nil && src == IntakeSourceSyncPlan
}

// syncPlanSplitWords is the request text a part of a sync-plan parent carries: the
// parent has no words of its own, so the words name the parent's title, its plan section
// and design document, and its criteria.
func syncPlanSplitWords(p itemPayload) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "Part of the plan-synced task %s (%s).\n", p.ItemID, p.Title)
	if p.BodyRef != "" {
		fmt.Fprintf(&b, "Task description: read the plan section %s.\n", p.BodyRef)
	}
	if p.DesignDoc != "" {
		fmt.Fprintf(&b, "Design document: %s.\n", p.DesignDoc)
	}
	for _, c := range p.Criteria {
		fmt.Fprintf(&b, "Parent criterion %s: %s\n", c.CriterionID, c.Text)
	}
	return b.Bytes()
}
