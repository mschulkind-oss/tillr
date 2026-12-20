package criterionsupersession

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// TestFormatOrdersReplacedCriteriaNaturally checks that replaced criteria render c1, c2, c10,
// c16 by criterion number, not lexically (where c10 would come before c2).
func TestFormatOrdersReplacedCriteriaNaturally(t *testing.T) {
	t.Parallel()
	history := map[string][]item.CriterionSupersession{}
	for _, id := range []string{"c16", "c10", "c2", "c1"} {
		history[id] = []item.CriterionSupersession{{CriterionID: id, Seq: 1, PriorText: "old " + id, NewText: "new " + id, Reason: "r"}}
	}
	got := Format(history)
	last := -1
	for _, id := range []string{"c1", "c2", "c10", "c16"} {
		idx := strings.Index(got, "### Criterion "+id+"\n")
		if idx < 0 {
			t.Fatalf("missing section for %s in:\n%s", id, got)
		}
		if idx < last {
			t.Fatalf("section %s out of natural order in:\n%s", id, got)
		}
		last = idx
	}
}
