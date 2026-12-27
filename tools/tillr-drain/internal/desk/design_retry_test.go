package desk

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	_ = event.Register("drain.workflow-released", drainmodel.Utility)
}

func TestAuthorizeDesignRetryNodeFailedHold(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	seedStore := func(t *testing.T, status, designRunID string, outcome string) (*store.Store, string, string) {
		t.Helper()
		storePath := filepath.Join(t.TempDir(), "state.db")
		s, err := store.Open(ctx, storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		answerRun := "run-item-a-a1-n1"
		checkRun := "run-item-a-a1-n2"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(storelog.RollingDDL); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO items(item_id, kind, title, state, body_ref, updated_at) VALUES('item-a', '', 'item-a', 'in-queue', 'briefs/item-a.md', ?)`, now.Unix()); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id = 'item-a'`); err != nil {
				return err
			}
			for _, id := range []string{answerRun, checkRun} {
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, end_cause) VALUES(?, 'item-a', 'lane-1', 'pi', 'exited', ?, ?, 'normal-exit')`, id, now.Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'answer', ?, 'passed'), ('item-a', 1, 'check', ?, ?)`, answerRun, checkRun, outcome); err != nil {
				return err
			}
			if err := item.RecordConflict(tx, item.Conflict{
				ConflictID:      "conflict-item-a",
				ItemID:          "item-a",
				RunID:           "run-item-a-a0",
				BodyRef:         "briefs/item-a.md",
				Text:            "needs design clarification",
				Status:          "awaiting",
				WaitingOn:       "design",
				DesignRunID:     answerRun,
				BlockedCriteria: []string{"c1"},
			}, now); err != nil {
				return err
			}
			if designRunID == "" {
				if err := item.RecordConflict(tx, item.Conflict{
					ConflictID:      "conflict-item-a",
					ItemID:          "item-a",
					RunID:           "run-item-a-a0",
					BodyRef:         "briefs/item-a.md",
					Text:            "needs design clarification",
					Status:          "awaiting",
					WaitingOn:       "design",
					DesignRunID:     checkRun,
					BlockedCriteria: []string{"c1"},
				}, now.Add(500*time.Millisecond)); err != nil {
					return err
				}
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:      "conflict-item-a",
				ItemID:          "item-a",
				RunID:           "run-item-a-a0",
				BodyRef:         "briefs/item-a.md",
				Text:            "needs design clarification",
				Status:          status,
				WaitingOn:       "design",
				DesignRunID:     designRunID,
				BlockedCriteria: []string{"c1"},
			}, now.Add(time.Second))
		}); err != nil {
			t.Fatal(err)
		}
		return s, answerRun, checkRun
	}

	nodeHoldFailed := func(_ *store.Reader, _ string) (string, error) {
		return "node-failed: check", nil
	}
	nodeHoldNone := func(_ *store.Reader, _ string) (string, error) {
		return "", nil
	}

	for _, tc := range []struct {
		name        string
		status      string
		designRunID string
	}{
		{name: "awaiting on check", status: "awaiting", designRunID: "run-item-a-a1-n2"},
		{name: "raised on check", status: "raised", designRunID: "run-item-a-a1-n2"},
		{name: "raised with cleared DesignRunID", status: "raised", designRunID: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, answerRun, checkRun := seedStore(t, tc.status, tc.designRunID, "failed")

			// Naming the earlier passed answer run must still be refused.
			err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := AuthorizeDesignRetry(ctx, tx, runhistory.RetryRequest{
					ItemID: "item-a", RunID: answerRun, By: "owner", Why: "retry",
				}, now.Add(2*time.Second), nil, nodeHoldFailed, "drain.workflow-released")
				return err
			})
			if err == nil || !strings.Contains(err.Error(), NoRetryCommand("the loop moves")) {
				t.Fatalf("retry of passed answer run = %v, want NoRetryCommand(the loop moves)", err)
			}

			// Naming the failed check run accepts the retry and re-raises the conflict.
			var retry *runhistory.Retry
			err = s.WriteTx(ctx, func(tx *store.Tx) error {
				var err error
				retry, err = AuthorizeDesignRetry(ctx, tx, runhistory.RetryRequest{
					ItemID: "item-a", RunID: checkRun, By: "owner", Why: "check failed on transient error",
				}, now.Add(3*time.Second), nil, nodeHoldFailed, "drain.workflow-released")
				return err
			})
			if err != nil {
				t.Fatalf("AuthorizeDesignRetry failed: %v", err)
			}
			if retry == nil || retry.SupersedesRunID != checkRun || retry.ReraisesConflict != "conflict-item-a" {
				t.Fatalf("retry = %+v, want SupersedesRunID=%s", retry, checkRun)
			}
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				conflicts, err := item.ReadConflicts(r)
				if err != nil {
					return err
				}
				c := conflicts["item-a"]
				if c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" {
					t.Fatalf("conflict after retry = %+v, want raised/design with empty DesignRunID", c)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			// A second retry of the same run is refused now that the hold is released.
			err = s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := AuthorizeDesignRetry(ctx, tx, runhistory.RetryRequest{
					ItemID: "item-a", RunID: checkRun, By: "owner", Why: "retry again",
				}, now.Add(4*time.Second), nil, nodeHoldFailed, "drain.workflow-released")
				return err
			})
			if err == nil || !strings.Contains(err.Error(), NoRetryCommand("the loop moves")) {
				t.Fatalf("second retry = %v, want NoRetryCommand(the loop moves)", err)
			}
		})
	}

	t.Run("unheld raised or awaiting conflict continues to refuse", func(t *testing.T) {
		for _, status := range []string{"awaiting", "raised"} {
			s, _, checkRun := seedStore(t, status, "run-item-a-a1-n2", "running")
			err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := AuthorizeDesignRetry(ctx, tx, runhistory.RetryRequest{
					ItemID: "item-a", RunID: checkRun, By: "owner", Why: "retry",
				}, now.Add(2*time.Second), nil, nodeHoldNone, "drain.workflow-released")
				return err
			})
			if err == nil || !strings.Contains(err.Error(), NoRetryCommand("the loop moves")) {
				t.Fatalf("%s unheld retry = %v, want NoRetryCommand(the loop moves)", status, err)
			}
		}
	})
}

