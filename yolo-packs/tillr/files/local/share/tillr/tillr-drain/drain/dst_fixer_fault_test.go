package drain

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	plannerpkg "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDSTFileSingleScopedFixerFaultHeldOnOlderRedTip(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	checks := []string{"go-affected"}
	gate := GateOutcome{SuspectPaths: []string{"base.txt"}}
	oldTip := runGit(t, f.root, "rev-parse", TrunkRef)
	oldID, err := l.fileSingleScopedFixer(ctx, TrunkFixerID(oldTip), "", oldTip, checks, checks, gate, "", "")
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return l.holdItemFaultTx(tx, Candidate{ItemID: oldID}, ReasonStaleBase, "restage base did not advance")
	})
	if got := fixerState(t, f, oldID); got != StateInQueue {
		t.Fatalf("fault-held fixer state = %q, want %q", got, StateInQueue)
	}

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "new red tip")
	newTip := runGit(t, f.root, "rev-parse", TrunkRef)
	restarted, err := NewLoop(l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	newID, err := restarted.fileSingleScopedFixer(ctx, TrunkFixerID(newTip), "", newTip, checks, checks, gate, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if newID != TrunkFixerID(newTip) || newID == oldID {
		t.Fatalf("new red tip got fixer %q, want new %q instead of %q", newID, TrunkFixerID(newTip), oldID)
	}

	// Leave one lane unused after the new fixer is dispatched: the old fixer
	// must still explain its wait and must not disappear from the planner output.
	lanes := []string{"lane-1", "lane-2"}
	checkedOldFixer := false
	var envelopes []record.Envelope
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		envelopes, err = plannerpkg.Plan(r, plannerpkg.Pass{
			Now: restarted.cfg.Now().Format(time.RFC3339Nano), AvailableLanes: &lanes,
			CheckQueuedPlan: func(queued []string, decisions []record.Envelope) error {
				checkedOldFixer = slices.Contains(queued, oldID)
				return invariants.CheckQueuedPlan(queued, decisions)
			},
		}, restarted.cfg.Policy, nil)
		return err
	})
	if !checkedOldFixer {
		t.Fatal("fault-held queued fixer was not checked with a lane still free")
	}
	byID := map[string]Decision{}
	for _, env := range envelopes {
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatal(err)
		}
		byID[d.ItemID] = d
	}
	if d := byID[oldID]; d.Action != ActionHold || d.Reason != ReasonStaleBase {
		t.Fatalf("older fixer planned as %q / %q, want stale-base hold", d.Action, d.Reason)
	}
	if d := byID[newID]; d.Action != ActionDispatch {
		t.Fatalf("new fixer planned as %q / %q, want dispatch", d.Action, d.Reason)
	}
}
