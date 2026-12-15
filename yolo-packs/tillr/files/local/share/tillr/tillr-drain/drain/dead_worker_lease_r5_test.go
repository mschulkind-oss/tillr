package drain

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDeadWorkerLeaseReconciledBeforeProjectionAndControls(t *testing.T) {
	ctx := context.Background()

	t.Run("dead_ended_run_with_unexpired_lane_lease_reconciled_before_projection_and_peer_progresses", func(t *testing.T) {
		f, l := passFixture(t, "item-a", "item-b")
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

		now := l.cfg.Now().UTC()
		futureLease := now.Add(30 * time.Minute).UnixMilli()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at)
				 VALUES('run-dead-a', 'item-a', 'lane-1', 'codex', 'running', ?, 0)`,
				now.Add(-2*time.Minute).UnixMilli(),
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`UPDATE runs SET state = 'timed_out', machine_state = 'interrupted', finished_at = ? WHERE run_id = 'run-dead-a'`,
				now.Add(-time.Minute).UnixMilli(),
			); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id, leased_until)
				 VALUES('lane-1', 'leased', 'leased', 'run-dead-a', ?)`,
				futureLease,
			)
			return err
		})

		reaped, err := l.reapDeadAndExpired(ctx, now, nil)
		if err != nil {
			t.Fatalf("reapDeadAndExpired: %v", err)
		}
		if !reaped {
			t.Fatalf("expected reapDeadAndExpired to release stale unexpired lease for ended run-dead-a")
		}
		if holder := laneHolder(t, f, "lane-1"); holder != "" {
			t.Fatalf("lane-1 still held by %q after reap, want free", holder)
		}

		blast, err := l.reconcileBeforeAdmission(ctx, now)
		if err != nil {
			t.Fatalf("reconcileBeforeAdmission: %v", err)
		}
		if blast.HasFaults() || blast.GlobalHalt {
			t.Fatalf("reconcileBeforeAdmission faults = %+v, want none", blast)
		}

		plans := mustPlan(t, l)
		var dispatched bool
		for _, p := range plans {
			if p.decision.Action == ActionDispatch && (p.decision.ItemID == "item-a" || p.decision.ItemID == "item-b") {
				dispatched = true
			}
		}
		if !dispatched {
			t.Fatalf("expected ready peer to dispatch after dead lease reap, got %+v", plans)
		}
	})

	t.Run("dead_pid_worker_on_blocked_item_reconciled_without_invalid_tuple_and_peer_progresses", func(t *testing.T) {
		f, l := passFixture(t, "item-a", "item-b")
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

		now := l.cfg.Now().UTC()
		futureLease := now.Add(30 * time.Minute).UnixMilli()
		selfPID := os.Getpid()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
				 VALUES('run-dead-pid', 'item-a', 'lane-1', 'codex', 'running', ?, 0, ?, '999999999-dead')`,
				now.Add(-time.Minute).UnixMilli(), selfPID,
			); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id, leased_until)
				 VALUES('lane-1', 'leased', 'leased', 'run-dead-pid', ?)`,
				futureLease,
			)
			return err
		})
		runStreams(t, f, "run-dead-pid")

		reaped, err := l.reapDeadAndExpired(ctx, now, nil)
		if err != nil {
			t.Fatalf("reapDeadAndExpired: %v", err)
		}
		if !reaped {
			t.Fatalf("expected reapDeadAndExpired to reap dead-PID worker on blocked item-a")
		}
		if holder := laneHolder(t, f, "lane-1"); holder != "" {
			t.Fatalf("lane-1 still held by %q after reap, want free", holder)
		}

		blast, err := l.reconcileBeforeAdmission(ctx, now)
		if err != nil {
			t.Fatalf("reconcileBeforeAdmission: %v", err)
		}
		if blast.HasFaults() || blast.GlobalHalt {
			t.Fatalf("reconcileBeforeAdmission faults = %+v, want none", blast)
		}

		fixtureRead(t, f, func(r *store.Reader) error {
			part, err := statepartition.PartitionSnapshot(r)
			if err != nil {
				return err
			}
			if got := part.Of("item-a"); got != statepartition.BucketHeld {
				t.Fatalf("PartitionOf(item-a) = %q, want %q (faults=%+v)", got, statepartition.BucketHeld, part.Faults)
			}
			if got := part.Of("item-b"); got != statepartition.BucketReady {
				t.Fatalf("PartitionOf(item-b) = %q, want %q (faults=%+v)", got, statepartition.BucketReady, part.Faults)
			}
			return nil
		})

		plans := mustPlan(t, l)
		var peerDispatched bool
		for _, p := range plans {
			if p.decision.ItemID == "item-b" && p.decision.Action == ActionDispatch {
				peerDispatched = true
			}
		}
		if !peerDispatched {
			t.Fatalf("expected ready peer item-b to dispatch, got %+v", plans)
		}
	})

	t.Run("negative_control_live_matching_holder_is_protected_even_when_item_blocked", func(t *testing.T) {
		f, l := passFixture(t, "item-a", "item-b")
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

		now := l.cfg.Now().UTC()
		futureLease := now.Add(30 * time.Minute).UnixMilli()
		selfPID := os.Getpid()
		selfStart, err := run.ProcessStart(selfPID)
		if err != nil || selfStart == "" {
			t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
				 VALUES('run-live-a', 'item-a', 'lane-1', 'codex', 'running', ?, 0, ?, ?)`,
				now.Add(-time.Minute).UnixMilli(), selfPID, selfStart,
			); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id, leased_until)
				 VALUES('lane-1', 'leased', 'leased', 'run-live-a', ?)`,
				futureLease,
			)
			return err
		})
		runStreams(t, f, "run-live-a")

		reaped, err := l.reapDeadAndExpired(ctx, now, nil)
		if err != nil {
			t.Fatalf("reapDeadAndExpired: %v", err)
		}
		if reaped {
			t.Fatalf("reapDeadAndExpired unexpectedly evicted live matching holder run-live-a")
		}
		if holder := laneHolder(t, f, "lane-1"); holder != "run-live-a" {
			t.Fatalf("lane-1 holder = %q, want run-live-a", holder)
		}
	})

	t.Run("negative_control_reused_pid_detected_as_dead_and_reconciled", func(t *testing.T) {
		f, l := passFixture(t, "item-a", "item-b")
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

		now := l.cfg.Now().UTC()
		futureLease := now.Add(30 * time.Minute).UnixMilli()
		selfPID := os.Getpid()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
				 VALUES('run-reused-pid', 'item-a', 'lane-1', 'codex', 'running', ?, 0, ?, '11111111-old-start')`,
				now.Add(-time.Minute).UnixMilli(), selfPID,
			); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id, leased_until)
				 VALUES('lane-1', 'leased', 'leased', 'run-reused-pid', ?)`,
				futureLease,
			)
			return err
		})
		runStreams(t, f, "run-reused-pid")

		reaped, err := l.reapDeadAndExpired(ctx, now, nil)
		if err != nil {
			t.Fatalf("reapDeadAndExpired: %v", err)
		}
		if !reaped {
			t.Fatalf("expected reapDeadAndExpired to detect reused PID and reap run-reused-pid")
		}
		if holder := laneHolder(t, f, "lane-1"); holder != "" {
			t.Fatalf("lane-1 holder = %q, want free", holder)
		}
		blast, err := l.reconcileBeforeAdmission(ctx, now)
		if err != nil {
			t.Fatalf("reconcileBeforeAdmission: %v", err)
		}
		if blast.HasFaults() {
			t.Fatalf("reconcileBeforeAdmission faults = %+v, want none", blast)
		}
	})

	t.Run("negative_control_real_cross_item_lane_collision_still_detected", func(t *testing.T) {
		f, l := passFixture(t, "item-a", "item-b", "item-c")
		l.cfg.Lanes = []string{"lane-1", "lane-2"}
		l.cfg.Steps = streamSteps{&recordingSteps{}, f.root}

		now := l.cfg.Now().UTC()
		futureLease := now.Add(30 * time.Minute).UnixMilli()
		selfPID := os.Getpid()
		selfStart, err := run.ProcessStart(selfPID)
		if err != nil || selfStart == "" {
			t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(
				`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start)
				 VALUES
				   ('run-live-a', 'item-a', 'lane-1', 'codex', 'running', ?, 0, ?, ?),
				   ('run-live-b', 'item-b', 'lane-1', 'codex', 'running', ?, 0, ?, ?)`,
				now.Add(-time.Minute).UnixMilli(), selfPID, selfStart,
				now.Add(-time.Minute).UnixMilli(), selfPID, selfStart,
			); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT OR REPLACE INTO lanes(lane_id, state, retention_state, run_id, leased_until)
				 VALUES('lane-1', 'leased', 'leased', 'run-live-a', ?)`,
				futureLease,
			)
			return err
		})
		runStreams(t, f, "run-live-a")
		runStreams(t, f, "run-live-b")

		reaped, err := l.reapDeadAndExpired(ctx, now, nil)
		if err != nil {
			t.Fatalf("reapDeadAndExpired: %v", err)
		}
		if reaped {
			t.Fatalf("reapDeadAndExpired unexpectedly evicted live colliding runs")
		}

		blast, err := l.reconcileBeforeAdmission(ctx, now)
		if err != nil {
			t.Fatalf("reconcileBeforeAdmission: %v", err)
		}
		if !blast.GlobalHalt || blast.AllowsItem("item-c") {
			t.Fatalf("expected GlobalHalt blocking item-c on real cross-item collision, got %+v", blast)
		}
		var hasCollision bool
		for _, flt := range blast.Faults {
			if flt.Kind == statepartition.FaultCrossItemLeaseCollision {
				hasCollision = true
			}
		}
		if !hasCollision {
			t.Fatalf("expected %s in faults, got %+v", statepartition.FaultCrossItemLeaseCollision, blast.Faults)
		}
	})
}
