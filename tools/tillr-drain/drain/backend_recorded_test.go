package drain

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSavedInfrastructureClassKeepsItemWaitingAfterReportEdit(t *testing.T) {
	f, l := passFixture(t, "item-a")
	report := filepath.Join(f.root, "report.md")
	writeForkFile(t, report, "dropped stream without footer\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: "stream-failed", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: code(1), StartedAt: "2026-11-18T00:00:00Z", FinishedAt: "2026-11-18T00:00:01Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}}})
	})
	if got := mustPlan(t, l)[0].decision; got.Reason != ReasonBackendClosed {
		t.Fatalf("failed stream did not wait: %+v", got)
	}
	// A plan only reads: the class is saved where the loop settles or starts.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var count int
		if err := tx.Reader().QueryRow(`SELECT COUNT(*) FROM backend_outcomes`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Errorf("a plan saved %d classes, want none", count)
		}
		return nil
	})
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, report, "RESULT: failed\n")
	if got := mustPlan(t, l)[0].decision; got.Reason != ReasonBackendClosed || !strings.Contains(got.BackendHoldCause, "dropped stream without footer") {
		t.Fatalf("edited report displaced saved infrastructure class or cause: %+v", got)
	}
	if err := ProbeBackend(context.Background(), f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}
	if got := mustPlan(t, l)[0].decision; got.Action != ActionDispatch {
		t.Fatalf("probe did not release failed item: %+v", got)
	}
}

// An ending nobody has saved is classified by whoever reads it, and the read
// saves nothing: a plan made before the loop's first save still sees the closure.
func TestUnsavedEndingClosesItsBackendWithoutAWrite(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	backendRun(t, f, "not-observed", "fixture", 2)
	events := func() (count int) {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return tx.Reader().QueryRow(`SELECT COUNT(*) FROM events`).Scan(&count)
		})
		return count
	}
	before := events()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		closed, err := readInfrastructureClosed(tx.Reader())
		if !closed["fixture"] {
			t.Error("unsaved infrastructure ending did not close its backend")
		}
		return err
	})
	if after := events(); after != before {
		t.Errorf("reading availability wrote %d event(s)", after-before)
	}
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		closed, err := readInfrastructureClosed(tx.Reader())
		if !closed["fixture"] {
			t.Error("saved infrastructure ending did not keep its backend closed")
		}
		return err
	})
}

func TestBackendOutcomesCaptureEveryEndedRunOnce(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	backendRun(t, f, "older", "fixture", 2)
	backendRun(t, f, "newer", "fixture", 0)
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var count int
		if err := tx.Reader().QueryRow(`SELECT COUNT(*) FROM backend_outcomes`).Scan(&count); err != nil {
			return err
		}
		if count != 2 {
			t.Errorf("saved %d classes, want both endings once", count)
		}
		return nil
	})
}

func TestParallelBackendHoldNamesWaitingNodeNotFirstSibling(t *testing.T) {
	f, l, _ := parallelFixture(t)
	d := mustPlan(t, l)[0].decision
	first := d
	first.WorkflowRestart = true
	firstRequest := *d.RunRequest
	first.RunRequest = &firstRequest
	first.RunRequest.RunID = "first-ready"
	second := first
	secondRequest := firstRequest
	second.RunRequest = &secondRequest
	second.RunRequest.Backend = "broken"
	second.RunRequest.RunID = "second-ready"
	second.NodeIndex = 1
	second.Seat = "review"
	second.NodeInfraFailures = 1
	first.Parallel = []Decision{second}
	l.cfg.Policy.Backends["broken"] = l.cfg.Policy.Backends["fixture"]
	l.cfg.Policy.Seats["review"] = "broken"
	backendRun(t, f, "broken-ending", "broken", 2)
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	for _, restart := range []bool{false, true} {
		first.WorkflowRestart = restart
		fixtureWrite(t, f, func(tx *store.Tx) error {
			hold, err := pendingDecision(tx.Reader(), &pendingWork{Decision: first, Ready: true}, l.cfg.Now(), nil, nil, l.cfg.Policy, map[string]bool{"broken": true}, 0)
			if err != nil {
				return err
			}
			if err := describeBackendHold(tx.Reader(), &hold, l.cfg.Policy, l.cfg.Now(), nil); err != nil {
				return err
			}
			if hold.Action != ActionHold || hold.Reason != ReasonBackendClosed || hold.DeferredBy != "broken" ||
				hold.BackendHoldCause != "run broken-ending on broken (exited), exit 2" || hold.BackendHoldMover == "" {
				t.Errorf("restart=%v hold names wrong backend: %+v", restart, hold)
			}
			return nil
		})
	}
}

