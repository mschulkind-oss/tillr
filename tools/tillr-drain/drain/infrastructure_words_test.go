package drain

import (
	"os"
	"path/filepath"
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

// An extracted run report carries synthetic metadata above its "---" separator. That
// metadata is not harness error text, so an empty report body never yields "result: missing".
func TestInfrastructureWordsIgnoresRunReportHeader(t *testing.T) {
	t.Parallel()
	emptyBody := "# run report\n\nbackend: claude\ncomplete: no\nresult: missing\n\n---\n"
	if got := infrastructureWords(run.Record{}, emptyBody); got != "" {
		t.Fatalf("infrastructureWords(empty-body report) = %q, want empty", got)
	}
	withBody := "# run report\n\nbackend: claude\nresult: missing\n\n---\nbackend rejected request\n"
	if got := infrastructureWords(run.Record{}, withBody); got != "backend rejected request" {
		t.Fatalf("infrastructureWords(report with body) = %q, want the last body line", got)
	}
}

// When the report body is empty, the pinned raw log artifact holds the adapter's own diagnostic
// lines. A non-JSON error line there is the ending's words; routine JSONL events are not.
func TestInfrastructureWordsFallsBackToRawLogLine(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	withDiagnostic := filepath.Join(dir, "log-diagnostic")
	if err := os.WriteFile(withDiagnostic, []byte("{\"type\":\"turn_start\"}\nError: upstream connection reset\n{\"type\":\"request_start\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	routineOnly := filepath.Join(dir, "log-routine")
	if err := os.WriteFile(routineOnly, []byte("{\"type\":\"turn_start\"}\n{\"type\":\"request_start\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const emptyBody = "# run report\n\nresult: missing\n\n---\n"
	rec := func(path string) run.Record {
		return run.Record{ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: path}}}
	}
	if got := infrastructureWords(rec(withDiagnostic), emptyBody); got != "Error: upstream connection reset" {
		t.Fatalf("infrastructureWords(diagnostic raw log) = %q, want the diagnostic line", got)
	}
	if got := infrastructureWords(rec(routineOnly), emptyBody); got != "" {
		t.Fatalf("infrastructureWords(routine JSONL raw log) = %q, want empty", got)
	}
}
