package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func seedActiveRetryWithoutClearingFault(t *testing.T, f refusalLoopFixture, itemID, runID string, at time.Time) string {
	t.Helper()
	id := retryID(itemID, runID)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO retries (retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			id, itemID, runID, "operator", "retry transient hold", at.UnixMilli(),
		)
		return err
	})
	return id
}

func whyRowForItemInFixture(t *testing.T, f refusalLoopFixture, l *Loop, itemID string) WhyRow {
	t.Helper()
	var row WhyRow
	found := false
	fixtureRead(t, f, func(r *store.Reader) error {
		lanes := append([]string(nil), l.cfg.Lanes...)
		ans, err := Why(r, Pass{
			Root:           f.root,
			StorePath:      f.storePath,
			Now:            l.cfg.Now().Format(time.RFC3339),
			AvailableLanes: &lanes,
		}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		for _, r := range ans.Rows {
			if r.ItemID == itemID {
				row = r
				found = true
				break
			}
		}
		return nil
	})
	if !found {
		t.Fatalf("item %q missing from Why rows", itemID)
	}
	return row
}

func TestDrainRetrySupersedesTransientFaultHoldsInWhyAndDispatch(t *testing.T) {
	reasons := []string{
		ReasonResumeFailed,
		ReasonSettleFailed,
		ReasonInfrastructureRepeat,
	}
	for _, reason := range reasons {
		t.Run(reason, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}
			now := l.cfg.Now().UTC()
			runID := "run-item-a-a1-n1"
			stamp := now.Format(time.RFC3339)

			fixtureWrite(t, f, func(tx *store.Tx) error {
				return applyTerminal(tx, run.Record{
					RunID:        runID,
					ItemID:       "item-a",
					LaneID:       "lane-1",
					Backend:      "fixture",
					State:        run.StateExited,
					ExitCode:     countPtr(1),
					StartedAt:    stamp,
					FinishedAt:   stamp,
					ArtifactRefs: []run.ArtifactRef{},
					EndCause:     run.EndNormalExit,
				})
			})
			if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, reason, "transient failure"); err != nil {
				t.Fatalf("holdItemFault(%s): %v", reason, err)
			}

			// Before drain.retry: both plan and why hold the item under the transient fault.
			if d := planFor(t, l, "item-a"); d.Action != ActionHold || d.Reason != reason {
				t.Fatalf("before retry: planFor = %+v, want ActionHold/%s", d, reason)
			}
			if row := whyRowForItemInFixture(t, f, l, "item-a"); row.Reason != reason {
				t.Fatalf("before retry: why reason = %q, want %q", row.Reason, reason)
			}

			// Seed an active drain.retry authorization without manually clearing the fault.
			retryID := seedActiveRetryWithoutClearingFault(t, f, "item-a", runID, now.Add(time.Second))

			// Why and plan must now honor the drain.retry authorization instead of holding.
			planned := mustPlan(t, l)
			idx := -1
			for i, p := range planned {
				if p.decision.ItemID == "item-a" {
					idx = i
					break
				}
			}
			if idx < 0 {
				t.Fatal("item-a missing from planned items")
			}
			itemPlan := planned[idx]
			if itemPlan.decision.Action != ActionRetry || itemPlan.decision.RetryID != retryID || itemPlan.decision.SupersedesRunID != runID || itemPlan.decision.RunRequest == nil {
				t.Fatalf("after retry: plan = %+v, want ActionRetry superseding %s", itemPlan.decision, runID)
			}
			row := whyRowForItemInFixture(t, f, l, "item-a")
			if row.Decision.Action != ActionRetry || row.Reason == reason || !strings.Contains(row.Why, "operator retry") {
				t.Fatalf("after retry: why = %+v, want operator retry instead of %s", row, reason)
			}

			// Dispatching the planned retry clears the transient fault and succeeds.
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			ok, _, err := l.applyPlan(ctx, itemPlan, base, now.Add(2*time.Second))
			if err != nil || !ok {
				t.Fatalf("applyPlan(ActionRetry): ok=%v err=%v", ok, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				if f, stillHeld := faults["item-a"]; stillHeld {
					t.Fatalf("transient fault still held after dispatch: %+v", f)
				}
				return nil
			})
		})
	}
}

func TestDrainRetryDoesNotSupersedeTransientFaultForDifferentRun(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	now := l.cfg.Now().UTC()
	runID := "run-item-a-a1-n1"
	stamp := now.Format(time.RFC3339)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID:        runID,
			ItemID:       "item-a",
			LaneID:       "lane-1",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(1),
			StartedAt:    stamp,
			FinishedAt:   stamp,
			ArtifactRefs: []run.ArtifactRef{},
			EndCause:     run.EndNormalExit,
		})
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: "run-item-a-other", LaneID: "lane-1"}, ReasonSettleFailed, "different run fault"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	seedActiveRetryWithoutClearingFault(t, f, "item-a", runID, now.Add(time.Second))

	if d := planFor(t, l, "item-a"); d.Action != ActionHold || d.Reason != ReasonSettleFailed {
		t.Fatalf("planFor = %+v, want ActionHold/%s for fault on different run", d, ReasonSettleFailed)
	}
}

