package desk

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestFailedDesignerResumeRequiresNoModelResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stream, reason, state string
		exit                        int
		retry                       bool
	}{
		{"empty", "", "resumed-warm", run.StateExited, 1, true},
		{"error only", `{"type":"message_end","message":{"role":"assistant","stopReason":"error","content":[]}}`, "resumed-warm", run.StateExited, 1, true},
		{"start only", `{"type":"message_update","assistantMessageEvent":{"type":"start"}}`, "resumed-warm", run.StateExited, 1, true},
		{"partial", `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"answer"}}`, "resumed-expired", run.StateExited, 1, false},
		{"tool", `{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall"}]}}`, "resumed-compacted", run.StateExited, 1, false},
		{"error with partial text", `{"type":"message_end","message":{"role":"assistant","stopReason":"error","content":[{"type":"text","text":"partial answer"}]}}`, "resumed-warm", run.StateExited, 1, false},
		{"Claude answer", `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"answer"}]}}`, "resumed-warm", run.StateExited, 1, false},
		{"new fails", "", "resume-failed", run.StateExited, 1, false},
		{"successful", "", "resumed-warm", run.StateExited, 0, false},
		{"wall", "", "resumed-warm", run.StateTimedOut, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "stream")
			if err := os.WriteFile(file, []byte(tc.stream+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			rec := run.Record{State: tc.state, ExitCode: &tc.exit, ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: file}}}
			got, err := FailedDesignerResume(ResumeFacts{DesignerReason: tc.reason}, rec)
			if err != nil || got != tc.retry {
				t.Fatalf("%v %v", got, err)
			}
		})
	}
}

// An isolated infrastructure-resumed run keeps its session id in its own node directory;
// the shared lane directory holds another run's id. The missing-session diagnostic must be
// matched against the id the run was launched under.
func TestFailedDesignerResumeReadsIsolatedNodeSession(t *testing.T) {
	t.Parallel()
	const runID = "run-item-a-a3-restart"
	const nodeSession = "a6d7da59-cbc2-4d34-ba1a-485242d15698"
	const laneSession = "606a67ab-3b7b-43c2-90bc-3af9178ac36d"
	lane := t.TempDir()
	if err := os.MkdirAll(run.NodeDir(lane, runID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, run.SessionIDFile), []byte(laneSession+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.NodeDir(lane, runID), run.SessionIDFile), []byte(nodeSession+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(log, []byte("No session found matching '"+nodeSession+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	exit := 1
	rec := run.Record{
		RunID: runID, State: run.StateExited, ExitCode: &exit, EndCause: run.EndNormalExit,
		StderrTail:   "No session found matching '" + nodeSession + "'",
		ArtifactRefs: []run.ArtifactRef{{Kind: "lane-root", Ref: lane}, {Kind: "log", Ref: log}},
	}
	got, err := FailedDesignerResume(ResumeFacts{SessionTurn: true, WorkerSessionReason: "resumed-worker", InfrastructureFrom: "run-item-a-a3-n1"}, rec)
	if err != nil || !got {
		t.Fatalf("FailedDesignerResume() = (%v, %v), want (true, nil)", got, err)
	}
}

func TestFailedDesignerResumeExcludesProviderTimeoutAndAdapterFault(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "stream")
	if err := os.WriteFile(log, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	exit := 1
	for _, tc := range []struct {
		name string
		rec  run.Record
		want bool
	}{
		{
			name: "pi stream idle timeout",
			rec: run.Record{
				State: run.StateExited, ExitCode: &exit, EndCause: run.EndProviderError,
				ProviderError: "Provider stream timed out: no data for 60000ms (streamIdleTimeoutMs)",
				ArtifactRefs:  []run.ArtifactRef{{Kind: "log", Ref: log}},
			},
			want: false,
		},
		{
			name: "adapter fault",
			rec: run.Record{
				State: run.StateExited, ExitCode: &exit, EndCause: run.EndAdapterFault,
				AdapterFault: "adapter rejected the call",
				ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: log}},
			},
			want: false,
		},
		{
			name: "non-timeout provider error on resume still retries designer",
			rec: run.Record{
				State: run.StateExited, ExitCode: &exit, EndCause: run.EndProviderError,
				ProviderError: "invalid resumed session state",
				ArtifactRefs:  []run.ArtifactRef{{Kind: "log", Ref: log}},
			},
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FailedDesignerResume(ResumeFacts{DesignerReason: "resumed-warm"}, tc.rec)
			if err != nil || got != tc.want {
				t.Fatalf("FailedDesignerResume() = (%v, %v), want (%v, nil)", got, err, tc.want)
			}
		})
	}
}
