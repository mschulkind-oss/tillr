package drain

import (
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPilotRunRecoveryInvestigationAdmissionExhaustsAcrossRestart(t *testing.T) {
	for _, reason := range []string{ReasonRunLinkMissing, ReasonRunUnjudged, ReasonRepeatingCall, ReasonStageFailed} {
		t.Run(reason, func(t *testing.T) {
			const id = "item-a"
			f, l := passFixture(t, id)
			admissionLoop(t, f, l)
			fault := ItemFault{ItemID: id, RunID: "run-item-a-a1-n1", Reason: reason, Detail: "test admission failure"}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`CREATE TRIGGER refuse_investigation_edge BEFORE INSERT ON item_edges WHEN NEW.item_id='item-a'
					BEGIN SELECT RAISE(ABORT, 'test edge refusal'); END`); err != nil {
					return err
				}
				_, err := l.appendItemFaultTx(tx, fault)
				return err
			})
			if err := l.retryItemFaultAdmissions(t.Context()); err != nil {
				t.Fatal(err)
			}
			exhausted, held := activeFault(t, f, id)
			if !held || exhausted.ClearItem != "" || !strings.Contains(exhausted.AdmissionError, "exhausted") {
				t.Fatalf("expected held, exhausted fault, got %+v (held=%v)", exhausted, held)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`DROP TRIGGER refuse_investigation_edge`)
				return err
			})
			restarted := &Loop{cfg: l.cfg}
			if err := restarted.retryItemFaultAdmissions(t.Context()); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				seq, err := restarted.appendItemFaultTx(tx, fault)
				if err == nil && seq != exhausted.Seq {
					t.Fatalf("repeated raise created fault %d after exhaustion at %d", seq, exhausted.Seq)
				}
				return err
			})
			fixtureRead(t, f, func(r *store.Reader) error {
				episode, failures, err := investigationAdmissionFailures(r, fault)
				if err != nil {
					return err
				}
				var alerts int
				if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, invariants.AlertKind, "recovery-episode:"+episode).Scan(&alerts); err != nil {
					return err
				}
				if failures != 2 || alerts != 1 {
					t.Fatalf("episode after restart: %d failures and %d alerts, want 2 and 1", failures, alerts)
				}
				return nil
			})
			if got, held := activeFault(t, f, id); !held || got.Seq != exhausted.Seq || got.ClearItem != "" {
				t.Fatalf("restart changed exhausted fault: %+v (held=%v)", got, held)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET generation=generation+1 WHERE item_id=?`, id)
				return err
			})
			if err := restarted.retryItemFaultAdmissions(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got, held := activeFault(t, f, id); !held || got.ClearItem == "" || got.AdmissionError != "" {
				t.Fatalf("new lifetime did not admit: %+v (held=%v)", got, held)
			}
		})
	}
}

func TestRunRecoveryHeldStatesAdmit(t *testing.T) {
	for _, reason := range []string{ReasonRunLinkMissing, ReasonRunUnjudged, ReasonRepeatingCall} {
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

func TestRetryCircuitBreakerRefusesAfterReaderRunAndLegacyTriage(t *testing.T) {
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
	assertPilotRecoveryOutcome(t, f, id, "retry-exhausted")
	fault, held := activeFault(t, f, id)
	if !held || fault.LaneID != "lane-1" || fault.RunID != readerRunID || fault.ClearItem != "" {
		t.Fatalf("unexpected active fault: %+v (held=%v)", fault, held)
	}
	if !strings.Contains(fault.Detail, "mechanic allowance already spent in a prior breaker generation") || strings.Contains(fault.Detail, "stale a4 diagnosis") {
		t.Fatalf("incorrect historical evidence: %q", fault.Detail)
	}
	if err := l.clearLandedItemFaults(ctx); err != nil {
		t.Fatal(err)
	}
	if next := planRecovery().decision; next.Action != ActionHold {
		t.Fatalf("breaker resumed without a current authorization: %+v", next)
	}
}

func TestBreakerTriageClearedByEditAndSpentLegacyRetry(t *testing.T) {
	t.Run("edit_after_valid_mechanic_triage_dispatches_cleanly", func(t *testing.T) {
		const id = "item-a"
		f, l := passFixture(t, id)
		ctx := t.Context()
		at := l.cfg.Now()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens) VALUES ('run-item-a-a1-n1',?,'lane-1','fixture',?,1,?,?,'[]',1,16000000)`, id, run.StateExited, at.Add(-4*time.Second).UnixMilli(), at.Add(-3*time.Second).UnixMilli()); err != nil {
				return err
			}
			triageRun := "run-item-a-a2-n1"
			if err := applyTerminal(tx, run.Record{RunID: triageRun, ItemID: id, LaneID: "lane-2", Backend: "mechanic-backend", State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0), StartedAt: at.Add(-2 * time.Second).Format(time.RFC3339), FinishedAt: at.Add(-time.Second).Format(time.RFC3339)}); err != nil {
				return err
			}
			if err := appendEffectOn(tx, internalplanner.BreakerTriageKind, "item", id, internalplanner.BreakerTriage{
				RunID:       triageRun,
				Attempt:     2,
				Disposition: runrecovery.StateEscalateWhale,
				Diagnosis:   "needs edit",
			}, at); err != nil {
				return err
			}
			return appendEffectOn(tx, item.EditedKind, "item", id, map[string]string{"title": "clarified"}, at.Add(time.Second))
		})
		plans, _, err := l.passPlansModeWithHousekeeping(ctx, at.Add(2*time.Second), nil, false, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, plan := range plans {
			if plan.decision.ItemID == id {
				if d := plan.decision; d.Action != ActionDispatch || d.RunRequest == nil || d.RunRequest.Backend != "fixture" {
					t.Fatalf("after edit following mechanic triage: decision = %+v, want dispatch on fixture", d)
				}
				return
			}
		}
		t.Fatal("item missing from plan")
	})

	t.Run("edit_after_infra_invalid_mechanic_triage_dispatches_cleanly", func(t *testing.T) {
		const id = "item-a"
		f, l := passFixture(t, id)
		ctx := t.Context()
		at := l.cfg.Now()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens) VALUES ('run-item-a-a1-n1',?,'lane-1','fixture',?,1,?,?,'[]',1,16000000)`, id, run.StateExited, at.Add(-4*time.Second).UnixMilli(), at.Add(-3*time.Second).UnixMilli()); err != nil {
				return err
			}
			triageRun := "run-item-a-a2-n1"
			if err := applyTerminal(tx, run.Record{RunID: triageRun, ItemID: id, LaneID: "lane-2", Backend: "mechanic-backend", State: run.StateTimedOut, EndCause: run.EndTimeLimit, StartedAt: at.Add(-2 * time.Second).Format(time.RFC3339), FinishedAt: at.Add(-time.Second).Format(time.RFC3339)}); err != nil {
				return err
			}
			if err := appendEffectOn(tx, internalplanner.BreakerTriageInvalidKind, "item", id, internalplanner.BreakerTriageInvalid{
				RunID:   triageRun,
				Attempt: 2,
				Reason:  "interrupted",
			}, at); err != nil {
				return err
			}
			return appendEffectOn(tx, item.EditedKind, "item", id, map[string]string{"title": "clarified"}, at.Add(time.Second))
		})
		plans, _, err := l.passPlansModeWithHousekeeping(ctx, at.Add(2*time.Second), nil, false, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, plan := range plans {
			if plan.decision.ItemID == id {
				if d := plan.decision; d.Action != ActionDispatch || d.RunRequest == nil || d.RunRequest.Backend != "fixture" {
					t.Fatalf("after edit following infra-invalid mechanic triage: decision = %+v, want dispatch on fixture", d)
				}
				return
			}
		}
		t.Fatal("item missing from plan")
	})

	t.Run("spent_legacy_retry_reports_already_spent_and_clears_via_investigation", func(t *testing.T) {
		const id = "item-a"
		f, l := passFixture(t, id)
		ctx := t.Context()
		at := l.cfg.Now()
		planFor := func(now time.Time) plannedApplication {
			t.Helper()
			plans, _, err := l.passPlansModeWithHousekeeping(ctx, now, nil, false, nil, false)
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
		fixtureWrite(t, f, func(tx *store.Tx) error {
			for i := 1; i <= 4; i++ {
				runID := "run-item-a-a" + string(rune('0'+i)) + "-n1"
				if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens) VALUES (?,?,'lane-1','fixture',?,1,?,?,'[]',?,500000)`,
					runID, id, run.StateExited, at.Add(-time.Duration(10-i)*time.Second).UnixMilli(), at.Add(-time.Duration(9-i)*time.Second).UnixMilli(), i); err != nil {
					return err
				}
			}
			// Legacy pre-D-MC13 mechanic triage on a5 that already ran worker retry a6 (5th failed attempt).
			if err := appendEffectOn(tx, internalplanner.BreakerTriageKind, "item", id, internalplanner.BreakerTriage{
				RunID:       "run-item-a-a5-n1",
				Attempt:     5,
				Disposition: runrecovery.StateRetryWithBrief,
				Diagnosis:   "legacy retry brief",
			}, at.Add(-4*time.Second)); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq,usage_tokens) VALUES ('run-item-a-a6-n1',?,'lane-1','fixture',?,1,?,?,'[]',50,500000)`,
				id, run.StateExited, at.Add(-3*time.Second).UnixMilli(), at.Add(-2*time.Second).UnixMilli())
			return err
		})
		held := planFor(at)
		if d := held.decision; d.Action != ActionHold || !d.RunRecoveryEscalated ||
			!strings.Contains(d.Reason, "mechanic retry already spent") ||
			strings.Contains(d.Reason, "no bound authorization") {
			t.Fatalf("spent legacy hold = %+v, want already spent without no bound authorization", d)
		}
		write := l.holdWriter(held, at)
		if write == nil {
			t.Fatal("expected holdWriter for spent legacy retry hold")
		}
		if err := l.writeHolds(ctx, []*holdWrite{write}); err != nil {
			t.Fatal(err)
		}
		assertPilotRecoveryOutcome(t, f, id, "retry-exhausted")
		if fault, held := activeFault(t, f, id); !held || fault.LaneID != "lane-1" || fault.ClearItem != "" || !strings.Contains(fault.Detail, "retry refused: mechanic retry already spent") {
			t.Fatalf("active fault = %+v (held=%v), want the recorded refusal and no generic child", fault, held)
		}
		if d := planFor(at.Add(2 * time.Second)).decision; d.Action != ActionHold {
			t.Fatalf("post-refusal dispatch: %+v", d)
		}
	})
}

func TestFormatFaultLocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		runID, laneID, want string
	}{
		{"run-1", "lane-1", "run run-1, lane lane-1"},
		{"run-1", "", "run run-1"},
		{"", "lane-1", "lane lane-1"},
		{"", "", "no run"},
	} {
		if got := formatFaultLocation(tc.runID, tc.laneID); got != tc.want {
			t.Errorf("formatFaultLocation(%q, %q) = %q, want %q", tc.runID, tc.laneID, got, tc.want)
		}
	}
}

func TestSplitMechanicDiagnosis(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		detail   string
		wantSum  string
		wantDiag string
	}{
		{
			name:     "no diagnosis",
			detail:   "retry-circuit-breaker: 4 failed attempts",
			wantSum:  "retry-circuit-breaker: 4 failed attempts",
			wantDiag: "",
		},
		{
			name:     "diagnosis without retry refused",
			detail:   "retry-circuit-breaker: 4 failed attempts; mechanic diagnosis: BRIEF FOR BUILD. Do not design.",
			wantSum:  "retry-circuit-breaker: 4 failed attempts",
			wantDiag: "BRIEF FOR BUILD. Do not design.",
		},
		{
			name:     "diagnosis with retry refused",
			detail:   "retry-circuit-breaker: 4 failed attempts; mechanic diagnosis: BRIEF FOR BUILD; retry refused: mechanic retry already spent",
			wantSum:  "retry-circuit-breaker: 4 failed attempts; retry refused: mechanic retry already spent",
			wantDiag: "BRIEF FOR BUILD",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotSum, gotDiag := splitMechanicDiagnosis(tc.detail)
			if gotSum != tc.wantSum || gotDiag != tc.wantDiag {
				t.Errorf("splitMechanicDiagnosis(%q) = (%q, %q), want (%q, %q)", tc.detail, gotSum, gotDiag, tc.wantSum, tc.wantDiag)
			}
		})
	}
}

func TestRunLinkMissingFaultSupersededByActiveRetry(t *testing.T) {
	const id = "item-a"
	const runID = "run-item-a-a1-n1"
	ctx := t.Context()

	t.Run("planner supersedes and holdWriter skips active retry", func(t *testing.T) {
		f, l := passFixture(t, id)
		at := l.cfg.Now()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, run.Record{
				RunID: runID, ItemID: id, LaneID: "lane-1", Backend: "fixture",
				State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
				StartedAt: at.Add(-2 * time.Second).Format(time.RFC3339), FinishedAt: at.Add(-time.Second).Format(time.RFC3339),
			}); err != nil {
				return err
			}
			if _, err := l.appendItemFaultTx(tx, ItemFault{
				ItemID: id, RunID: runID, LaneID: "lane-1",
				Reason: ReasonRunLinkMissing, Detail: ReasonRunLinkMissing + ": no refusal or landing",
			}); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO retries(retry_id,item_id,supersedes_run_id,requested_by,reason,requested_at) VALUES(?,?,?,?,?,?)`,
				"retry-"+id+"-"+runID, id, runID, "operator-session", "retry after diagnostic run", at.UnixMilli())
			return err
		})

		d := decisionFor(t, l, id).decision
		if d.Action != ActionRetry || d.SupersedesRunID != runID {
			t.Fatalf("decision = (%s, reason=%q, supersedes=%q), want retry superseding %s", d.Action, d.Reason, d.SupersedesRunID, runID)
		}

		// Clear the fault and verify holdWriter will not re-create it while the retry is active.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			faults, err := ReadItemFaults(tx.Reader())
			if err != nil {
				return err
			}
			return clearItemFault(tx, faults[id], at)
		})
		plans, _, err := l.passPlansModeWithHousekeeping(ctx, at, nil, false, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		var p plannedApplication
		for _, plan := range plans {
			if plan.decision.ItemID == id {
				p = plan
				break
			}
		}
		// Synthesize a stale hold decision from before the retry was written and run holdWriter.
		p.decision = Decision{ItemID: id, Action: ActionHold, Reason: ReasonRunLinkMissing + ": stale", SupersedesRunID: runID, LaneID: "lane-1"}
		p.hasItemFault = false
		if w := l.holdWriter(p, at); w != nil {
			if err := l.writeHolds(ctx, []*holdWrite{w}); err != nil {
				t.Fatal(err)
			}
		}
		if fault, held := activeFault(t, f, id); held {
			t.Fatalf("holdWriter re-created fault %+v despite active retry superseding %s", fault, runID)
		}
	})

	t.Run("AuthorizeRetry clears run-link-missing fault with empty RunID", func(t *testing.T) {
		f, l := passFixture(t, id)
		at := l.cfg.Now()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, run.Record{
				RunID: runID, ItemID: id, LaneID: "lane-1", Backend: "fixture",
				State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: countPtr(0),
				StartedAt: at.Add(-2 * time.Second).Format(time.RFC3339), FinishedAt: at.Add(-time.Second).Format(time.RFC3339),
			}); err != nil {
				return err
			}
			_, err := l.appendItemFaultTx(tx, ItemFault{
				ItemID: id, RunID: "", LaneID: "lane-1",
				Reason: ReasonRunLinkMissing, Detail: ReasonRunLinkMissing + ": unlinked fault",
			})
			return err
		})
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := AuthorizeRetry(ctx, tx, RetryRequest{
				ItemID: id, RunID: runID, By: "operator-session", Why: "retry unlinked run", At: at,
			})
			return err
		})
		if fault, held := activeFault(t, f, id); held {
			t.Fatalf("AuthorizeRetry left fault %+v active", fault)
		}
	})
}
