package item_test

import (
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// fixedRequestCriteria are the four criteria every request carries. A filer may hand the
// same four texts back in Criteria (a split part does this); they are not the filer's own.
var fixedRequestCriteria = []string{
	"The change does what the request's words ask, and nothing the words do not ask for is changed.",
	"The change is verified the way this repository's rules require for its kind: new or changed behavior has a test in the same commit, and each changed Markdown document passes `uvx vantage-check` on that file.",
	"No `<!-- tillr: item … -->` comment is added, edited or relied on: the item finishes with no document block.",
	"Nothing only the owner can decide is guessed: such a decision is left to the owner, with a question and its options, not settled in the change.",
}

// A request carries four fixed criteria and at most four of its own. Fixed texts repeated in
// Criteria must not count against the four of its own.
func TestFileRequestCountsOnlyOwnCriteriaAgainstFour(t *testing.T) {
	cases := []struct {
		name     string
		criteria []string
		wantCode string
	}{
		{"four fixed texts and no own", fixedRequestCriteria, ""},
		{"four fixed texts and one own", append(append([]string{}, fixedRequestCriteria...), "Own one."), ""},
		{"four fixed texts and four own", append(append([]string{}, fixedRequestCriteria...), "Own 1", "Own 2", "Own 3", "Own 4"), ""},
		{"four fixed texts and five own", append(append([]string{}, fixedRequestCriteria...), "Own 1", "Own 2", "Own 3", "Own 4", "Own 5"), "too-many-criteria"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			root := requestRoot(t)
			_, err := fileRequest(t, s, root, item.RequestFiling{
				Words:    []byte("Judge the four fixed criteria with own criteria counted apart.\n"),
				Title:    "Count own criteria only",
				Criteria: tc.criteria,
				By:       "owner",
				Via:      "cli",
			})
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("filing refused: %v", err)
				}
				return
			}
			assertRejectionCode(t, err, tc.wantCode)
		})
	}
}
