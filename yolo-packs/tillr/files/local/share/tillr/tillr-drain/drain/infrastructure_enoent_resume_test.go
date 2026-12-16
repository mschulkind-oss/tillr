package drain

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

// A resumed Pi run whose session transcript is gone ends with a provider-error and an
// ENOENT on its `<timestamp>_<session-id>.jsonl` file. That is a missing session, not a
// transient provider fault: the restart must recover on a fresh session instead of
// re-staging the same missing id and repeating the identical ending.
func TestInfrastructureResumeTreatsMissingTranscriptENOENTAsMissingSession(t *testing.T) {
	t.Parallel()
	const session = "9e516c0a-d5bd-4f99-b121-0590fbfe7ada"
	enoent := "ENOENT: no such file or directory, open '/home/agent/.pi/agent/sessions/--ws--/2026-12-16T13-18-46-349Z_" + session + ".jsonl'"
	for _, tc := range []struct {
		name       string
		endCause   string
		logLine    string
		stderrTail string
		want       bool
	}{
		{name: "provider-error ENOENT on the session transcript", endCause: run.EndProviderError, logLine: enoent, want: true},
		{name: "provider-error ENOENT in stderr", endCause: run.EndProviderError, stderrTail: enoent, want: true},
		{name: "normal exit ENOENT on the session transcript", endCause: run.EndNormalExit, logLine: enoent, want: true},
		{name: "provider-error without the diagnostic", endCause: run.EndProviderError, logLine: "provider overloaded, retry later", want: false},
		{name: "provider-error ENOENT for another session", endCause: run.EndProviderError,
			logLine: "ENOENT: no such file or directory, open '/x/2026_00000000-0000-4000-8000-000000000000.jsonl'", want: false},
		{name: "provider-error ENOENT on an unrelated file", endCause: run.EndProviderError,
			logLine: "ENOENT: no such file or directory, open '/x/config.json'", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := scratchUnderDurable(t)
			laneRoot := filepath.Join(dir, "lane")
			if err := os.MkdirAll(laneRoot, 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(laneRoot, SessionIDFile), session+"\n")
			logPath := filepath.Join(dir, "run.log")
			writeForkFile(t, logPath, tc.logLine+"\n")
			runID := "run-item-1-a10-n2-restart"
			d := Decision{
				InfrastructureFrom:  "run-item-1-a10-n2",
				WorkerSessionReason: "resumed-worker",
				RunRequest:          &run.Request{RunID: runID, SessionTurn: true},
			}
			rec := run.Record{
				RunID:      runID,
				State:      run.StateExited,
				ExitCode:   countPtr(1),
				EndCause:   tc.endCause,
				StderrTail: tc.stderrTail,
				ArtifactRefs: []run.ArtifactRef{
					{Kind: "lane-root", Ref: laneRoot},
					{Kind: "log", Ref: logPath},
				},
			}
			got, err := failedDesignerResume(d, rec)
			if err != nil || got != tc.want {
				t.Fatalf("failedDesignerResume() = (%v, %v), want (%v, nil)", got, err, tc.want)
			}
		})
	}
}