func TestDrainRetryClearsSettleFailedWithUnfinishedCandidateLessWork(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	now := l.cfg.Now().UTC()

	// Dispatch attempt 1 so pendingWork exists without a candidate, then exit its run
	// and hold it settle-failed.
	first := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, _, err := l.applyPlan(ctx, first, base, now); err != nil || !ok {
		t.Fatalf("initial dispatch: ok=%v err=%v", ok, err)
	}
	runID := first.decision.RunRequest.RunID
	stamp := now.Add(time.Second).Format(time.RFC3339)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.ReleaseLaneByRun(tx, "lane-1", runID, true, now.Add(time.Second)); err != nil {
			return err
		}
		return applyTerminal(tx, run.Record{
			RunID:        runID,
			ItemID:       "item-a",
			LaneID:       "lane-1",
			Backend:      "fixture",
			State:        run.StateExited,
			ExitCode:     countPtr(1),
			StartedAt:    stamp,
			FinishedAt:   stamp,
			ArtifactRefs: []run.ArtifactRef{},
			EndCause:     run.EndNormalExit,
		})
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, ReasonSettleFailed, "settlement failed before candidate"); err != nil {
		t.Fatalf("holdItemFault: %v", err)
	}
	retryID := seedActiveRetryWithoutClearingFault(t, f, "item-a", runID, now.Add(2*time.Second))

	planned := mustPlan(t, l)
	if len(planned) == 0 || planned[0].decision.Action != ActionRetry || planned[0].decision.RetryID != retryID || planned[0].decision.SupersedesRunID != runID {
		t.Fatalf("plan with candidate-less pendingWork = %+v, want ActionRetry superseding %s", planned, runID)
	}
	row := whyRowForItemInFixture(t, f, l, "item-a")
	if row.Decision.Action != ActionRetry || !strings.Contains(row.Why, "operator retry") {
		t.Fatalf("why with candidate-less pendingWork = %+v, want operator retry", row)
	}

	ok, _, err := l.applyPlan(ctx, planned[0], base, now.Add(3*time.Second))
	if err != nil || !ok {
		t.Fatalf("applyPlan(ActionRetry) with candidate-less pendingWork: ok=%v err=%v", ok, err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, stillHeld := faults["item-a"]; stillHeld {
			t.Fatalf("settle-failed fault still held: %+v", f)
		}
		return nil
	})
}

func TestAuthorizeRetryClearsTransientFaultHolds(t *testing.T) {
	reasons := []string{
		ReasonResumeFailed,
		ReasonSettleFailed,
		ReasonInfrastructureRepeat,
	}
	for _, reason := range reasons {
		t.Run(reason, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.Lanes = []string{"lane-1"}
			now := l.cfg.Now().UTC()
			runID := "run-item-a-a1-n1"
			stamp := now.Format(time.RFC3339)

			fixtureWrite(t, f, func(tx *store.Tx) error {
				return applyTerminal(tx, run.Record{
					RunID:        runID,
					ItemID:       "item-a",
					LaneID:       "lane-1",
					Backend:      "fixture",
					State:        run.StateExited,
					ExitCode:     countPtr(1),
					StartedAt:    stamp,
					FinishedAt:   stamp,
					ArtifactRefs: []run.ArtifactRef{},
					EndCause:     run.EndNormalExit,
				})
			})
			if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: runID, LaneID: "lane-1"}, reason, "transient failure"); err != nil {
				t.Fatalf("holdItemFault(%s): %v", reason, err)
			}

			var retry Retry
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var err error
				retry, err = AuthorizeRetry(ctx, tx, RetryRequest{
					ItemID: "item-a",
					RunID:  runID,
					By:     "operator",
					Why:    "retry transient hold",
					At:     now.Add(time.Second),
				})
				return err
			})

			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				if f, stillHeld := faults["item-a"]; stillHeld {
					t.Fatalf("fault still held after AuthorizeRetry(%s): %+v", reason, f)
				}
				return nil
			})
			if d := planFor(t, l, "item-a"); d.Action != ActionRetry || d.RetryID != retry.RetryID || d.SupersedesRunID != runID {
				t.Fatalf("planFor after AuthorizeRetry(%s) = %+v, want ActionRetry superseding %s", reason, d, runID)
			}
		})
	}
}
