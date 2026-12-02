package drain_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRetryFaceReplacesAnAuthorizationAfterGateFailure(t *testing.T) {
	t.Parallel()
	const (
		itemID    = "item_042"
		runID     = "run-item_042-20261109T000000Z"
		ackTime   = "2026-11-09T00:06:00Z"
		ackBy     = "second operator"
		ackReason = "read the failing verdict"
	)
	storePath := fixture(t,
		itemRecord(itemID, "in-queue"),
		runRecord(runID, itemID, "lane-9", "fixture", run.StateExited, exitCode(0), ""),
	)
	if code, output := authorizeRetry(t, storePath, itemID, runID,
		"first operator", "the run needs another attempt", "2026-11-09T00:04:00Z"); code != 0 {
		t.Fatalf("retry before the verdict exited %d: %s", code, output)
	}
	original := retryRows(t, storePath)[0]
	seedGateVerdict(t, storePath, runID)
	tickPath := tick(t, "2026-11-09T00:08:00Z", []string{"lane-1"}, 1, policy(t, "/bin/true"))
	if got := plan(t, storePath, tickPath)[0].Payload; got.Action != drain.ActionHold || got.Reason != drain.ReasonRetryJudged {
		t.Fatalf("before acknowledgment: got %q / %q, want hold / %s", got.Action, got.Reason, drain.ReasonRetryJudged)
	}

	if code, output := authorizeRetryWith(t, storePath, itemID, runID,
		ackBy, ackReason, ackTime, drain.RetryAckGateFailed); code != 0 {
		t.Fatalf("acknowledged retry after the verdict exited %d: %s", code, output)
	}
	// Planning reopens the store: the replacement must not depend on process state.
	got := plan(t, storePath, tickPath)[0].Payload
	if got.Action != drain.ActionRetry || got.RetryID != original.RetryID || got.SupersedesRunID != runID || got.RunRequest == nil {
		t.Fatalf("after acknowledgment: got %+v, want a retry of %q", got, runID)
	}

	if code, output := authorizeRetryWith(t, storePath, itemID, runID,
		"third operator", "a duplicate claim", "2026-11-09T00:07:00Z", drain.RetryAckGateFailed); code != 2 || !strings.Contains(string(output), "already authorized") {
		t.Fatalf("duplicate acknowledged retry exited %d: %s", code, output)
	}
	if rows := retryRows(t, storePath); len(rows) != 1 || rows[0].RetryID != original.RetryID ||
		rows[0].RequestedBy != ackBy || rows[0].Reason != ackReason || rows[0].RequestedAt.Format(time.RFC3339) != ackTime {
		t.Fatalf("stored retries = %+v, want only the acknowledged replacement", rows)
	}
}

func TestRetryAfterCouldNotJudgeVerdictNeedsNoGateFailedAck(t *testing.T) {
	t.Parallel()
	const (
		itemID = "item_043"
		runID  = "run-item_043-20261127T175000Z"
	)
	storePath := fixture(t,
		itemRecord(itemID, "in-queue"),
		runRecord(runID, itemID, "lane-9", "fixture", run.StateExited, exitCode(0), ""),
	)
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("opening %s failed: %v", storePath, err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		id := runID
		_, err := tx.Append(event.Event{
			Kind:       drain.GateVerdictKind,
			ObjectType: "run",
			ObjectID:   &id,
			Payload:    json.RawMessage(`{"result":"error","exit_code":4}`),
			At:         time.Date(2026, 11, 27, 17, 50, 0, 0, time.UTC),
		})
		return err
	}); err != nil {
		s.Close()
		t.Fatalf("appending could-not-judge verdict failed: %v", err)
	}

	wantCmd := "tillr drain retry --item " + itemID + " --run " + runID + " --by <who> --why <reason>"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := drain.AuthorizeRetry(ctx, tx, drain.RetryRequest{
			StorePath:   storePath,
			ItemID:      itemID,
			RunID:       runID,
			By:          "operator",
			Why:         "gate could not judge",
			Acknowledge: drain.RetryAckGateFailed,
			At:          time.Date(2026, 11, 27, 17, 51, 0, 0, time.UTC),
		})
		if err == nil {
			t.Fatalf("AuthorizeRetry with --acknowledge gate-failed on could-not-judge verdict unexpectedly succeeded")
		}
		if !strings.Contains(err.Error(), "The accepted command: "+wantCmd) || strings.Contains(err.Error(), wantCmd+" --acknowledge") {
			t.Fatalf("refusal = %q, want accepted command %q without --acknowledge", err.Error(), wantCmd)
		}
		return nil
	}); err != nil {
		s.Close()
		t.Fatalf("write tx failed: %v", err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := drain.AuthorizeRetry(ctx, tx, drain.RetryRequest{
			StorePath: storePath,
			ItemID:    itemID,
			RunID:     runID,
			By:        "operator",
			Why:       "gate could not judge",
			At:        time.Date(2026, 11, 27, 17, 52, 0, 0, time.UTC),
		})
		return err
	}); err != nil {
		s.Close()
		t.Fatalf("AuthorizeRetry with no acknowledgment failed: %v", err)
	}
	s.Close()

	tickPath := tick(t, "2026-11-27T17:53:00Z", []string{"lane-1"}, 1, policy(t, "/bin/true"))
	got := plan(t, storePath, tickPath)[0].Payload
	if got.Action != drain.ActionRetry || got.SupersedesRunID != runID || got.RunRequest == nil {
		t.Fatalf("after bare retry: got %+v, want ActionRetry superseding %q", got, runID)
	}
}
