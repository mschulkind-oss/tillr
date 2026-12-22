package drain

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A design answer run that names a complete OBSTACLE: tooling is a defective tool, not a
// missing actor. It must not be re-dispatched as an empty design run ("named no next
// actor"); the loop holds the item behind its tooling defect instead.
func TestADesignAnswerNamingToolingObstacleIsHeldNotRedispatched(t *testing.T) {
	f, l, d, base := designAnswerFixture(t)
	report := "The design check cannot run.\n" +
		"OBSTACLE: tooling\n" +
		"COMMAND: go test ./drain -run '^TestSlow$'\n" +
		"EVIDENCE: the test hangs\n" +
		"PATHS: tools/tillr-drain/drain/blocked.go\n" +
		"RESULT: blocked\n"
	c := settleDesignReport(t, f, l, d, base, report)
	if strings.Contains(c.Text, "named no next actor") {
		t.Fatalf("a tooling obstacle was misread as a missing actor:\n%s", c.Text)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		hold, ok := active["item-a"]
		if !ok || hold.ReasonCode() != ReasonObstacleTooling {
			t.Fatalf("item-a hold = %+v (ok=%v), want a %s hold", hold, ok, ReasonObstacleTooling)
		}
		return nil
	})
}

// A tooling settlement leaves the conflict awaiting on design, naming its design run, under an
// operator hold. The retry clears that hold, and the next planner pass dispatches the design seat.
func TestADesignAnswerToolingObstacleRetryRaisesNextDesignDispatch(t *testing.T) {
	f, l, d, base := designAnswerFixture(t)
	report := "The design check cannot run.\n" +
		"OBSTACLE: tooling\n" +
		"COMMAND: go test ./drain -run '^TestSlow$'\n" +
		"EVIDENCE: the test hangs\n" +
		"PATHS: tools/tillr-drain/drain/blocked.go\n" +
		"RESULT: blocked\n"
	// The dispatch pass records the design run's conflict as awaiting on that run (pass.go).
	dispatched, _ := conflictOf(t, f, "item-a")
	dispatched.Status, dispatched.DesignRunID = "awaiting", d.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, dispatched, l.cfg.Now())
	})
	c := settleDesignReport(t, f, l, d, base, report)
	if c.Status != "awaiting" || c.WaitingOn != "design" || c.DesignRunID != d.RunRequest.RunID {
		t.Fatalf("settled conflict = %+v, want awaiting on design naming run %s", c, d.RunRequest.RunID)
	}
	if _, err := retryDesignRun(t, f, l, d.RunRequest.RunID); err != nil {
		t.Fatalf("the design retry was refused: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		active, _, err := obstacles.Read(r)
		if err != nil {
			return err
		}
		if hold, ok := active["item-a"]; ok {
			t.Fatalf("the operator hold survived the retry: %+v", hold)
		}
		return nil
	})
	if next := decisionFor(t, l, "item-a").decision; next.Action != ActionDispatch || next.BlockConflict == nil {
		t.Fatalf("the next pass does not dispatch the design seat: %+v", next)
	}
}
