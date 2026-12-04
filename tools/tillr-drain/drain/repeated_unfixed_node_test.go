package drain

import "testing"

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
