package drain

import (
	"context"
	"os"
	"os/exec"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReapOrphanedPostGateReadOnlyRuns(t *testing.T) {
	ctx := context.Background()

	t.Run("dead_paired_review_and_compliance_runs_are_settled_and_ended", func(t *testing.T) {
		f, l := passFixture(t, "item-a", "item-other")
		const (
			laneID        = "desk-fast-gate-runtime"
			groupID       = "run-item-a-a1-n1-pgr-6998a35ffff8-judge"
			reviewRunID   = "run-item-a-a1-n1-pgr-landing-d6709cd4-judge-fresh"
			compRunID     = "run-item-a-a1-n1-pgr-compliance-29a3e147-judge-fresh"
		)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			stmts := []string{
				`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES ('` + laneID + `', 'idle', NULL, NULL)`,
				`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, node, state, started_at, finished_at)
				 VALUES ('` + reviewRunID + `', 'item-a', '` + laneID + `', 'fixture', 'review', 'post-gate-landing-d6709cd4', 'running', 1, 0)`,
				`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, node, state, started_at, finished_at)
				 VALUES ('` + compRunID + `', 'item-a', '` + laneID + `', 'fixture', 'compliance', 'post-gate-compliance-29a3e147', 'running', 1, 0)`,
				`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled)
				 VALUES ('` + reviewRunID + `', '` + groupID + `', 'item-a', '` + laneID + `', 0)`,
				`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled)
				 VALUES ('` + compRunID + `', '` + groupID + `', 'item-a', '` + laneID + `', 0)`,
			}
			for _, q := range stmts {
				if _, err := tx.Exec(q); err != nil {
					return err
				}
			}
			return nil
		})

		// Even before reaping, paired post-gate readers on the same item must not
		// trigger a global cross-item-lease-collision halt.
		fixtureRead(t, f, func(r *store.Reader) error {
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				return err
			}
			if blast.GlobalHalt || !blast.AllowsItem("item-other") {
				t.Fatalf("pre-reap AssessSnapshot unexpectedly halted admission: %+v", blast)
			}
			return nil
		})

		reaped, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil)
		if err != nil {
			t.Fatalf("reapDeadAndExpired: %v", err)
		}
		if !reaped {
			t.Fatalf("expected reapDeadAndExpired to settle orphaned read-only runs")
		}

		fixtureRead(t, f, func(r *store.Reader) error {
			for _, id := range []string{reviewRunID, compRunID} {
				var state, endCause string
				if err := r.QueryRow(`SELECT state, COALESCE(end_cause,'') FROM runs WHERE run_id = ?`, id).Scan(&state, &endCause); err != nil {
					return err
				}
				if state != run.StateTimedOut || endCause != run.EndLeaseReclaimed {
					t.Errorf("run %s = (%q, %q), want (%q, %q)", id, state, endCause, run.StateTimedOut, run.EndLeaseReclaimed)
				}
				var settled int
				if err := r.QueryRow(`SELECT settled FROM read_only_runs WHERE run_id = ?`, id).Scan(&settled); err != nil {
					return err
				}
				if settled != 1 {
					t.Errorf("read_only_runs %s settled = %d, want 1", id, settled)
				}
			}
			blast, err := statepartition.AssessSnapshot(r)
			if err != nil {
				return err
			}
			if blast.GlobalHalt || blast.HasFaults() {
				t.Fatalf("post-reap AssessSnapshot faults = %+v, want none", blast.Faults)
			}
			return nil
		})
	})

	t.Run("live_post_gate_reader_process_is_not_reaped", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		storeID, err := run.ProcessStoreIdentity(f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		const liveRunID = "run-item-a-a1-n1-pgr-landing-live-judge-fresh"
		cmd := exec.Command("sleep", "30")
		cmd.Env = append(os.Environ(),
			"TILLR_RUN_ID="+liveRunID,
			"TILLR_LOOP_STORE="+storeID,
		)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
				_, _ = cmd.Process.Wait()
			}
		})

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
				 VALUES (?, 'item-a', 'lane-1', 'fixture', 'review', 'running', 1, 0)`,
				liveRunID,
			); err != nil {
				return err
			}
			_, err := tx.Exec(
				`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled)
				 VALUES (?, 'grp-live', 'item-a', 'lane-1', 0)`,
				liveRunID,
			)
			return err
		})

		if _, err := l.reapDeadAndExpired(ctx, l.cfg.Now(), nil); err != nil {
			t.Fatalf("reapDeadAndExpired: %v", err)
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			var state string
			if err := r.QueryRow(`SELECT state FROM runs WHERE run_id = ?`, liveRunID).Scan(&state); err != nil {
				return err
			}
			if state != run.StateRunning {
				t.Fatalf("live review run state = %q, want %q", state, run.StateRunning)
			}
			var settled int
			if err := r.QueryRow(`SELECT settled FROM read_only_runs WHERE run_id = ?`, liveRunID).Scan(&settled); err != nil {
				return err
			}
			if settled != 0 {
				t.Fatalf("live review read_only_runs settled = %d, want 0", settled)
			}
			return nil
		})
	})
}
