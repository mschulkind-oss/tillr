package desk

import "testing"

func TestReraiseAllowanceSpent(t *testing.T) {
	contradiction := func(reraised bool) DesignUnanswered {
		return DesignUnanswered{Cause: DesignCauseAnswerContradiction, Reraised: reraised}
	}
	gate := DesignUnanswered{Cause: "gate", Reraised: true}
	cases := []struct {
		name   string
		marks  []DesignUnanswered
		latest DesignUnanswered
		want   int
	}{
		{"first launch", nil, contradiction(true), 1},
		{"three earlier", []DesignUnanswered{contradiction(true), contradiction(true), contradiction(true)}, contradiction(true), 4},
		{"other cause still spends the allowance", []DesignUnanswered{contradiction(true), gate, contradiction(true)}, contradiction(true), 4},
		{"non-reraised hold starts a new allowance", []DesignUnanswered{contradiction(true), contradiction(true), contradiction(false)}, contradiction(true), 1},
		{"reraised gate ending counts", []DesignUnanswered{gate, gate}, gate, 3},
	}
	for _, tc := range cases {
		if got := ReraiseAllowanceSpent(tc.marks, tc.latest); got != tc.want {
			t.Errorf("%s: ReraiseAllowanceSpent = %d, want %d", tc.name, got, tc.want)
		}
	}
}
