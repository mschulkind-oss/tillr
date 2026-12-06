package desk

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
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
