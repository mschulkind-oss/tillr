package planner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestPlainTextClaudeQuotaRefusalDoesNotCloseBackend(t *testing.T) {
	t.Parallel()
	report := filepath.Join(t.TempDir(), "report.md")
	body := "# run report\nrate limit kind: five_hour\nfraction: 1\nstatus: rejected\nreset: 4102444800\n---\nYou've hit your 5-hour limit · resets 11am (America/New_York)\n"
	if err := os.WriteFile(report, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	exit := 1
	rec := run.Record{
		RunID: "quota-run", Backend: "claude-build", State: run.StateExited, ExitCode: &exit,
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}},
	}
	if !AnsweredByAnotherRule(rec, nil, nil) {
		t.Fatal("quota refusal with a known reset must be answered by the backend-window rule, not close the backend")
	}
}
