package drain

import (
	"strings"
	"testing"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRunRecoveryHeldStatesAdmit(t *testing.T) {
	for _, reason := range []string{ReasonRunLinkMissing, ReasonRunUnjudged, ReasonRepeatingCall, ReasonRetryCircuitBreaker} {
		t.Run(reason, func(t *testing.T) {
			const id = "item-a"
			f, l := passFixture(t, id)
			ctx := t.Context()
			at := l.cfg.Now()
			planRecovery := func() plannedApplication {
				t.Helper()
				// Observe the planner without running the interrupted-run self-healer first.
				plans, _, err := l.passPlansModeWithHousekeeping(ctx, at, nil, false, nil, false)
				if err != nil {
					t.Fatal(err)
				}
				for _, plan := range plans {
					if plan.decision.ItemID == id {
						return plan
					}
				}
				t.Fatal("run recovery item missing from plan")
				return plannedApplication{}
			}
			runID := "run-item-a-a1-n1"
			if reason == ReasonRepeatingCall {
				runID = endRepeatingRecord(t, f, l, nil, "ended").RunRequest.RunID
			} else {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if reason == ReasonRetryCircuitBreaker {
						_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens) VALUES (?,?,'lane-1','fixture',?,1,?,?,'[]',1,16000000)`, runID, id, run.StateExited, at.Add(-2*time.Second).UnixMilli(), at.Add(-time.Second).UnixMilli())
						return err
					}
					state, cause, exitCode := run.StateExited, run.EndNormalExit, countPtr(0)
					if reason == ReasonRunUnjudged {
						state, cause, exitCode = run.StateTimedOut, run.EndTimeLimit, nil
					}
					return applyTerminal(tx, run.Record{RunID: runID, ItemID: id, LaneID: "lane-1", Backend: "fixture", State: state, EndCause: cause, ExitCode: exitCode, StartedAt: at.Add(-2 * time.Second).Format(time.RFC3339), FinishedAt: at.Add(-time.Second).Format(time.RFC3339)})
				})
			}
			plan := planRecovery()
			if d := plan.decision; d.Action != ActionHold || !strings.HasPrefix(d.Reason, reason) || d.SupersedesRunID != runID {
				t.Fatalf("decision = %+v, want %s for %s", d, reason, runID)
			}
			if reason == ReasonRunLinkMissing {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`CREATE TRIGGER fail_recovery_edge BEFORE INSERT ON item_edges WHEN NEW.item_id='item-a' BEGIN SELECT RAISE(ABORT, 'recovery edge refused'); END`)
					return err
				})
			}
			if write := l.holdWriter(plan, at); write == nil {
				t.Fatal("run recovery hold has no admission writer")
			} else if err := l.writeHolds(ctx, []*holdWrite{write}); err != nil {
				t.Fatal(err)
			}
			if reason == ReasonRunLinkMissing {
				if fault, held := activeFault(t, f, id); !held || fault.ClearItem != "" || !strings.Contains(fault.AdmissionError, "recovery edge refused") {
					t.Fatalf("failed admission should leave an unlinked fault: %+v, held=%v", fault, held)
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`DROP TRIGGER fail_recovery_edge`)
					return err
				})
				if err := l.retryItemFaultAdmissions(ctx); err != nil {
					t.Fatal(err)
				}
			}
			investigation := investigationOf(t, f, id)
			if movers := holdMoverFor(t, f, id); len(movers) != 1 || movers[0] != "drain" {
				t.Fatalf("hold movers = %v", movers)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var n int
				if err := tx.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=? AND kind='blocked_by'`, id, investigation).Scan(&n); err != nil {
					return err
				}
				if n != 1 {
					t.Fatalf("investigation has %d blocked_by edges", n)
				}
				_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, investigation)
				return err
			})
			if err := l.clearLandedItemFaults(ctx); err != nil {
				t.Fatal(err)
			}
			if _, held := activeFault(t, f, id); held {
				t.Fatal("settled investigation still holds the item")
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				grants, err := runhistory.ReadRunRecoveryGrants(r, []string{id})
				if err != nil {
					return err
				}
				if got := grants[id]; got.RunID != runID || got.InvestigationID != investigation {
					t.Fatalf("grant = %+v, want %s and %s", got, runID, investigation)
				}
				var retries int
				if err := r.QueryRow(`SELECT count(*) FROM retries WHERE item_id=?`, id).Scan(&retries); err != nil {
					return err
				}
				if retries != 0 {
					t.Fatalf("investigation manufactured %d operator retries", retries)
				}
				var acks int
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, runhistory.RetryAckKind).Scan(&acks); err != nil {
					return err
				}
				if acks != 0 {
					t.Fatalf("investigation manufactured %d operator acknowledgements", acks)
				}
				if reason == ReasonRetryCircuitBreaker {
					states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{id})
					if err != nil {
						return err
					}
					if state := states[id]; state.Tripped || state.Reset.EventSeq == 0 {
						t.Fatalf("grant did not reset breaker: %+v", state)
					}
				}
				return nil
			})
			next := planRecovery().decision
			if d := next; d.Action != ActionDispatch || d.RunRequest == nil || !d.RunRequest.FreshSession || d.RunRequest.RunID == runID || !strings.Contains(d.Reason, investigation) || d.Returned != nil {
				t.Fatalf("fresh dispatch after investigation: %+v", d)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return applyTerminal(tx, run.Record{RunID: next.RunRequest.RunID, ItemID: id, LaneID: "lane-1", Backend: "fixture", State: run.StateTimedOut, EndCause: run.EndTimeLimit, StartedAt: at.Add(time.Second).Format(time.RFC3339), FinishedAt: at.Add(2 * time.Second).Format(time.RFC3339)})
			})
			if d := planRecovery().decision; d.Action != ActionHold || strings.Contains(d.Reason, investigation) || d.SupersedesRunID != next.RunRequest.RunID {
				t.Fatalf("old grant leaked to the next ending: %+v", d)
			}
		})
	}
}

