package drain

import (
	"strings"
	"testing"
	"time"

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
