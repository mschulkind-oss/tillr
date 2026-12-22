package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A pending design continuation recorded on a pooled lane (lane-0) must not fail when the
// item now dispatches on its own per-item lane: it falls back to a fresh design session.
func TestDesignContinuationFromLegacyPooledLaneStartsFreshSession(t *testing.T) {
	f, l := designConflictFixture(t)
	origin := endDesignRun(t, f, l, RefusalGate)
	settleDesign(t, l)
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.DesignRunID != origin {
		t.Fatalf("fixture: conflict %+v does not name design run %s", c, origin)
	}
	work := &pendingWork{Decision: Decision{ItemID: "item-a", LaneID: "lane-0", RunRequest: &run.Request{RunID: origin, Backend: "fixture"}}}
	d := Decision{ItemID: "item-a", LaneID: "item-a", BlockConflict: &c, RunRequest: &run.Request{RunID: "run-item-a-design-2", Backend: "fixture"}}
	base := ""
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return l.prepareDesignContinuation(context.Background(), tx.Reader(), &d, work, &base)
	})
	if d.DesignerSessionID != "" || d.RunRequest.SessionTurn || d.BlockConflict == nil {
		t.Fatalf("legacy lane continued a session: %+v", d)
	}
	if !strings.Contains(d.BlockConflict.Text, "is on another lane") || !strings.Contains(d.BlockConflict.Text, "fresh design session") {
		t.Fatalf("fresh-session note missing: %q", d.BlockConflict.Text)
	}
}
