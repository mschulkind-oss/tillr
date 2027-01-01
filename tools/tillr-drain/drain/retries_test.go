package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestAuthorizeRetryClosesBypassedConflictAndReRaisesOnRepeat(t *testing.T) {
	ctx := context.Background()
	f, l, id := provenanceFixture(t, true, "build the thing")
	attachForegroundWatch(t, f, true)

	report := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1\nRESULT: blocked"
	run1 := "run-first"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, artifact_refs, started_at, finished_at) VALUES(?, ?, 'lane-1', 'fixture', ?, 0, '[]', 1, 1)`, run1, id, run.StateExited)
		return err
	})
	if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: run1}}, report); err != nil {
		t.Fatal(err)
	}
	c1, ok := conflictOf(t, f, id)
	if !ok || c1.Status != "raised" || c1.WaitingOn != "design" || c1.DesignRunID != "" || c1.Mover != "" {
		t.Fatalf("initial conflict = %+v, ok=%v", c1, ok)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID:            id,
			RunID:             run1,
			By:                "operator",
			Why:               "stay within R-OD1",
			At:                l.cfg.Now(),
			ResetAttempts:     true,
			RaiseTokenCeiling: 20_000_000,
		})
		return err
	})

	var raisedCeilings int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.retry-token-ceiling' AND object_id = ?
			AND json_extract(payload, '$.max_tokens') = 20000000`, id).Scan(&raisedCeilings)
	})
	if raisedCeilings != 1 {
		t.Fatalf("raised token-ceiling events = %d, want 1", raisedCeilings)
	}

	cClosed, ok := conflictOf(t, f, id)
	if !ok {
		t.Fatal("missing conflict after AuthorizeRetry")
	}
	if cClosed.Status != "raised" || cClosed.WaitingOn != "design" || cClosed.Mover != "" {
		t.Fatalf("design conflict changed through obsolete owner retry = %+v", cClosed)
	}
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state)
	})
	if state != StateBlocked {
		t.Fatalf("item state = %q, want blocked on design", state)
	}

	// Subsequent worker hits the same settled decision again: opens a fresh bypassed
	// conflict rather than triggering repeatedAnsweredObstacle.
	run2 := "run-second"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, artifact_refs, started_at, finished_at) VALUES(?, ?, 'lane-1', 'fixture', ?, 0, '[]', 2, 2)`, run2, id, run.StateExited)
		return err
	})
	if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: run2}}, report); err != nil {
		t.Fatal(err)
	}
	c2, ok := conflictOf(t, f, id)
	if !ok {
		t.Fatal("missing second conflict")
	}
	if c2.ConflictID == c1.ConflictID || c2.Status != "raised" || c2.WaitingOn != "design" || c2.DesignRunID != "" || c2.Mover != "" || len(c2.CitedDecisions) == 0 {
		t.Fatalf("re-raised conflict = %+v", c2)
	}
	var conflictCount int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, item.ConflictKind, id).Scan(&conflictCount)
	})
	if conflictCount != 2 {
		t.Fatalf("conflict event count = %d, want 2 (raised/design then re-raised/design)", conflictCount)
	}
}

func TestAuthorizeRetryClearsOnlyRetryOwnedBlockedState(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name         string
		setup        func(*testing.T, refusalLoopFixture, *Loop, string, string)
		wantState    string
		wantWaiter   string
		wantDispatch bool
	}{
		{
			name: "retry-owned verifier hold",
			setup: func(t *testing.T, f refusalLoopFixture, l *Loop, id, runID string) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if _, err := item.SetState(ctx, tx, id, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "owner", Reason: "retry required"}); err != nil {
						return err
					}
					_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: id, RunID: runID, Reason: reasonVerifyTriage, Detail: "verifier repeat needs retry"})
					return err
				})
			},
			wantState:    StateInQueue,
			wantDispatch: true,
		},
		{
			name: "open owner question survives",
			setup: func(t *testing.T, f refusalLoopFixture, l *Loop, id, runID string) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if _, err := item.SetState(ctx, tx, id, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "owner", Reason: "owner question"}); err != nil {
						return err
					}
					return item.RecordConflict(tx, item.Conflict{
						ConflictID: "conflict-owner-question", ItemID: id, RunID: runID,
						Text: "May the API change?", Status: "question", WaitingOn: "owner",
						QuestionRef: "docs/design/question.md#OQ-1", QuestionHead: "head", QuestionRunID: runID,
					}, l.cfg.Now())
				})
			},
			wantState:  StateBlocked,
			wantWaiter: "owner",
		},
		{
			name: "unmet dependency survives",
			setup: func(t *testing.T, f refusalLoopFixture, l *Loop, id, _ string) {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-blocker','Blocker',?,?)`, StateInQueue, l.cfg.Now().UnixMilli()); err != nil {
						return err
					}
					if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES(?, 'item-blocker', 'blocked_by')`, id); err != nil {
						return err
					}
					_, err := item.SetState(ctx, tx, id, StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "item:item-blocker", Reason: "needs dependency"})
					return err
				})
			},
			wantState:  StateBlocked,
			wantWaiter: "item:item-blocker",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, id := provenanceFixture(t, true, "build the thing")
			runID := "run-retry-blocked"
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(
					`INSERT INTO runs(run_id,item_id,lane_id,backend,state,exit_code,artifact_refs,started_at,finished_at) VALUES(?,?, 'lane-1','fixture',?,0,'[]',1,1)`,
					runID, id, run.StateExited,
				)
				return err
			})
			tc.setup(t, f, l, id, runID)

			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := AuthorizeRetry(ctx, tx, RetryRequest{
					ItemID: id, RunID: runID, By: "operator", Why: "authorized retry", At: l.cfg.Now().Add(time.Second),
				}); err != nil {
					return err
				}
				var state string
				if err := tx.Reader().QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
					return err
				}
				if state != tc.wantState {
					t.Fatalf("state inside retry transaction = %q, want %q", state, tc.wantState)
				}
				var retries int
				if err := tx.Reader().QueryRow(`SELECT COUNT(*) FROM retries WHERE item_id=? AND supersedes_run_id=?`, id, runID).Scan(&retries); err != nil {
					return err
				}
				if retries != 1 {
					t.Fatalf("retry authorizations inside transaction = %d, want 1", retries)
				}
				return nil
			})

			var state string
			var waiting *item.WaitingOn
			fixtureRead(t, f, func(r *store.Reader) error {
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
					return err
				}
				var err error
				waiting, _, err = item.ReadWaitingOn(r, id)
				return err
			})
			if state != tc.wantState {
				t.Fatalf("state after retry = %q, want %q", state, tc.wantState)
			}
			if tc.wantWaiter == "" {
				if waiting != nil {
					t.Fatalf("released item still has waiting_on = %+v", waiting)
				}
			} else if waiting == nil || waiting.Waiter != tc.wantWaiter {
				t.Fatalf("waiting_on = %+v, want waiter %q", waiting, tc.wantWaiter)
			}
			if tc.wantDispatch {
				decision := decisionFor(t, l, id).decision
				if decision.Action != ActionDispatch && decision.Action != ActionRetry {
					t.Fatalf("authorized retry is not runnable: %+v", decision)
				}
			}
		})
	}
}

func TestAuthorizeRetryBudgetExhaustedRequiresUnjudgedAck(t *testing.T) {
	ctx := context.Background()
	f, l, id := provenanceFixture(t, true, "build the thing")
	run1 := "run-budget-1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, end_cause, exit_code, artifact_refs, started_at, finished_at)
			 VALUES(?, ?, 'lane-1', 'fixture', ?, ?, 0, '[]', 1, 1)`,
			run1, id, run.StateExited, run.EndBudgetExhausted,
		)
		return err
	})

	// Without --acknowledge unjudged, AuthorizeRetry must refuse.
	var noAckErr error
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, noAckErr = AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID: id,
			RunID:  run1,
			By:     "operator",
			Why:    "inspected work",
			At:     l.cfg.Now(),
		})
		return nil
	})
	if noAckErr == nil || !strings.Contains(noAckErr.Error(), "--acknowledge unjudged") {
		t.Fatalf("AuthorizeRetry without ack err = %v, want --acknowledge unjudged refusal", noAckErr)
	}

	// With --acknowledge unjudged, AuthorizeRetry must accept.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID:      id,
			RunID:       run1,
			By:          "operator",
			Why:         "inspected work",
			Acknowledge: RetryAckUnjudged,
			At:          l.cfg.Now(),
		})
		return err
	})
}

