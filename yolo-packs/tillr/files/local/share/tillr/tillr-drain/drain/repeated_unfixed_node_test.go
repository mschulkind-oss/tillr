package drain

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

func TestRepeatedUnfixedBriefSkipsBuildNode(t *testing.T) {
	ru := &verifyRepeatedUnfixed{}
	cases := []struct {
		name string
		spec StageSpec
		want bool
	}{
		{"no node", StageSpec{RepeatedUnfixed: ru}, true},
		{"design node", StageSpec{RepeatedUnfixed: ru, Node: &WorkflowStage{Seat: "design"}}, true},
		{"build node", StageSpec{RepeatedUnfixed: ru, Node: &WorkflowStage{Seat: "build", Access: "write"}}, false},
		{"no escalation", StageSpec{}, false},
	}
	for _, c := range cases {
		if got := repeatedUnfixedApplies(c.spec); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestRepeatedUnfixedNodeBriefCarriesCandidateAndFates(t *testing.T) {
	ru := &verifyRepeatedUnfixed{
		CandidateRef:    "refs/tillr/preserved/run-x-a64-n2",
		HeadSHA:         "abc123head",
		BaseSHA:         "def456base",
		RepeatedFinding: "c2 regressions remain",
		NotFixedFates: []item.EarlierFindingFate{
			{CriterionID: "c2", Fate: "not-fixed", Finding: "edges file stale", Paths: []string{"tools/gate/go-test-edges.json"}},
		},
	}
	s := &LaneStager{Root: t.TempDir()}
	for _, seat := range []string{"plan", "build"} {
		node := &WorkflowStage{ID: seat, Seat: seat, Access: "write"}
		brief, err := s.workflowNodeBrief(StageSpec{RunID: "run-a", Node: node, RepeatedUnfixed: ru}, "brief", true, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{ru.CandidateRef, ru.HeadSHA, "edges file stale", "tools/gate/go-test-edges.json", "not from an older `refs/tillr/preserved/"} {
			if !strings.Contains(brief, want) {
				t.Errorf("%s brief missing %q:\n%s", seat, want, brief)
			}
		}
	}
	node := &WorkflowStage{ID: "plan", Seat: "plan", Access: "write"}
	brief, err := s.workflowNodeBrief(StageSpec{RunID: "run-a", Node: node}, "brief", true, "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(brief, "Repeated unfixed findings") {
		t.Errorf("brief without escalation carries the section")
	}
}
