package drain

import (
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
)

// TestWorkThenJudgePromotedRequestContext verifies that the judge node of a Principle-Zero
// promoted request gets the same promoted task and fixed-criteria scope as the design turn
// and the post-gate landing review, rather than the unpromoted request with all criteria.
func TestWorkThenJudgePromotedRequestContext(t *testing.T) {
	t.Parallel()
	recorded := stagedItem{
		ItemID:   "item-promoted",
		Title:    "Add feature X",
		Seat:     "design",
		Category: "feature",
		Criteria: []struct {
			CriterionID string `json:"criterion_id"`
			Text        string `json:"text"`
		}{
			{CriterionID: "c1", Text: "roadmap placed"},
			{CriterionID: "c2", Text: "design doc linked"},
			{CriterionID: "c3", Text: "plan companion"},
			{CriterionID: "c4", Text: "owner question filed"},
			{CriterionID: "c5", Text: "No fake-backed regression"},
			{CriterionID: "c6", Text: "custom runtime check"},
		},
	}
	judge := StageSpec{
		RunID:                "run-promoted-judge",
		Backend:              "fixture",
		ItemID:               recorded.ItemID,
		Node:                 &WorkflowStage{ID: "judge", Seat: "review", Access: "read_only"},
		PromotedRequestJudge: true,
	}

	t.Run("task keeps the item seat", func(t *testing.T) {
		t.Parallel()
		seat := requestTaskSeat(recorded, judge)
		if seat != "design" {
			t.Fatalf("judge task seat = %q, want design", seat)
		}
		task := docintake.RequestTaskForStaged(t.TempDir(), recorded.ItemID, recorded.Title, recorded.Category, seat, "work-then-judge@v1", "request", "", false, "owner", nil)
		if !strings.Contains(task, "promoted by Principle Zero") {
			t.Fatalf("judge task is not the promoted request task:\n%s", task)
		}
	})

	t.Run("unpromoted judge keeps review seat", func(t *testing.T) {
		t.Parallel()
		plain := judge
		plain.PromotedRequestJudge = false
		if seat := requestTaskSeat(recorded, plain); seat != "review" {
			t.Fatalf("unpromoted judge task seat = %q, want review", seat)
		}
	})

	t.Run("criteria are scoped to the fixed request criteria", func(t *testing.T) {
		t.Parallel()
		values, err := briefValuesFor(recorded, judge, "/wt", "lane worktree", "base", "/lane/durable", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		crit := values.ByName()["CRITERION_1"]
		for _, want := range []string{"[c1]", "2. [c2]", "3. [c3]", "4. [c4]"} {
			if !strings.Contains(crit, want) {
				t.Fatalf("judge criteria missing %q:\n%s", want, crit)
			}
		}
		for _, banned := range []string{"[c5]", "[c6]"} {
			if strings.Contains(crit, banned) {
				t.Fatalf("judge criteria still judge %q:\n%s", banned, crit)
			}
		}
		if !strings.Contains(crit, "**c5:**") || !strings.Contains(crit, "**c6:**") {
			t.Fatalf("judge criteria do not name the deferred criteria:\n%s", crit)
		}
	})

	t.Run("unpromoted judge keeps every criterion", func(t *testing.T) {
		t.Parallel()
		plain := judge
		plain.PromotedRequestJudge = false
		values, err := briefValuesFor(recorded, plain, "/wt", "lane worktree", "base", "/lane/durable", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if crit := values.ByName()["CRITERION_1"]; !strings.Contains(crit, "[c6]") {
			t.Fatalf("unpromoted judge criteria dropped c6:\n%s", crit)
		}
	})
}