func TestRetryCircuitBreakerClearsAutomaticallyAfterReaderRunAndLegacyTriage(t *testing.T) {
	const id = "item-a"
	f, l := passFixture(t, id)
	ctx := t.Context()
	at := l.cfg.Now()
	planRecovery := func() plannedApplication {
		t.Helper()
		plans, _, err := l.passPlansModeWithHousekeeping(ctx, at, nil, false, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, plan := range plans {
			if plan.decision.ItemID == id {
				return plan
			}
		}
		t.Fatal("item missing from plan")
		return plannedApplication{}
	}

	const writerRunID = "run-item-a-a22-r1-n1"
	const readerRunID = "run-item-a-a22-r1-n2"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// Prior-generation legacy unstamped retry_with_brief verdict, followed by an item edit
		// that starts a new breaker generation.
		if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?,?,'item',?,?)`,
			at.Add(-10*time.Second).UnixMilli(), internalplanner.BreakerTriageKind, id,
			`{"run_id":"run-item-a-a4-n1","attempt":4,"disposition":"retry_with_brief","diagnosis":"stale a4 diagnosis"}`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?,'item.edited','item',?,'{}')`,
			at.Add(-8*time.Second).UnixMilli(), id); err != nil {
			return err
		}
		// New-generation writer run (tripping the breaker) followed by a finished post-gate reader run
		// so Latest is writerRunID while LatestFinished is readerRunID.
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens) VALUES (?,?,'lane-1','fixture',?,1,?,?,'[]',50,16000000)`,
			writerRunID, id, run.StateExited, at.Add(-4*time.Second).UnixMilli(), at.Add(-3*time.Second).UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens) VALUES (?,?,'lane-1','fixture',?,0,?,?,'[]',51,1000)`,
			readerRunID, id, run.StateExited, at.Add(-2*time.Second).UnixMilli(), at.Add(-time.Second).UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?,'drain.judge.request','run',?,'{"post_gate_reader":"compliance"}')`,
			at.Add(-2*time.Second).UnixMilli(), readerRunID)
		return err
	})

	plan := planRecovery()
	if d := plan.decision; d.Action != ActionHold || !strings.HasPrefix(d.Reason, ReasonRetryCircuitBreaker) || d.SupersedesRunID != readerRunID {
		t.Fatalf("decision = %+v, want retry-circuit-breaker superseding %s", d, readerRunID)
	}
	if strings.Contains(plan.decision.Reason, "retry refused:") {
		t.Fatalf("prior-generation legacy triage misreported as retry refused: %q", plan.decision.Reason)
	}
	write := l.holdWriter(plan, at)
	if write == nil {
		t.Fatal("breaker escalation has no admission writer")
	}
	if err := l.writeHolds(ctx, []*holdWrite{write}); err != nil {
		t.Fatal(err)
	}
	investigation := investigationOf(t, f, id)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, investigation)
		return err
	})
	if err := l.clearLandedItemFaults(ctx); err != nil {
		t.Fatal(err)
	}
	if _, held := activeFault(t, f, id); held {
		t.Fatal("settled investigation still holds the item")
	}
	next := planRecovery().decision
	if next.Action != ActionDispatch || next.RunRequest == nil || !next.RunRequest.FreshSession || !strings.Contains(next.Reason, investigation) {
		t.Fatalf("expected fresh dispatch after reader-run breaker investigation settled, got %+v", next)
	}
}
