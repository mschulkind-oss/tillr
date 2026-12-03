package drain

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDrainDependentFlaggedOrHeldWhileLiveProofOwedAndReleasedWhenRecorded(t *testing.T) {
	f, l := passFixture(t, "live-a", "hold-dep", "flag-dep", "unrelated")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "live-a landed")
	landed := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, landed)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET state='landed' WHERE item_id='live-a';
			INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class, live_check)
				VALUES ('live-a', 'live-run', 'live proof', 'open', 'live-run', 'product-live-smoke');
			INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
				('hold-dep', 'live-a', 'blocked_by'),
				('flag-dep', 'live-a', 'after');
			INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle'), ('lane-2', 'idle'), ('lane-3', 'idle');
			INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			VALUES ('land-a', 'live-a', 'run-a', 'verdict-a', 'landed', ?, ?, ?, ?, 1);
		`, base, landed, base, landed)
		return err
	})

	decisions := func() map[string]Decision {
		t.Helper()
		s := openFixture(t, f.storePath)
		defer s.Close()
		out := map[string]Decision{}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			envs, err := Plan(r, Pass{}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			for _, env := range envs {
				var d Decision
				if err := json.Unmarshal(env.Payload, &d); err != nil {
					return err
				}
				out[d.ItemID] = d
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	got := decisions()
	if d := got["hold-dep"]; d.Action != ActionHold || d.Reason != ReasonLiveProofOwed {
		t.Fatalf("hold-dep = %+v, want hold %s", d, ReasonLiveProofOwed)
	}
	for _, id := range []string{"flag-dep", "unrelated"} {
		if d := got[id]; d.Action != ActionDispatch {
			t.Fatalf("%s = %+v, want dispatch while the proof is owed", id, d)
		}
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return storelog.AppendLiveRun(tx, storelog.LiveRunPayload{
			LiveRunID: "live-1", CheckID: "product-live-smoke", Environment: "staging",
			Result: "pass", EvaluatedCommit: landed, ItemID: "live-a", CoveredItems: []string{"live-a"},
		}, time.Now())
	})
	got = decisions()
	for _, id := range []string{"hold-dep", "flag-dep", "unrelated"} {
		if d := got[id]; d.Action != ActionDispatch {
			t.Fatalf("%s = %+v, want dispatch once the proof is recorded", id, d)
		}
	}
}
