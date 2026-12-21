package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// TestRefusalDispatchReason pins the dispatch reason a refusal names, so an operator can
// tell a repeated split-call assessment from a repeated build on the fifth-attempt alert.
func TestRefusalDispatchReason(t *testing.T) {
	cases := []struct {
		name string
		c    Candidate
		want string
	}{
		{"ordinary build", Candidate{}, "build"},
		{"split-call assessment", Candidate{SplitCall: &item.SplitCall{}}, "split-call assessment"},
		{"conflict answer", Candidate{BlockConflict: &item.Conflict{}}, "conflict answer"},
		{"filing read", Candidate{FilingRead: true}, "filing read"},
	}
	for _, tc := range cases {
		if got := refusalDispatchReason(tc.c); got != tc.want {
			t.Fatalf("%s: refusalDispatchReason = %q, want %q", tc.name, got, tc.want)
		}
	}
}
