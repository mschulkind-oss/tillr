package splitclosing

import "testing"

func TestRequiredPartSatisfiedNoChangeChildSatisfiesParent(t *testing.T) {
	cases := []struct {
		name       string
		state      string
		closeRsn   string
		hasFinding bool
		want       bool
	}{
		{"landed", "landed", "", false, true},
		{"closed no_change finding satisfies", "closed", "no_change: already on trunk", true, true},
		{"closed without finding stays unsatisfied", "closed", "owner closed", false, false},
		{"closed defective with finding stays unsatisfied", "closed", "defective: criterion failed", true, false},
		{"failed with finding stays unsatisfied", "failed", "", true, false},
		{"abandoned with finding stays unsatisfied", "abandoned", "", true, false},
		{"cancelled with finding stays unsatisfied", "cancelled", "", true, false},
		{"in-queue stays unsatisfied", "in-queue", "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RequiredPartSatisfied(tc.state, tc.closeRsn, tc.hasFinding); got != tc.want {
				t.Fatalf("RequiredPartSatisfied(%q, %q, %t) = %t, want %t", tc.state, tc.closeRsn, tc.hasFinding, got, tc.want)
			}
		})
	}
}
