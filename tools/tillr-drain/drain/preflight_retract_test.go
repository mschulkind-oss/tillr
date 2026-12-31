package drain

import (
	"bytes"
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestResolvePreflightElsewhereClosesPreflightNodeRunWithoutRetractLoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	var reportBuf bytes.Buffer
	l.cfg.Report = &reportBuf

	runID := "run-item-a-a1-n1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES ('item-a', 1, 'design', ?, 'running')`,
			runID,
		); err != nil {
			return err
		}
		d := Decision{
			Action: ActionDispatch,
			ItemID: "item-a",
			LaneID: "lane-1",
			Seat:   "design",
			RunRequest: &run.Request{
				RunID:   runID,
				ItemID:  "item-a",
				LaneID:  "lane-1",
				Backend: "fixture",
				NodeID:  "design",
			},
		}
		return appendEffect(tx, dispatchStartedKind, runID, pendingWork{
			Decision: d,
			Done:     true,
		}, l.cfg.Now().UTC())
	})

	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := l.resolvePreflightElsewhere(ctx, "item-a", runID, baseSHA, "superseded on trunk"); err != nil {
		t.Fatalf("resolvePreflightElsewhere: %v", err)
	}

	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	var running int
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM node_runs WHERE run_id = ? AND outcome = 'running'`, runID).Scan(&running)
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if running != 0 {
		t.Fatalf("running node_runs for preflight run %s = %d, want 0", runID, running)
	}

	if err := l.releaseUnlaunchedClaims(ctx); err != nil {
		t.Fatalf("releaseUnlaunchedClaims: %v", err)
	}
	if reportBuf.Len() != 0 {
		t.Fatalf("expected 0 retract reports after resolvePreflightElsewhere, got:\n%s", reportBuf.String())
	}
}

func TestRetractClaimSelfHealsAlreadyRetiredUnlaunchedNodeRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	var reportBuf bytes.Buffer
	l.cfg.Report = &reportBuf

	runID := "run-item-a-a1-n1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = 'resolved-elsewhere' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES ('item-a', 1, 'design', ?, 'running')`,
			runID,
		); err != nil {
			return err
		}
		d := Decision{
			Action: ActionDispatch,
			ItemID: "item-a",
			LaneID: "lane-1",
			Seat:   "design",
			RunRequest: &run.Request{
				RunID:   runID,
				ItemID:  "item-a",
				LaneID:  "lane-1",
				Backend: "fixture",
				NodeID:  "design",
			},
		}
		return appendEffect(tx, dispatchStartedKind, runID, pendingWork{
			Decision: d,
			Done:     true,
		}, l.cfg.Now().UTC())
	})

	if err := l.releaseUnlaunchedClaims(ctx); err != nil {
		t.Fatalf("first releaseUnlaunchedClaims: %v", err)
	}
	reportBuf.Reset()

	// Second pass must find 0 leftover running node_runs and emit 0 retractions.
	if err := l.releaseUnlaunchedClaims(ctx); err != nil {
		t.Fatalf("second releaseUnlaunchedClaims: %v", err)
	}
	if reportBuf.Len() != 0 {
		t.Fatalf("expected 0 retract reports on second pass (self-healed), got:\n%s", reportBuf.String())
	}
}