// A blocked design answer ends unclassified as run-link-missing. An awaiting conflict names
// that run, so a later terminal run must not prevent retrying it and returning to design.
func TestAuthorizeDesignRetryAwaitingConflictRunLinkMissing(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	answerRun := "run-item-a-a1-n1"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RollingDDL); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, kind, title, state, body_ref, updated_at) VALUES('item-a', '', 'item-a', 'in-queue', 'briefs/item-a.md', ?)`, now.Unix()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, end_cause) VALUES(?, 'item-a', 'lane-1', 'pi', 'exited', ?, ?, 'normal-exit')`, answerRun, now.Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'answer', ?, 'blocked')`, answerRun); err != nil {
			return err
		}
		// The conflict's named design run is still authoritative even if another run has
		// since become the item's latest terminal run.
		laterRun := "run-item-a-a2-n1"
		later := now.Add(2 * time.Second)
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, end_cause) VALUES(?, 'item-a', 'lane-1', 'pi', 'exited', ?, ?, 'normal-exit')`, laterRun, later.Format(time.RFC3339), later.Format(time.RFC3339)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 2, 'answer', ?, 'passed')`, laterRun); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a0",
			BodyRef: "briefs/item-a.md", Text: "needs design clarification",
			Status: "awaiting", WaitingOn: "design", DesignRunID: answerRun, BlockedCriteria: []string{"c1"},
		}, now); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var retry *runhistory.Retry
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		retry, err = AuthorizeDesignRetry(ctx, tx, runhistory.RetryRequest{
			ItemID: "item-a", RunID: answerRun, By: "operator", Why: "blocked design run needs a fresh dispatch",
		}, now.Add(time.Second), nil, func(_ *store.Reader, _ string) (string, error) { return "", nil }, "drain.workflow-released")
		return err
	})
	if err != nil {
		t.Fatalf("run-link-missing design retry refused: %v", err)
	}
	if retry == nil || retry.SupersedesRunID != answerRun || retry.ReraisesConflict != "conflict-item-a" {
		t.Fatalf("retry = %+v, want supersede %s and reraises conflict", retry, answerRun)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		c := conflicts["item-a"]
		if c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" {
			t.Fatalf("conflict after retry = %+v, want raised/design with empty DesignRunID", c)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A blocked design answer also remains retryable after the conflict is raised and no longer
// carries its design run ID. In that state, only the item's latest terminal run is eligible.
func TestAuthorizeDesignRetryRaisedConflictRunLinkMissing(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	answerRun := "run-item-a-a1-n1"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RollingDDL); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, kind, title, state, body_ref, updated_at) VALUES('item-a', '', 'item-a', 'in-queue', 'briefs/item-a.md', ?)`, now.Unix()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='item-a'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, end_cause) VALUES(?, 'item-a', 'lane-1', 'pi', 'exited', ?, ?, 'normal-exit')`, answerRun, now.Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'answer', ?, 'blocked')`, answerRun); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a0",
			BodyRef: "briefs/item-a.md", Text: "needs design clarification",
			Status: "awaiting", WaitingOn: "design", DesignRunID: answerRun, BlockedCriteria: []string{"c1"},
		}, now); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a0",
			BodyRef: "briefs/item-a.md", Text: "needs design clarification",
			Status: "raised", WaitingOn: "design", BlockedCriteria: []string{"c1"},
		}, now.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}

	var retry *runhistory.Retry
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		retry, err = AuthorizeDesignRetry(ctx, tx, runhistory.RetryRequest{
			ItemID: "item-a", RunID: answerRun, By: "operator", Why: "blocked design run needs a fresh dispatch",
		}, now.Add(2*time.Second), nil, func(_ *store.Reader, _ string) (string, error) { return "", nil }, "drain.workflow-released")
		return err
	})
	if err != nil {
		t.Fatalf("run-link-missing design retry refused: %v", err)
	}
	if retry == nil || retry.SupersedesRunID != answerRun || retry.ReraisesConflict != "conflict-item-a" {
		t.Fatalf("retry = %+v, want supersede %s and reraises conflict", retry, answerRun)
	}
}

