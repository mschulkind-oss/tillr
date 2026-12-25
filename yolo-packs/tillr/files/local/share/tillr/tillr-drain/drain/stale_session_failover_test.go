package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A resumed node whose harness no longer has the session it resumed is a stale session,
// not a broken backend. The retry must leave the backend open and start a new session
// rather than resume the missing id again, which is what closed every other item's backend.
func TestWorkflowMissingResumedSessionRetriesFreshWithoutClosingBackend(t *testing.T) {
	const stale = "dfff5f1b-644d-4d84-94a8-daf4640569fc"
	t.Run("pi", func(t *testing.T) {
		runMissingResumedSessionRetry(t, "No session found matching '"+stale+"'", stale)
	})
	// Claude Code's wording for the same missing conversation; a repeat of it held the item
	// as an identical infrastructure ending instead of retrying fresh.
	t.Run("claude", func(t *testing.T) {
		runMissingResumedSessionRetry(t, "No conversation found with session ID: "+stale, stale)
	})
}

func runMissingResumedSessionRetry(t *testing.T, words, stale string) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Backends["alternate"] = l.cfg.Policy.Backends["fixture"]
	p := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	d := p.decision
	// The node is continuing the session it staged, which the harness no longer has. The
	// session is bound both on the decision and in node_sessions, as a continuation is.
	d.RunRequest.Resume, d.RunRequest.SessionTurn = true, true
	d.RunRequest.ResumePrompt = "continue the interrupted work"
	d.WorkerSessionReason = "resumed-worker"
	nodeID, seat, ok := nodeSessionDecisionIdentity(&d)
	if !ok {
		t.Fatalf("decision has no node identity: %+v", d.RunRequest)
	}
	binding := flowgraph.NodeSessionBinding{
		ItemID: d.ItemID, NodeID: nodeID, Seat: seat, Backend: d.RunRequest.Backend, Route: d.RunRequest.Route(),
		SessionID: stale, LastRunID: d.RunRequest.RunID, UpdatedAt: 1,
	}
	d.NodeSession = &binding
	fixtureWrite(t, f, func(tx *store.Tx) error { return flowgraph.WriteNodeSession(tx, binding) })
	rec := run.Record{
		RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture",
		State: run.StateExited, ExitCode: code(1), EndCause: run.EndNormalExit,
		StderrTail: words,
		StartedAt:  "2026-11-18T00:00:00Z", FinishedAt: "2026-11-18T00:00:01Z",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

	if err := l.holdFailedWorkflowNode(ctx, d, base, rec, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if err := RecordBackendOutcomes(ctx, f.storePath); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		closed, err := readInfrastructureClosed(tx.Reader())
		if err == nil && closed["fixture"] {
			t.Error("missing resumed session closed the backend")
		}
		return err
	})

	next := mustPlan(t, l)[0].decision
	if next.Action != ActionDispatch || next.NodeIndex != d.NodeIndex || next.RunRequest == nil {
		t.Fatalf("node not retried: %+v", next)
	}
	r := next.RunRequest
	if r.Resume || r.SessionTurn || r.FreshSession || r.ResumePrompt != "" {
		t.Fatalf("retry carries the stale session: resume=%v session_turn=%v fresh=%v prompt=%q", r.Resume, r.SessionTurn, r.FreshSession, r.ResumePrompt)
	}
	if next.WorkerSessionReason != "" || next.InfrastructureFrom != "" {
		t.Fatalf("retry keeps resume state: reason=%q infrastructure_from=%q", next.WorkerSessionReason, next.InfrastructureFrom)
	}
	if next.NodeSession != nil {
		t.Fatalf("retry keeps the missing binding on the decision: %+v", *next.NodeSession)
	}
	spec := StageSpec{}
	if err := l.stageNodeSession(ctx, &next, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.SessionID == stale || next.RunRequest.SessionTurn {
		t.Fatalf("staging the retry picks the missing session again: session=%q turn=%v", spec.SessionID, next.RunRequest.SessionTurn)
	}
}
