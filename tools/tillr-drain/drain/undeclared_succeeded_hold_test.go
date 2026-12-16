package drain

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// releaseUndeclaredSucceededSettleFaults clears a pre-existing settle-failed hold recording
// exec's refusal of the undeclared succeeded -> failed transition, once the run's own record
// is succeeded, and leaves unrelated holds (other exit codes, other runs) untouched.
func TestReleaseUndeclaredSucceededSettleFaultsClearsStaleHoldAndKeepsUnrelated(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a", "item-b", "item-c")
	loop := f.loop(t, &recordingSteps{}, noopStager{})
	ctx := context.Background()

	// item-a's run settled succeeded; a second finish then hit the undeclared transition.
	exitZero := 0
	rec := run.Record{
		RunID:        "run-a1",
		ItemID:       "item-a",
		LaneID:       "lane-1",
		Backend:      "fixture",
		State:        run.StateExited,
		ExitCode:     &exitZero,
		EndCause:     run.EndNormalExit,
		StartedAt:    loop.cfg.Now().UTC().Format(time.RFC3339),
		FinishedAt:   loop.cfg.Now().UTC().Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{},
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          run.RecordKind,
			ID:            "run-record-run-a1",
			Producer:      record.Producer{System: record.System, Utility: "test", Version: "1"},
			CreatedAt:     loop.cfg.Now().UTC(),
			Subject:       &record.Subject{Kind: "run", ID: "run-a1"},
			Payload:       body,
		})
		return err
	})

	stale := "run: tillr-run exec could not run run-a1: exit status 5: tillr-run: undeclared run transition \"succeeded\" -> \"failed\""
	if err := loop.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-a1", LaneID: "lane-1"}, ReasonSettleFailed, stale); err != nil {
		t.Fatal(err)
	}
	// Same refusal text but for a run that did not settle succeeded: stays held.
	if err := loop.holdItemFault(ctx, Candidate{ItemID: "item-b", RunID: "run-b1", LaneID: "lane-2"}, ReasonSettleFailed, "run: tillr-run exec could not run run-b1: exit status 5: tillr-run: undeclared run transition \"succeeded\" -> \"failed\""); err != nil {
		t.Fatal(err)
	}
	// A different refusal for the succeeded run: not this hold, stays held.
	if err := loop.holdItemFault(ctx, Candidate{ItemID: "item-c", RunID: "run-c1", LaneID: "lane-3"}, ReasonSettleFailed, "judge: unrelated settlement failure"); err != nil {
		t.Fatal(err)
	}
	if err := loop.releaseUndeclaredSucceededSettleFaults(ctx); err != nil {
		t.Fatalf("releaseUndeclaredSucceededSettleFaults: %v", err)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, ok := faults["item-a"]; ok {
			t.Fatalf("item-a stale undeclared-transition hold was not cleared: %+v", faults["item-a"])
		}
		if _, ok := faults["item-b"]; !ok {
			t.Fatal("item-b hold for a run that did not settle succeeded was unexpectedly cleared")
		}
		if _, ok := faults["item-c"]; !ok {
			t.Fatal("item-c unrelated settle-failed hold was unexpectedly cleared")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !runhistory.UndeclaredSucceededTransition(ItemFault{Reason: ReasonSettleFailed, RunID: "run-a1", Detail: stale}) {
		t.Fatal("matcher did not recognize the undeclared-transition detail")
	}
}
