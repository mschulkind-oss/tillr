package desk

import "testing"

func TestContradictionCycles(t *testing.T) {
	contradiction := func(reraised bool) DesignUnanswered {
		return DesignUnanswered{Cause: DesignCauseAnswerContradiction, Reraised: reraised}
	}
	cases := []struct {
		name   string
		marks  []DesignUnanswered
		latest DesignUnanswered
		want   int
	}{
		{"first cycle", nil, contradiction(true), 1},
		{"three earlier", []DesignUnanswered{contradiction(true), contradiction(true), contradiction(true)}, contradiction(true), 4},
		{"routed record starts a new generation", []DesignUnanswered{contradiction(true), contradiction(false), contradiction(true)}, contradiction(true), 2},
		{"other cause ends the run", []DesignUnanswered{contradiction(true), {Cause: DesignCauseMissingActor, Reraised: true}}, contradiction(true), 1},
		{"latest is not a contradiction", []DesignUnanswered{contradiction(true)}, DesignUnanswered{Cause: DesignCauseMissingActor}, 0},
	}
	for _, tc := range cases {
		if got := ContradictionCycles(tc.marks, tc.latest); got != tc.want {
			t.Errorf("%s: ContradictionCycles = %d, want %d", tc.name, got, tc.want)
		}
	}
}
