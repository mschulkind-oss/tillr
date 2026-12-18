package drain

import (
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

// A run log that ends in a separator line must yield the last word-bearing line,
// so that unrelated endings are not compared as identical on "---".
func TestInfrastructureWordsSkipsPunctuationOnlyLines(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, log, want string
	}{
		{"separator after words", "backend rejected request\n---\n", "backend rejected request"},
		{"separator with blank lines", "timeout while streaming\n\n---\n\n", "timeout while streaming"},
		{"only a separator", "---\n", ""},
		{"no trailing separator", "plain last line", "plain last line"},
		{"digits count as words", "exit 7\n***\n", "exit 7"},
	}
	for _, tc := range cases {
		if got := infrastructureWords(run.Record{}, tc.log); got != tc.want {
			t.Errorf("%s: infrastructureWords(%q) = %q, want %q", tc.name, tc.log, got, tc.want)
		}
	}
}
