package testseed_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/testseed"
	"github.com/mschulkind-oss/tillr/store"
)

func TestContractTestseedSeedsAllTables(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := testseed.SeedDispatches(tx, testseed.Dispatch{
			DecisionID: "d-1", ItemID: "item-1", Action: "hold", Reason: "ready", DispatchedAt: 1000,
		}); err != nil {
			return err
		}
		if err := testseed.SeedDrainPasses(tx, testseed.DrainPass{
			TickID: "p-1", StartedAt: 1000,
		}); err != nil {
			return err
		}
		if err := testseed.SeedDrainSessions(tx, testseed.DrainSession{
			SessionID: "s-1", StartedAt: 1000, RefreshedAt: 1000, NextPassAt: 2000,
		}); err != nil {
			return err
		}
		if err := testseed.SeedRetries(tx, testseed.Retry{
			RetryID: "r-1", ItemID: "item-1", SupersedesRunID: "run-1", RequestedBy: "human", Reason: "manual", RequestedAt: 1000,
		}); err != nil {
			return err
		}
		if err := testseed.SeedDrainPassSpend(tx, testseed.DrainPassSpend{
			PassID: "p-1", RunID: "run-1", SettledLoop: "loop-1",
		}); err != nil {
			return err
		}
		if err := testseed.SeedDrainRuntimeConfig(tx, testseed.DrainRuntimeConfig{
			Key: "max_lanes", ValueJSON: "2", Source: "operator", UpdatedAt: "2026-12-07T00:00:00Z", UpdatedBy: "test",
		}); err != nil {
			return err
		}
		if err := testseed.SeedGateSpans(tx, testseed.GateSpan{
			SpanID: "sp-1", TraceID: "tr-1", VerdictID: "v-1", RunID: "run-1", TickID: "p-1", CheckID: "c-1", Kind: "check", Label: "fmt", Status: "pass",
		}); err != nil {
			return err
		}
		if err := testseed.SeedNodeRuns(tx, testseed.NodeRun{
			ItemID: "item-1", Attempt: 1, NodeID: "n-1", RunID: "run-1", Outcome: "done",
		}); err != nil {
			return err
		}
		if err := testseed.SeedNodeArtifacts(tx, testseed.NodeArtifact{
			ItemID: "item-1", Attempt: 1, NodeID: "n-1", RunID: "run-1", Name: "out", Type: "file", SHA256: "abc", Location: "/tmp/out",
		}); err != nil {
			return err
		}
		if err := testseed.SeedNodeReused(tx, testseed.NodeReused{
			ItemID: "item-1", Attempt: 1, NodeID: "n-1", SourceAttempt: 0,
		}); err != nil {
			return err
		}
		if err := testseed.SeedGraphRevisions(tx, testseed.GraphRevision{
			RevisionID: 1, ItemID: "item-1", Attempt: 1, ProposingRun: "run-1", ProposingNode: "n-1", Target: "item", Workflow: "default", Rule: "split", Detail: "ok", BeforeGraph: "{}", AfterGraph: "{}", BeforeNodes: 1, AfterNodes: 2, RecordedAt: 1000,
		}); err != nil {
			return err
		}
		if err := testseed.SeedWorkflowSelections(tx, testseed.WorkflowSelection{
			ItemID: "item-1", Workflow: "default", Source: "auto", Graph: "{}",
		}); err != nil {
			return err
		}
		if err := testseed.SeedReadyStepHolds(tx, testseed.ReadyStepHold{
			ItemID: "item-1", RunID: "run-1", Node: "n-1", Seat: "build", Reason: "dirty", FirstHeldAt: 1000, LastPassID: "p-1",
		}); err != nil {
			return err
		}
		if err := testseed.SeedBackendWindows(tx, testseed.BackendWindow{
			Backend: "pi-build", Kind: "quota", Fraction: 0.5, Status: "ok", RunID: "run-1", ResetAt: 2000,
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events (seq, ts, kind, object_type, object_id, payload) VALUES (1, 1000, 'run.exited', 'run', 'run-1', '{}')`); err != nil {
			return err
		}
		if err := testseed.SeedBackendOutcomes(tx, testseed.BackendOutcome{
			TerminalSeq: 1, Class: "ok", Closes: 1,
		}); err != nil {
			return err
		}
		return testseed.SeedBackendQuota(tx, testseed.BackendQuota{
			Backend: "pi-build", Command: "claude", ObservedAt: 1000, Reserve: 0.5, Windows: "[]",
		})
	}); err != nil {
		t.Fatal(err)
	}
}
