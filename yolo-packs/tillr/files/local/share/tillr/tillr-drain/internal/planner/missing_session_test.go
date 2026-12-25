package planner

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
)

// A missing resumed session is the item's stale session. The run still classifies as
// infrastructure, so only this exemption keeps it from closing the backend.
func TestMissingSessionFailureDoesNotCloseBackend(t *testing.T) {
	t.Parallel()
	const stale = "dfff5f1b-644d-4d84-94a8-daf4640569fc"
	exit1, exit0 := 1, 0
	failed := run.Record{State: run.StateExited, ExitCode: &exit1, EndCause: run.EndNormalExit, StderrTail: "No session found matching '" + stale + "'"}
	if policy.ClassifyAttempt(failed, "") != policy.AttemptInfrastructure {
		t.Fatalf("fixture must classify as infrastructure, got %v", policy.ClassifyAttempt(failed, ""))
	}
	if !IsMissingSessionFailure(failed, "") {
		t.Fatal("missing resumed session not recognized")
	}
	for name, rec := range map[string]run.Record{
		"other credential failure": {State: run.StateExited, ExitCode: &exit1, EndCause: run.EndNormalExit, StderrTail: "harness credential failed"},
		"clean exit":               {State: run.StateExited, ExitCode: &exit0, EndCause: run.EndNormalExit, StderrTail: "No session found matching '" + stale + "'"},
	} {
		if IsMissingSessionFailure(rec, "") {
			t.Errorf("%s treated as a missing session", name)
		}
	}
	if !IsMissingSessionFailure(run.Record{State: run.StateExited, ExitCode: &exit1}, "No session found matching '"+stale+"'") {
		t.Fatal("missing session in the log tail not recognized")
	}
}

// Claude Code's own missing-session diagnostic is "No conversation found with session ID: <id>".
// A resumed Claude node whose conversation is gone must take the same stale-session retry as
// pi's wording, not repeat the resume until it holds as an identical infrastructure ending.
func TestMissingClaudeConversationIsMissingSession(t *testing.T) {
	t.Parallel()
	const stale = "6cfa7dab-533d-4123-be64-8c7d529a6d98"
	exit1 := 1
	failed := run.Record{State: run.StateExited, ExitCode: &exit1, EndCause: run.EndNormalExit, StderrTail: "No conversation found with session ID: " + stale}
	if !IsMissingSessionFailure(failed, "") {
		t.Fatal("claude missing conversation in stderr not recognized")
	}
	if !IsMissingSessionFailure(run.Record{State: run.StateExited, ExitCode: &exit1, EndCause: run.EndNormalExit}, "No conversation found with session ID: "+stale) {
		t.Fatal("claude missing conversation in the log tail not recognized")
	}
	if IsMissingSessionFailure(run.Record{State: run.StateExited, ExitCode: &exit1, EndCause: run.EndNormalExit, StderrTail: "No conversation found to continue"}, "") {
		t.Fatal("a missing-conversation message without a session id was treated as a stale session")
	}
}
