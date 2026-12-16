package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A non-per-item staging failure that repeats unchanged records a durable stage-failed
// item fault (not an in-memory local hold), shows as held in tillr drain why with the
// unstarted run id, and tillr drain retry accepts that run id.
func TestRepeatedUnchangedStagingFailureRecordsFaultShowsHeldAndAcceptsRetry(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-b")
	l, report := stageFaultLoop(t, f, &recordingSteps{})
	l.cfg.Lanes = []string{"lane-1"}
	res, err := l.Run(t.Context())
	if err != nil || res.Stop != StopQueueDrained || res.Dispatched != 0 || res.InfraFailures != 2 {
		t.Fatalf("expected unchanged fault to be held after retry: %+v (%v)\n%s", res, err, report)
	}

	const wantRun = "run-item-b-a1-n1"
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault, ok := faults["item-b"]
		if !ok || fault.Reason != ReasonStageFailed || fault.RunID != wantRun || fault.LaneID != "lane-1" {
			t.Fatalf("fault = %+v (ok=%v), want stage-failed on %s / lane-1", fault, ok, wantRun)
		}
		if !strings.Contains(fault.Detail, "staging failure repeated unchanged") {
			t.Fatalf("fault detail = %q, want repeated unchanged detail", fault.Detail)
		}
		answer, err := Why(r, Pass{
			StorePath:      f.storePath,
			Now:            l.cfg.Now().Format(time.RFC3339),
			AvailableLanes: &l.cfg.Lanes,
		}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		found := false
		for _, row := range answer.Rows {
			if row.ItemID != "item-b" {
				continue
			}
			found = true
			if row.Position != "held" || row.Reason != ReasonStageFailed || row.Class != "waits on work" || row.Where != "lane" {
				t.Fatalf("why row = %+v, want held stage-failed waits on work / lane", row)
			}
			if !strings.Contains(row.Why, "; run "+wantRun) || row.Mover != "drain; retry staging or file a deduplicated defect item" {
				t.Fatalf("why=%q mover=%q, want run %s and the drain retry mover", row.Why, row.Mover, wantRun)
			}
		}
		if !found {
			t.Fatal("Why() returned no row for item-b")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		retry, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			StorePath: f.storePath,
			ItemID:    "item-b",
			RunID:     wantRun,
			By:        "operator",
			Why:       "repaired staging condition",
			At:        l.cfg.Now().Add(time.Minute),
		})
		if err != nil {
			return err
		}
		env, err := RetryEnvelope(retry)
		if err != nil {
			return err
		}
		if env.Kind != StageRetryKind {
			t.Fatalf("envelope kind = %q, want %q", env.Kind, StageRetryKind)
		}
		return nil
	}); err != nil {
		t.Fatalf("AuthorizeRetry on repeated staging hold: %v", err)
	}

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, held := faults["item-b"]; held {
			t.Fatalf("item-b still held after stage retry: %+v", faults["item-b"])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Authorizing a build retry of the item's latest finished run while stage-failed is
// active also clears stage-failed.
func TestBuildRetryOfLatestFinishedRunClearsActiveStageFailedFault(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()
	at := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID:        "run-item-a-a1",
			ItemID:       "item-a",
			LaneID:       "lane-1",
			Backend:      "fixture",
			State:        run.StateFailedToStart,
			StartedAt:    at.Format(time.RFC3339),
			FinishedAt:   at.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		})
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-item-a-a1-n2", LaneID: "lane-1"}, ReasonStageFailed, "stage: fork checkout has uncommitted work"); err != nil {
		t.Fatal(err)
	}
	var retry Retry
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		retry, err = AuthorizeRetry(ctx, tx, RetryRequest{
			StorePath: f.storePath,
			ItemID:    "item-a",
			RunID:     "run-item-a-a1",
			By:        "operator",
			Why:       "restart from scratch",
			At:        at.Add(time.Minute),
		})
		return err
	})
	env, err := RetryEnvelope(retry)
	if err != nil {
		t.Fatal(err)
	}
	if env.Kind != RetryKind {
		t.Fatalf("envelope kind = %q, want %q", env.Kind, RetryKind)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, held := faults["item-a"]; held {
			t.Fatalf("stage-failed fault still active after build retry: %+v", faults["item-a"])
		}
		return nil
	})
}
