package drain

import (
	"strings"
	"testing"
	"time"
)

// A filed request's brief lists each criterion with its criterion_id, so a worker names the
// exact slug that `left_undone` and $TILLR_PROGRESS_FILE accept.
func TestFiledRequestBriefCriteriaCarryCriterionIDs(t *testing.T) {
	recorded := refusalStagedItem("item-ids")
	recorded.Criteria = append(recorded.Criteria, struct {
		CriterionID string `json:"criterion_id"`
		Text        string `json:"text"`
	}{CriterionID: "c2", Text: "the second criterion of item-ids"})
	values, err := briefValuesFor(recorded, refusalSpec(recorded.ItemID), "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var criteria string
	for _, v := range values {
		if v.Placeholder == "CRITERION_1" {
			criteria = v.Text
		}
	}
	want := "[c1] the first criterion of item-ids\n2. [c2] the second criterion of item-ids"
	if criteria != want {
		t.Fatalf("CRITERION_1 = %q, want %q", criteria, want)
	}
}
