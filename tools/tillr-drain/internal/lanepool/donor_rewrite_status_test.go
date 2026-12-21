package lanepool

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestDonorRewriteLandedOnlyCountsAmendedCalls pins the status filter of donorRewriteLanded:
// only an answered rewrite call (status 'amended') with a landed design commit on trunk
// that the donor base lacks makes the donor stale.
func TestDonorRewriteLandedOnlyCountsAmendedCalls(t *testing.T) {
	t.Parallel()
	root := donorFixtureRepo(t)
	base := donorCommit(t, root, "other.txt", "x\n", "base")
	trunk := donorCommit(t, root, "design.md", "design\n", "design answer landed on trunk")

	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES ('land-rw', ?, 'run-rw', 'v-rw', 'landed', ?, ?, ?, ?, 1)`, donorItemID, base, trunk, base, trunk)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seed := func(status string) {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`DELETE FROM request_rewrite_calls`)
			if err != nil {
				return err
			}
			_, err = tx.Exec(`INSERT INTO request_rewrite_calls (call_id, item_id, caller, flaws_json, evidence, status, design_run_id, created_at) VALUES ('call-1', ?, 'build', '[]', 'e', ?, 'run-rw', '1')`, donorItemID, status)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool, label string) {
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			got, err := donorRewriteLanded(ctx, r, root, base, trunk, donorItemID)
			if err != nil || got != want {
				t.Errorf("%s: got (%v, %v), want (%v, nil)", label, got, err, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	seed("pending")
	check(false, "unanswered rewrite call")
	seed("no-change")
	check(false, "no-change rewrite call")
	seed("amended")
	check(true, "amended rewrite call")
}
