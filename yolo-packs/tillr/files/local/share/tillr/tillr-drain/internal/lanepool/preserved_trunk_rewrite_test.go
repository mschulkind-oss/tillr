package lanepool

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/rewritehistory"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/store"
)

// TestTrunkRewritePreservedRefRoundTripsThroughPreserveWorkFromBase writes the preserved ref
// RewriteHistory writes for a lane whose trunk was rewritten, then runs the preservation path
// that reads it back. The ref must parse as preserved.PreservedWork, so PreserveWorkFromBase
// returns nil instead of preserve-failed "invalid character".
func TestTrunkRewritePreservedRefRoundTripsThroughPreserveWorkFromBase(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// rewrite is the rewritten trunk's change on top of the lane's base.
		rewrite func(t *testing.T, root string)
	}{
		{name: "clean-replay", rewrite: func(t *testing.T, root string) {
			writeTestFile(t, filepath.Join(root, "other.txt"), "scrub\n")
			runGitTest(t, root, "add", "other.txt")
			runGitTest(t, root, "commit", "-qm", "base2")
		}},
		{name: "conflict-fallback", rewrite: func(t *testing.T, root string) {
			writeTestFile(t, filepath.Join(root, "base.txt"), "other\n")
			runGitTest(t, root, "add", "base.txt")
			runGitTest(t, root, "commit", "-qm", "base2")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			root, laneRoot, storePath := initGuardRepo(t)
			h := guardHost(root, laneRoot, storePath)
			const runID = "run-rewrite"
			s, err := store.Open(ctx, storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('item-a','Item A','in-queue',1)`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES('dec-1','item-a','lane-1','` + runID + `','dispatch','ready',1)`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			s.Close()
			writeTestFile(t, filepath.Join(laneRoot, "lane-1", FenceFile), "")

			baseOld := runGitTest(t, root, "rev-parse", "HEAD")
			wt := filepath.Join(laneRoot, "lane-1", "worktree")
			writeTestFile(t, filepath.Join(wt, "base.txt"), "edited\n")
			tc.rewrite(t, root)
			baseNew := runGitTest(t, root, "rev-parse", "HEAD")

			commit, _, err := rewritehistory.Repo{Dir: root}.SnapshotWorktreeOnto(ctx, wt, baseOld, baseNew, runID, "item-a", "lane-1")
			if err != nil || commit == "" {
				t.Fatalf("SnapshotWorktreeOnto = %q, %v", commit, err)
			}
			ref := PreservedPrefix + runID
			runGitTest(t, root, "update-ref", ref, commit)

			if err := h.PreserveWorkFromBase(ctx, "lane-1", runID, baseOld, "trunk rewrite"); err != nil {
				t.Fatalf("PreserveWorkFromBase = %v, want nil (no preserve-failed)", err)
			}
			body := runGitTest(t, root, "show", "-s", "--format=%B", ref)
			var p preserved.PreservedWork
			if err := json.Unmarshal([]byte(body), &p); err != nil {
				t.Fatalf("preserved body is not JSON: %v\n%s", err, body)
			}
			if p.RunID != runID || p.Ref != ref || p.ItemID != "item-a" || p.LaneID != "lane-1" {
				t.Errorf("identity fields = %+v", p)
			}
			if len(p.Files) == 0 {
				t.Errorf("files = %+v, want the lane's change recorded", p.Files)
			}
		})
	}
}
