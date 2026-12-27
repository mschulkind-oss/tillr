package drain

import (
	"context"
	"strings"
	"testing"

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
