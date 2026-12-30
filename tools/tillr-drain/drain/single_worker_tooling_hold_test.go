package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// settleStatedObjection settles a single-worker run whose stated ending is an objection,
// mirroring settleReport but with the objection recorded on the run.
func settleStatedObjection(t *testing.T, f refusalLoopFixture, l *Loop, work *pendingWork, ending run.StatedEnding, report string) {
	t.Helper()
	d := work.Decision
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}, StatedEnding: &ending}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	outcome := l.settle(context.Background(), d, rec, report, work.BaseSHA, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	if outcome.err != nil {
		t.Fatalf("settle: %+v: %v", outcome, outcome.err)
	}
}

func activeObstacleHold(t *testing.T, f refusalLoopFixture, itemID string) (obstacles.Hold, bool) {
	t.Helper()
	var hold obstacles.Hold
	var ok bool
	fixtureRead(t, f, func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		hold, ok = active[itemID]
		return nil
	})
	return hold, ok
}

func countToolingHoldDefects(t *testing.T, f refusalLoopFixture) int {
	t.Helper()
	var defects int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects)
	})
	return defects
}

// A minimal tooling objection from a footer-sourced single-worker run holds the item as
// obstacle-tooling on the first occurrence, with no defect item and no worker re-dispatch.
func TestSingleWorkerToolingObjectionHoldsFooterMinimal(t *testing.T) {
	steps := &obstacleSteps{}
	f, l, work := obstacleFixture(t, steps, "item-a")
	settleStatedObjection(t, f, l, work, run.StatedEnding{Cause: "objection", NextActor: "tooling", Evidence: "pip index unreachable", Source: "footer"}, "OBSTACLE: tooling\nEVIDENCE: pip index unreachable\n")
	hold, ok := activeObstacleHold(t, f, "item-a")
	if !ok || hold.ReasonCode() != ReasonObstacleTooling {
		t.Fatalf("active hold = %+v (ok=%v), want %s", hold, ok, ReasonObstacleTooling)
	}
	if n := countToolingHoldDefects(t, f); n != 0 {
		t.Fatalf("defects=%d, want 0", n)
	}
	if !strings.Contains(hold.WhyText(), "pip index unreachable") {
		t.Fatalf("hold why = %q, want the objection evidence", hold.WhyText())
	}
}

// A tool-sourced tooling objection takes the same hold path.
func TestSingleWorkerToolingObjectionHoldsToolSourced(t *testing.T) {
	steps := &obstacleSteps{}
	f, l, work := obstacleFixture(t, steps, "item-a")
	settleStatedObjection(t, f, l, work, run.StatedEnding{Cause: "objection", NextActor: "tooling", Evidence: "gate binary missing", Source: "tool"}, "")
	hold, ok := activeObstacleHold(t, f, "item-a")
	if !ok || hold.ReasonCode() != ReasonObstacleTooling {
		t.Fatalf("active hold = %+v (ok=%v), want %s", hold, ok, ReasonObstacleTooling)
	}
}

// A non-tooling objection on the same run shape must not take the tooling hold.
func TestSingleWorkerDesignObjectionIsNotToolingHold(t *testing.T) {
	steps := &obstacleSteps{}
	f, l, work := obstacleFixture(t, steps, "item-a")
	settleStatedObjection(t, f, l, work, run.StatedEnding{Cause: "objection", NextActor: "design", Evidence: "spec is ambiguous", Source: "footer"}, "OBSTACLE: design\nEVIDENCE: spec is ambiguous\n")
	if hold, ok := activeObstacleHold(t, f, "item-a"); ok && hold.ReasonCode() == ReasonObstacleTooling {
		t.Fatalf("design objection took tooling hold %+v", hold)
	}
}

// Clearing the obstacle-tooling hold releases the item; the hold is no longer active.
func TestSingleWorkerToolingObjectionUnblockClearsHold(t *testing.T) {
	steps := &obstacleSteps{}
	f, l, work := obstacleFixture(t, steps, "item-a")
	settleStatedObjection(t, f, l, work, run.StatedEnding{Cause: "objection", NextActor: "tooling", Evidence: "pip index unreachable", Source: "footer"}, "OBSTACLE: tooling\nEVIDENCE: pip index unreachable\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		id := "item-a"
		_, err := tx.Append(event.Event{Kind: obstacles.ClearedKind, ObjectType: "item", ObjectID: &id, Payload: []byte(`{"item_id":"item-a","reason":"operator"}`), At: l.cfg.Now()})
		return err
	})
	if _, ok := activeObstacleHold(t, f, "item-a"); ok {
		t.Fatal("tooling hold still active after clear")
	}
}

func TestPreSettlementRetryDispatchesAfterToolingHold(t *testing.T) {
	ctx := context.Background()
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	d := work.Decision
	runID := d.RunRequest.RunID
	at := l.cfg.Now()
	stamp := at.Format(time.RFC3339)
	ending := run.StatedEnding{Cause: "objection", NextActor: "tooling", Evidence: "gate binary missing", Source: "tool"}
	rec := run.Record{RunID: runID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}, StatedEnding: &ending}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

	// Older stores can carry both the authorization row and an item-scoped retry
	// marker. The marker resets attempt history without changing the latest finished run.
	id := seedActiveRetryWithoutClearingFault(t, f, d.ItemID, runID, at)
	var authorizedSeq int64
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.QueryRow(`INSERT INTO events(ts,kind,object_type,object_id,payload)
			VALUES(?,?,'item',?,?) RETURNING seq`, at.UnixMilli(), RetryKind, d.ItemID,
			`{"supersedes_run_id":"`+runID+`"}`).Scan(&authorizedSeq)
	})
	outcome := l.settle(ctx, d, rec, "", work.BaseSHA, "tick", at, &LoopResult{}, &PassTiming{}, nil, false)
	if outcome.err != nil {
		t.Fatal(outcome.err)
	}
	if hold, ok := activeObstacleHold(t, f, d.ItemID); !ok || hold.ReasonCode() != ReasonObstacleTooling || hold.RunID != runID || hold.Seq <= authorizedSeq {
		t.Fatalf("want a tooling hold for %s after authorization seq %d, got %+v", runID, authorizedSeq, hold)
	}
	got := planFor(t, l, d.ItemID)
	if got.Action != ActionRetry || got.RetryID != id || got.SupersedesRunID != runID {
		t.Fatalf("plan action=%q reason=%q retry=%q supersedes=%q, want the existing authorization dispatched", got.Action, got.Reason, got.RetryID, got.SupersedesRunID)
	}
}

func TestAuthorizeRetryRefusesRunAwaitingExaminationSettlement(t *testing.T) {
	ctx := context.Background()
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	d := work.Decision
	runID := d.RunRequest.RunID
	at := l.cfg.Now()
	stamp := at.Format(time.RFC3339)
	owner := deadOwner(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, run.Record{RunID: runID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}); err != nil {
			return err
		}
		return appendEffect(tx, examinationClaimedKind, runID, owner, at)
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{StorePath: f.storePath, ItemID: d.ItemID, RunID: runID, By: "operator", Why: "retry failed tooling", At: at})
		if err == nil || !strings.Contains(err.Error(), "wait for its examination to settle") {
			t.Fatalf("AuthorizeRetry error = %v, want examination settlement refusal", err)
		}
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM retries WHERE item_id = ?)`, d.ItemID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			t.Fatal("refused retry wrote an authorization")
		}
		return nil
	})
}
