package questionwhy_test

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/questionwhy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr/vantage"
)

type source map[string]vantage.DocumentQuestions

func (s source) Document(p string) (vantage.DocumentQuestions, error) { return s[p], nil }

func TestHoldsTitleAndReasonAndTaskText(t *testing.T) {
	t.Parallel()
	src := source{"d.md": {Present: true, Questions: []vantage.Question{{ID: "OQ-1", Title: "Refresh?"}}}}
	waits := &item.QuestionWaits{Refs: []item.QuestionRef{{DocPath: "d.md", QuestionID: "OQ-1", Reason: "assumes manual"}}}
	holds := questionwhy.Holds(src, []string{"d.md#OQ-1", "d.md#OQ-2"}, waits)
	on, why, mover := questionwhy.Task(holds)
	if len(on) != 2 || !strings.Contains(why, `d.md#OQ-1 ("Refresh?") — assumes manual; d.md#OQ-2`) || mover != "owner; answer d.md#OQ-1, d.md#OQ-2" {
		t.Fatalf("%v / %s / %s", on, why, mover)
	}
}

func TestParentListsLandedAndEachWaitingPair(t *testing.T) {
	t.Parallel()
	r := rollup.Design{Design: "docs/design/d.md", Total: 2, Landed: 1, Waiting: 1, Tasks: []rollup.Task{
		{ItemID: "item-d-t1", State: "landed"},
		{ItemID: "item-d-t2", State: "blocked", Questions: []rollup.Question{{Ref: "d.md#OQ-9"}}},
	}}
	on, why := questionwhy.Parent(r)
	if len(on) != 1 || on[0] != "item-d-t2 -> d.md#OQ-9" || !strings.Contains(why, "partly built (1/2 tasks landed: t1)") {
		t.Fatalf("%v / %s", on, why)
	}
}