func TestAuthorizeRetrySupersedesOrphanedRunWithNoLivePID(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name           string
		zeroByteRecord bool
		ack            string
	}{
		{name: "zero-byte run.record.json without ack", zeroByteRecord: true},
		{name: "missing run.record.json with unjudged ack", zeroByteRecord: false, ack: RetryAckUnjudged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, id := provenanceFixture(t, true, "build the thing")
			runID := "run-orphan-1"
			laneID := "lane-1"
			runDir := RunDir(f.root, runID)
			if err := os.MkdirAll(filepath.Join(runDir, "artifacts"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.zeroByteRecord {
				if err := os.WriteFile(filepath.Join(runDir, RunRecordFile), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(runDir, "artifacts", "verdict"), []byte(`{"verdict":"pass"}`+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(
					`INSERT INTO runs(run_id, item_id, lane_id, backend, seat, workflow, node, state, started_at, finished_at, artifact_refs)
					 VALUES(?, ?, ?, 'fixture', 'build', 'work', 'verify', ?, ?, 0, '[]')`,
					runID, id, laneID, run.StateRunning, l.cfg.Now().UnixMilli(),
				); err != nil {
					return err
				}
				if _, err := tx.Exec(
					`INSERT INTO lanes(lane_id, state, retention_state, run_id, leased_until) VALUES(?, ?, ?, ?, NULL)
					 ON CONFLICT(lane_id) DO UPDATE SET state = excluded.state, retention_state = excluded.retention_state, run_id = excluded.run_id`,
					laneID, run.LaneStateLeased, run.LaneRetentionLeased, runID,
				); err != nil {
					return err
				}
				if _, err := tx.Exec(
					`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome)
					 VALUES(?, 1, 'verify', ?, 'running')
					 ON CONFLICT(run_id) DO UPDATE SET outcome = 'running'`,
					id, runID,
				); err != nil {
					return err
				}
				return appendEffect(tx, loopOrphanedKind, runID, struct{}{}, l.cfg.Now())
			})

			var got Retry
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var err error
				got, err = AuthorizeRetry(ctx, tx, RetryRequest{
					StorePath:   f.storePath,
					ItemID:      id,
					RunID:       runID,
					By:          "operator",
					Why:         "supersede orphaned run",
					Acknowledge: tc.ack,
					At:          l.cfg.Now(),
				})
				return err
			})
			if got.SupersedesRunID != runID {
				t.Fatalf("SupersedesRunID = %q, want %q", got.SupersedesRunID, runID)
			}

			var runState, endCause, nodeOutcome, retrySupersedes string
			var part statepartition.Partition
			fixtureRead(t, f, func(r *store.Reader) error {
				if err := r.QueryRow(
					`SELECT state, COALESCE(end_cause, '') FROM runs WHERE run_id = ?`,
					runID,
				).Scan(&runState, &endCause); err != nil {
					return err
				}
				if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id = ?`, runID).Scan(&nodeOutcome); err != nil {
					return err
				}
				if err := r.QueryRow(`SELECT supersedes_run_id FROM retries WHERE item_id = ?`, id).Scan(&retrySupersedes); err != nil {
					return err
				}
				var pErr error
				part, pErr = statepartition.PartitionSnapshotForItems(r, []string{id})
				return pErr
			})
			if runState != run.StateTimedOut || endCause != run.EndLeaseReclaimed {
				t.Fatalf("runs row = (%q, %q), want (%q, %q)", runState, endCause, run.StateTimedOut, run.EndLeaseReclaimed)
			}
			if nodeOutcome != "interrupted" {
				t.Fatalf("node_runs.outcome = %q, want %q", nodeOutcome, "interrupted")
			}
			if retrySupersedes != runID {
				t.Fatalf("retries.supersedes_run_id = %q, want %q", retrySupersedes, runID)
			}
			if holder := laneHolder(t, f, laneID); holder != "" {
				t.Fatalf("lane %s still leased to %q after retry", laneID, holder)
			}
			if b := part.Of(id); b == statepartition.BucketActive {
				t.Fatalf("item %q partition bucket = %q, want non-active", id, b)
			}
		})
	}
}

func TestAuthorizeRetryRefusesWhenLiveOSWorkerRunning(t *testing.T) {
	ctx := context.Background()

	t.Run("live runner_pid on runs row", func(t *testing.T) {
		f, l, id := provenanceFixture(t, true, "build the thing")
		runID := "run-live-pid"
		selfPID := os.Getpid()
		selfStart, err := run.ProcessStart(selfPID)
		if err != nil || selfStart == "" {
			t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
				 VALUES(?, ?, 'lane-1', 'fixture', ?, ?, 0, ?, ?)`,
				runID, id, run.StateRunning, l.cfg.Now().UnixMilli(), selfPID, selfStart,
			)
			return err
		})

		var retryErr error
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, retryErr = AuthorizeRetry(ctx, tx, RetryRequest{
				StorePath: f.storePath,
				ItemID:    id,
				RunID:     runID,
				By:        "operator",
				Why:       "should refuse live pid",
				At:        l.cfg.Now(),
			})
			return nil
		})
		want := `has an active running attempt; wait for it to settle before retrying`
		if retryErr == nil || !strings.Contains(retryErr.Error(), want) {
			t.Fatalf("AuthorizeRetry err = %v, want %q", retryErr, want)
		}
	})

	t.Run("live worker process in proc", func(t *testing.T) {
		f, l, id := provenanceFixture(t, true, "build the thing")
		runID := "run-live-proc"
		resolvedStore, err := processStoreIdentity(f.storePath)
		if err != nil {
			t.Fatalf("processStoreIdentity: %v", err)
		}
		cmd := exec.Command("sleep", "60")
		cmd.Env = append(os.Environ(),
			"TILLR_RUN_ID="+runID,
			"TILLR_LOOP_STORE="+resolvedStore,
		)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start marked process: %v", err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at)
				 VALUES(?, ?, 'lane-1', 'fixture', ?, ?, 0)`,
				runID, id, run.StateRunning, l.cfg.Now().UnixMilli(),
			)
			return err
		})

		var retryErr error
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, retryErr = AuthorizeRetry(ctx, tx, RetryRequest{
				StorePath: f.storePath,
				ItemID:    id,
				RunID:     runID,
				By:        "operator",
				Why:       "should refuse live worker",
				At:        l.cfg.Now(),
			})
			return nil
		})
		want := `has an active running attempt; wait for it to settle before retrying`
		if retryErr == nil || !strings.Contains(retryErr.Error(), want) {
			t.Fatalf("AuthorizeRetry err = %v, want %q", retryErr, want)
		}
	})
}

// refusedRetryDecision is the hold a plan returns for an authorization whose acknowledgment
// does not match the run outcome.
func refusedRetryDecision(itemID string, requestedAt time.Time) plannedApplication {
	return plannedApplication{decision: Decision{
		ItemID: itemID, Action: ActionHold, Reason: ReasonRetryJudged,
		RetryID: "retry-refused", SupersedesRunID: "run-refused",
		RetryRequestedAt: requestedAt.UnixMilli(),
	}}
}

func TestWithdrawRefusedRetryAutomaticallyAndReplacementIsNoOp(t *testing.T) {
	ctx := context.Background()
	f, l, id := provenanceFixture(t, true, "build the thing")
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO retries(retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at) VALUES (?, ?, ?, ?, ?, ?)`,
			"retry-refused", id, "run-refused", "owner", "why", at.UnixMilli(),
		)
		return err
	})
	if got := holdlifecycle.ClassifyFaultState(ReasonRetryJudged); got != holdlifecycle.StateRetryRefused {
		t.Fatalf("retry-judged classifies as %q, want retry_refused", got)
	}

	// A replacement lands before the withdrawal: the planned version no longer matches.
	replacedAt := at.Add(time.Minute)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE retries SET requested_at = ?, reason = ? WHERE retry_id = ?`,
			replacedAt.UnixMilli(), "replacement", "retry-refused")
		return err
	})
	if changed, err := l.withdrawRefusedRetries(ctx, []plannedApplication{refusedRetryDecision(id, at)}); err != nil || changed {
		t.Fatalf("stale withdrawal: changed=%v err=%v", changed, err)
	}
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := runhistory.ReadRetriesForItems(r, []string{id})
		if err != nil {
			return err
		}
		if row, ok := rows[id]; !ok || row.Reason != "replacement" {
			t.Fatalf("replacement not active after stale withdrawal: %+v (present %v)", row, ok)
		}
		events, err := r.EventsOfKind(0, runhistory.RetryWithdrawKind)
		if err != nil {
			return err
		}
		if len(events) != 0 {
			t.Fatalf("stale withdrawal wrote %d events, want 0", len(events))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// With the authorization still the one the plan refused, the drain withdraws it
	// automatically, keeps the refusal text, supplies no acknowledgment, and both readers
	// ignore it.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE retries SET requested_at = ?, reason = ? WHERE retry_id = ?`,
			at.UnixMilli(), "why", "retry-refused")
		return err
	})
	if changed, err := l.withdrawRefusedRetries(ctx, []plannedApplication{refusedRetryDecision(id, at)}); err != nil || !changed {
		t.Fatalf("committed withdrawal: changed=%v err=%v", changed, err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := runhistory.ReadRetries(r)
		if err != nil {
			return err
		}
		if _, ok := rows[id]; ok {
			t.Fatalf("ReadRetries still returns the withdrawn authorization: %+v", rows[id])
		}
		scoped, err := runhistory.ReadRetriesForItems(r, []string{id})
		if err != nil {
			return err
		}
		if _, ok := scoped[id]; ok {
			t.Fatalf("ReadRetriesForItems still returns the withdrawn authorization")
		}
		acks, err := runhistory.ReadRetryAcks(r)
		if err != nil {
			return err
		}
		if len(acks) != 0 {
			t.Fatalf("withdrawal supplied an acknowledgment: %v", acks)
		}
		events, err := r.EventsOfKind(0, runhistory.RetryWithdrawKind)
		if err != nil {
			return err
		}
		if len(events) != 1 || !strings.Contains(string(events[0].Payload), ReasonRetryJudged) {
			t.Fatalf("withdrawal events = %+v, want one carrying %q", events, ReasonRetryJudged)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPassReplansAfterWithdrawingRefusedRetry(t *testing.T) {
	f, l := passFixture(t, "item-a")
	at := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		const runID = "run-judged"
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at)
			VALUES(?, 'item-a', 'lane-1', 'fixture', ?, 0, ?, ?)`, runID, run.StateExited, at.UnixMilli(), at.UnixMilli()); err != nil {
			return err
		}
		if err := appendEffect(tx, GateVerdictKind, runID, map[string]string{"result": "fail"}, at); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO retries(retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at)
			VALUES ('retry-judged', 'item-a', ?, 'owner', 'why', ?)`, runID, at.UnixMilli())
		return err
	})
	if d := planFor(t, l, "item-a"); d.Action != ActionHold || d.Reason != ReasonRetryJudged || d.RetryID != "retry-judged" || d.RetryRequestedAt != at.UnixMilli() {
		t.Fatalf("expected a refused retry, got %+v", d)
	}
	var plans int
	hook := func() {
		plans++
		if plans == 2 {
			fixtureRead(t, f, func(r *store.Reader) error {
				retries, err := runhistory.ReadRetries(r)
				if _, ok := retries["item-a"]; ok {
					t.Fatal("second plan still sees the refused retry as active")
				}
				return err
			})
		}
	}
	planningPassStarted.Store(&hook)
	defer planningPassStarted.Store(nil)
	if _, err := l.passMode(context.Background(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if plans != 2 {
		t.Fatalf("planner ran %d times after a committed withdrawal, want 2", plans)
	}
}
