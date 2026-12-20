package drain

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// seedClaimHold blocks two items on the same tooling defect and gives "claimed" an
// unanswered claim-run as its latest finished run. refusals are seeded on that run, oldest
// first, as (step) values for drain.refusal events.
func seedClaimHold(t *testing.T, f refusalLoopFixture, l *Loop, refusals ...string) {
	t.Helper()
	ctx := context.Background()
	defect := DefectItemID("abcdef123456")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateResolvedElsewhere, defect); err != nil {
			return err
		}
		for _, id := range []string{"claimed", "released"} {
			if _, err := item.SetState(ctx, tx, id, StateBlocked, l.cfg.Now(), item.WaitingOn{
				Waiter: "item:" + defect, Reason: RefusalToolingDefect + ": fixture",
			}); err != nil {
				return err
			}
		}
		if err := applyTerminal(tx, run.Record{RunID: "claim-run-fixture", ItemID: "claimed", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Add(time.Minute).Format(time.RFC3339), FinishedAt: l.cfg.Now().Add(time.Minute).Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}); err != nil {
			return err
		}
		for i, step := range refusals {
			if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, 'drain.refusal', 'run', 'claim-run-fixture', json_object('step', ?))`, i+1, step); err != nil {
				return err
			}
		}
		return nil
	})
}

// A blocked item whose latest finished run is an unanswered claim-* run is held on its own:
// trunk-proof evaluation neither fails on it nor releases it, in startup or non-startup mode,
// while another item blocked on the same defect still releases.
func TestUnansweredClaimRunHoldsItsBlockedItemWithoutFailingTrunkProof(t *testing.T) {
	cases := []struct {
		name     string
		refusals []string
	}{
		{name: "no refusal"},
		{name: "older tooling-defect then newer gate refusal", refusals: []string{RefusalToolingDefect, RefusalGate}},
	}
	for _, tc := range cases {
		for _, startup := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s-startup-%v", tc.name, startup), func(t *testing.T) {
				f, l := passFixture(t, "claimed", "released", DefectItemID("abcdef123456"))
				seedClaimHold(t, f, l, tc.refusals...)
				result := &LoopResult{}
				if err := l.runTrunkProofStep(context.Background(), result, startup); err != nil {
					t.Fatalf("startup=%v: trunk proof failed on an unanswered claim run: %v", startup, err)
				}
				if got := fixerState(t, f, "claimed"); got != StateBlocked {
					t.Fatalf("startup=%v: claimed item state = %s, want it held %s", startup, got, StateBlocked)
				}
				if got := fixerState(t, f, "released"); got != StateInQueue {
					t.Fatalf("startup=%v: unrelated blocked item state = %s, want %s", startup, got, StateInQueue)
				}
			})
		}
	}
}

// An older tooling-defect refusal does not acquit a claim run that a newer refusal of another
// kind follows: the hold must agree with tillr-item's latest-refusal guard, so no move is attempted.
func TestUnansweredClaimRunLatestRefusalDecidesHold(t *testing.T) {
	f, l := passFixture(t, "claimed", "released", DefectItemID("abcdef123456"))
	seedClaimHold(t, f, l, RefusalToolingDefect, RefusalGate)
	if err := l.releaseTrunkAcquittals(context.Background()); err != nil {
		t.Fatalf("trunk release failed on a claim run with an older acquittal: %v", err)
	}
	if got := fixerState(t, f, "claimed"); got != StateBlocked {
		t.Fatalf("claimed item state = %s, want it held %s", got, StateBlocked)
	}
}

// A claim run that appears between the read phase and the write transaction holds a blocked
// item the read had found releasable: the write's recheck skips it, so the release move that
// tillr-item would refuse is never attempted and the pass neither fails nor releases it.
func TestClaimRunAppearingAfterReadHoldsReleasableItem(t *testing.T) {
	f, l := passFixture(t, "claimed", "released", DefectItemID("abcdef123456"))
	defect := DefectItemID("abcdef123456")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, StateResolvedElsewhere, defect); err != nil {
			return err
		}
		_, err := item.SetState(context.Background(), tx, "released", StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "item:" + defect, Reason: RefusalToolingDefect + ": fixture",
		})
		return err
	})
	releaseTrunkBeforeWrite = func() {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return applyTerminal(tx, run.Record{RunID: "claim-run-late", ItemID: "released", LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Add(time.Minute).Format(time.RFC3339), FinishedAt: l.cfg.Now().Add(time.Minute).Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}})
		})
	}
	t.Cleanup(func() { releaseTrunkBeforeWrite = nil })

	if err := l.releaseTrunkAcquittals(context.Background()); err != nil {
		t.Fatalf("trunk release failed on a claim run that appeared after the read: %v", err)
	}
	if got := fixerState(t, f, "released"); got != StateBlocked {
		t.Fatalf("released item state = %s, want it held %s", got, StateBlocked)
	}
}
