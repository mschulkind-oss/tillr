package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/postgatereview"
)

// TestSkipJudgedLandingReaderOnlyForPassedSameTree holds the rule that the landing review is
// redundant only when a completed judge pass already covers the exact landed tree. A missing
// judge, an unfinished receipt, or a different tree keeps the landing reader in the round.
func TestSkipJudgedLandingReaderOnlyForPassedSameTree(t *testing.T) {
	readers := []postgatereview.Reader{
		{Name: "compliance"},
		{Name: "landing"},
		{Name: "plan"},
	}
	passed := &JudgeReceipt{Raw: []byte(`{"outcome":"pass"}`)}
	passed.Options.Tree = "tree-a"
	unfinished := &JudgeReceipt{}
	unfinished.Options.Tree = "tree-a"

	cases := []struct {
		name    string
		receipt *JudgeReceipt
		tree    string
		want    []string
	}{
		{name: "no prior judge", receipt: nil, tree: "tree-a", want: []string{"compliance", "landing", "plan"}},
		{name: "unfinished judge", receipt: unfinished, tree: "tree-a", want: []string{"compliance", "landing", "plan"}},
		{name: "landed tree differs", receipt: passed, tree: "tree-b", want: []string{"compliance", "landing", "plan"}},
		{name: "same passed tree", receipt: passed, tree: "tree-a", want: []string{"compliance", "plan"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := skipJudgedLandingReader(readers, tc.receipt, tc.tree)
			var names []string
			for _, r := range got {
				names = append(names, r.Name)
			}
			if !equalStrings(names, tc.want) {
				t.Fatalf("readers = %v, want %v", names, tc.want)
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