func backendUsageRun(t *testing.T, f refusalLoopFixture, id, backend string, exit int) {
	t.Helper()
	tokens, cost := int64(1500), 0.42
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID: id, ItemID: "item-a", LaneID: "lane-1", Backend: backend,
			State: run.StateExited, ExitCode: code(exit),
			StartedAt: "2026-11-18T00:00:00Z", FinishedAt: "2026-11-18T00:00:01Z",
			Usage: &run.Usage{Tokens: &tokens, CostUSD: &cost},
		})
	})
}

func TestSavedBackendOutcomesSkipPayloadUnmarshal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Policy.Backends["broken"] = l.cfg.Policy.Backends["fixture"]
	for i := 0; i < 12; i++ {
		backendUsageRun(t, f, fmt.Sprintf("hist-%02d", i), "fixture", 0)
	}
	// Positive control: unsaved endings must unmarshal their payloads to classify.
	unmarshalsBefore := backendOutcomeUnmarshals.Load()
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	if got := backendOutcomeUnmarshals.Load() - unmarshalsBefore; got != 12 {
		t.Fatalf("unsaved RecordBackendOutcomes unmarshalled %d payloads, want 12", got)
	}

	// Once saved in backend_outcomes, reading outcomes and open-backend availability
	// must not unmarshal historical run.finish payloads.
	unmarshalsBefore = backendOutcomeUnmarshals.Load()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		outcomes, err := readBackendOutcomes(tx.Reader())
		if err != nil {
			return err
		}
		if len(outcomes) != 12 {
			t.Fatalf("outcomes = %d, want 12", len(outcomes))
		}
		for _, o := range outcomes {
			if !o.Saved || o.Rec.RunID == "" || o.Rec.Backend != "fixture" || o.Class != AttemptAnswered || o.Closes {
				t.Fatalf("unexpected saved outcome: %+v", o)
			}
		}
		closed, err := readInfrastructureClosedFrom(tx.Reader(), nil)
		if err != nil {
			return err
		}
		if len(closed) != 0 {
			t.Fatalf("closed = %+v, want empty", closed)
		}
		return nil
	})
	if got := backendOutcomeUnmarshals.Load() - unmarshalsBefore; got != 0 {
		t.Fatalf("saved open-backend reads unmarshalled %d payloads, want 0", got)
	}

	// A saved closed backend unmarshals only its single closing record (not all 12+1 rows)
	// and still populates the full record for describeBackendHold.
	backendUsageRun(t, f, "broken-close", "broken", 2)
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	unmarshalsBefore = backendOutcomeUnmarshals.Load()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		closed, err := readInfrastructureClosedFrom(tx.Reader(), nil)
		if err != nil {
			return err
		}
		got, ok := closed["broken"]
		if !ok || got.Rec.RunID != "broken-close" || got.Rec.ItemID != "item-a" || got.Rec.State != run.StateExited {
			t.Fatalf("closed[broken] = %+v (ok=%v), want full closing record", got, ok)
		}
		return nil
	})
	if got := backendOutcomeUnmarshals.Load() - unmarshalsBefore; got != 1 {
		t.Fatalf("saved closed-backend read unmarshalled %d payloads, want 1", got)
	}

	// A saved event without a matching runs row still projects run_id and backend without json.Unmarshal.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		seq, err := tx.Append(event.Event{
			Kind:       run.FinishKind,
			ObjectType: "run",
			Payload:    []byte(`{"run_id":"orphan-event","backend":"fixture","state":"exited","exit_code":0}`),
			At:         l.cfg.Now(),
		})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO backend_outcomes(terminal_seq,class,closes) VALUES(?,?,0)`, seq, AttemptAnswered)
		return err
	})
	unmarshalsBefore = backendOutcomeUnmarshals.Load()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		outcomes, err := readBackendOutcomes(tx.Reader())
		if err != nil {
			return err
		}
		if len(outcomes) == 0 || outcomes[0].Rec.RunID != "orphan-event" || outcomes[0].Rec.Backend != "fixture" {
			t.Fatalf("orphan saved outcome = %+v, want orphan-event on fixture", outcomes)
		}
		return nil
	})
	if got := backendOutcomeUnmarshals.Load() - unmarshalsBefore; got != 0 {
		t.Fatalf("orphan saved read unmarshalled %d payloads, want 0", got)
	}
}

func TestPilotProviderTimeouts(t *testing.T) {
	f, l := passFixture(t, "item-a", "dependent")
	planned := decisionFor(t, l, "dependent").decision
	if planned.Action != ActionDispatch {
		t.Fatalf("healthy initial backend did not allow dispatch: %+v", planned)
	}
	checkBudget := func(wantOutcomes int) {
		t.Helper()
		fixtureRead(t, f, func(r *store.Reader) error {
			states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{"item-a"})
			if err != nil {
				return err
			}
			state := states["item-a"]
			if state.TotalAttempts != 0 || state.FailedAttempts != 0 || state.Tripped || state.Reset != (runhistory.CircuitBreakerReset{}) {
				t.Fatalf("provider endings changed item budget: %+v", state)
			}
			var outcomes, retries int
			if err := r.QueryRow(`SELECT (SELECT count(*) FROM backend_outcomes WHERE closes=1), (SELECT count(*) FROM retries)`).Scan(&outcomes, &retries); err != nil {
				return err
			}
			if outcomes != wantOutcomes || retries != 0 {
				t.Fatalf("closing outcomes=%d, want %d; retries=%d, want 0", outcomes, wantOutcomes, retries)
			}
			return nil
		})
		if n := investigationCount(t, f, "drain-hold:"); n != 0 {
			t.Fatalf("provider endings filed %d generic fixers", n)
		}
	}
	checkBudget(0)
	for i := 1; i <= 4; i++ {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			rec := providerTimeoutRecord(fmt.Sprintf("run-item-a-a%d-n1", i), "item-a", "lane-1", "fixture", "gateway timeout")
			// Stream silence records a provider timeout under a timed-out process state.
			if i%2 == 0 {
				rec.State, rec.EndCause, rec.ExitCode, rec.ProviderError = run.StateTimedOut, run.EndStreamSilence, nil, ""
			}
			return applyTerminal(tx, rec)
		})
	}
	ending := providerTimeoutRecord("run-item-a-a4-n1", "item-a", "lane-1", "fixture", "gateway timeout")
	ending.State, ending.EndCause, ending.ExitCode, ending.ProviderError = run.StateTimedOut, run.EndStreamSilence, nil, ""
	if held, err := l.recordInfrastructureFailure(t.Context(), Decision{ItemID: "item-a", Seat: "build"}, ending, ""); err != nil || !held {
		t.Fatalf("provider settlement: held=%v, err=%v", held, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(t.Context(), tx, RetryRequest{ItemID: "item-a", RunID: ending.RunID, By: "whale", Why: "test retry refusal", At: l.cfg.Now()})
		if err == nil || !strings.Contains(err.Error(), "provider failure") {
			t.Fatalf("provider retry unexpectedly authorized or refused for the wrong reason: %v", err)
		}
		return nil
	})
	for i := 0; i < 2; i++ {
		if err := RecordBackendOutcomes(t.Context(), f.storePath); err != nil {
			t.Fatal(err)
		}
	}
	if d := decisionFor(t, l, "dependent").decision; d.Action != ActionHold || d.Reason != ReasonBackendClosed {
		t.Fatalf("dependent dispatch after timeouts: %+v", d)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		shut, err := readDispatchShutFrom(tx.Reader(), l.cfg.Now(), l.currentPolicy(), planned, nil)
		if err != nil {
			return err
		}
		open, err := dispatchQuotaOpen(tx.Reader(), planned, shut, l.currentPolicy())
		if err == nil && open {
			t.Fatal("claim transaction accepted the stale dispatch to a closed backend")
		}
		return err
	})
	checkBudget(4)
	if err := ProbeBackend(t.Context(), f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}
	if d := decisionFor(t, l, "dependent").decision; d.Action != ActionDispatch {
		t.Fatalf("passing probe did not release dependent dispatch: %+v", d)
	}
	if err := l.retryItemFaultAdmissionsAfterRecovery(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkBudget(4)
}