// A tooling settlement leaves the conflict awaiting on design, naming its design run, under an
// operator obstacle hold that names the same run as its mover. The retry clears that hold and raises
// the conflict for a fresh design dispatch; the raised state takes the same path.
func TestAuthorizeDesignRetryClearsOperatorObstacleHold(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	noHold := func(_ *store.Reader, _ string) (string, error) { return "", nil }

	seed := func(t *testing.T, status, designRunID string, hold *obstacles.Hold) *store.Store {
		t.Helper()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(storelog.RollingDDL); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO items(item_id, kind, title, state, body_ref, updated_at) VALUES('item-a', '', 'item-a', 'in-queue', 'briefs/item-a.md', ?)`, now.Unix()); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, end_cause) VALUES('run-item-a-a1-n1', 'item-a', 'lane-1', 'pi', 'exited', ?, ?, 'normal-exit')`, now.Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', 1, 'answer', 'run-item-a-a1-n1', 'passed')`); err != nil {
				return err
			}
			// The settlement's awaiting transition names the design run, so DesignRunsOf finds it.
			if err := item.RecordConflict(tx, item.Conflict{
				ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a0",
				BodyRef: "briefs/item-a.md", Text: "needs design clarification",
				Status: "awaiting", WaitingOn: "design", DesignRunID: "run-item-a-a1-n1",
				BlockedCriteria: []string{"c1"},
			}, now); err != nil {
				return err
			}
			if hold != nil {
				body, err := json.Marshal(hold)
				if err != nil {
					return err
				}
				id := "item-a"
				if _, err := tx.Append(event.Event{Kind: obstacles.HeldKind, ObjectType: "item", ObjectID: &id, Payload: body, At: now}); err != nil {
					return err
				}
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-item-a-a0",
				BodyRef: "briefs/item-a.md", Text: "needs design clarification",
				Status: status, WaitingOn: "design", DesignRunID: designRunID,
				BlockedCriteria: []string{"c1"},
			}, now.Add(time.Second))
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	operatorHold := func(runID, mover string) *obstacles.Hold {
		h := obstacles.NewHold("item-a", runID, "tooling", map[string]string{"COMMAND": "go test", "EVIDENCE": "hangs"}, nil, "", nil)
		h.Mover = mover
		return &h
	}
	retry := func(s *store.Store, runID string) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := AuthorizeDesignRetry(ctx, tx, runhistory.RetryRequest{
				ItemID: "item-a", RunID: runID, By: "operator", Why: "tooling repaired",
			}, now.Add(2*time.Second), nil, noHold, "drain.workflow-released")
			return err
		})
	}
	readState := func(t *testing.T, s *store.Store) (item.Conflict, map[string]obstacles.Hold) {
		t.Helper()
		var c item.Conflict
		var holds map[string]obstacles.Hold
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			conflicts, err := item.ReadConflicts(r)
			if err != nil {
				return err
			}
			c = conflicts["item-a"]
			holds, _, err = obstacles.ReadForItems(r, []string{"item-a"}, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return c, holds
	}

	for _, status := range []string{"awaiting", "raised"} {
		t.Run(status+" conflict with operator hold on the design run", func(t *testing.T) {
			designRunID := "run-item-a-a1-n1"
			if status == "raised" {
				designRunID = ""
			}
			s := seed(t, status, designRunID, operatorHold("run-item-a-a1-n1", "operator"))
			if err := retry(s, "run-item-a-a1-n1"); err != nil {
				t.Fatalf("design retry refused: %v", err)
			}
			c, holds := readState(t, s)
			if _, ok := holds["item-a"]; ok {
				t.Fatalf("operator obstacle hold survived the retry: %+v", holds["item-a"])
			}
			if c.Status != "raised" || c.WaitingOn != "design" || c.DesignRunID != "" {
				t.Fatalf("conflict after retry = %+v, want raised/design with empty DesignRunID", c)
			}
		})
	}

	t.Run("controls stay refused", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			status   string
			runID    string
			designID string
			hold     *obstacles.Hold
		}{
			{name: "ordinary awaiting wait, no hold", status: "awaiting", runID: "run-item-a-a1-n1", designID: "run-item-a-a1-n1"},
			{name: "hold names another run", status: "awaiting", runID: "run-item-a-a1-n1", designID: "run-item-a-a1-n1", hold: operatorHold("run-item-a-a1-n9", "operator")},
			{name: "non-operator mover", status: "awaiting", runID: "run-item-a-a1-n1", designID: "run-item-a-a1-n1", hold: operatorHold("run-item-a-a1-n1", "drain")},
			{name: "owner mover", status: "raised", runID: "run-item-a-a1-n1", designID: "", hold: operatorHold("run-item-a-a1-n1", "owner")},
			{name: "awaiting on a different design run", status: "awaiting", runID: "run-item-a-a1-n1", designID: "run-item-a-a1-n7", hold: operatorHold("run-item-a-a1-n1", "operator")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := seed(t, tc.status, tc.designID, tc.hold)
				if err := retry(s, tc.runID); err == nil || !strings.Contains(err.Error(), NoRetryCommand("the loop moves")) {
					t.Fatalf("retry = %v, want NoRetryCommand(the loop moves)", err)
				}
			})
		}
	})
}
