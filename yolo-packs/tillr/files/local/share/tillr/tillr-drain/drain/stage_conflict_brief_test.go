package drain

import (
	"strings"
	"testing"
	"time"
)

// A conflict-fix brief for a candidate the loop retired names the pinned prepared head as
// the loop's commit and tells the worker to re-apply only its own head.
func TestAConflictBriefForARetiredCandidateSaysNotToReapplyTheRetirement(t *testing.T) {
	t.Parallel()
	retired := conflictTask(stagedItem{Title: "t"}, ConflictBrief{HeadSHA: "worker1", TrunkSHA: "trunk1", OriginalRunID: "run-a", PreparedHead: "prepared1"}, false)
	if !strings.Contains(retired, "Re-apply worker1 only, not the pinned ref") || !strings.Contains(retired, "prepared1") {
		t.Fatalf("the retired brief does not separate the loop's commit: %s", retired)
	}
	plain := conflictTask(stagedItem{Title: "t"}, ConflictBrief{HeadSHA: "worker1", TrunkSHA: "trunk1", OriginalRunID: "run-a"}, false)
	if strings.Contains(plain, "retiring") {
		t.Fatalf("an unretired brief mentions a retirement: %s", plain)
	}
}

func TestConflictFactsTellsWorkerToTestResolvedFilesAndKeepVerification(t *testing.T) {
	t.Parallel()
	facts := conflictFacts(ConflictBrief{
		Paths:         []string{"a/list.txt"},
		HeadSHA:       "worker1",
		TrunkSHA:      "trunk1",
		OriginalRunID: "run-a",
	}, "/tmp/durable")
	for _, want := range []string{
		"Conflicting paths:\n- a/list.txt\n",
		"Before reporting done, run the targeted tests that cover each file you resolved",
		"recorded list or table, the test that checks that list against its source",
		"drops entries from either side is the usual mistake",
	} {
		if !strings.Contains(facts, want) {
			t.Fatalf("conflictFacts missing %q:\n%s", want, facts)
		}
	}
	values, err := briefValuesFor(stagedItem{
		ItemID: "item-a",
		Title:  "t",
		Criteria: []struct {
			CriterionID string `json:"criterion_id"`
			Text        string `json:"text"`
		}{{CriterionID: "c1", Text: "works"}},
	}, StageSpec{
		RunID:   "run-a-cfix",
		Backend: "fixture",
		Conflict: &ConflictBrief{
			Paths:         []string{"a/list.txt"},
			HeadSHA:       "worker1",
			TrunkSHA:      "trunk1",
			OriginalRunID: "run-a",
		},
	}, "/wt", "lane worktree", "base", "/tmp/durable", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got := values.ByName()["VERIFICATION"]; got == "" {
		t.Fatal("conflict-fix brief cleared VERIFICATION")
	}
}
