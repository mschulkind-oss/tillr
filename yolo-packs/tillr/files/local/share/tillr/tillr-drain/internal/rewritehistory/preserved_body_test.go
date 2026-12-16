package rewritehistory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/preserved"
)

// TestPreservedRefCarriedAcrossTrunkRewriteRoundTrips writes a trunk-rewrite preserved ref
// the way RewriteHistory does and reads it back the way lanepool.PreserveWorkFromBase does
// (git show -s --format=%B, then json.Unmarshal into preserved.PreservedWork). A plain-text
// body here is what produced preserve-failed "invalid character 'p'".
func TestPreservedRefCarriedAcrossTrunkRewriteRoundTrips(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		wantParent string // "base" or "head"
	}{
		{name: "clean-replay", wantParent: "base"},
		{name: "conflict-fallback", wantParent: "head"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := newRepo(t)
			baseOld := commitFile(t, root, "a.txt", "one\n", "base")
			// the lane worktree is distinct from the main repository.
			wt := filepath.Join(t.TempDir(), "lane")
			gitIn(t, root, "worktree", "add", "-q", "--detach", wt, baseOld)
			if err := os.WriteFile(filepath.Join(wt, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, root, "checkout", "-q", "-b", "rewritten", baseOld)
			// clean-replay: the rewritten trunk adds an unrelated file; conflict-fallback:
			// it rewrites the line the lane changed.
			baseNew := commitFile(t, root, "c.txt", "scrub\n", "base2")
			if tc.name == "conflict-fallback" {
				baseNew = commitFile(t, root, "a.txt", "other\n", "base2")
			}

			r := Repo{Dir: root}
			ctx := context.Background()
			commit, _, err := r.SnapshotWorktreeOnto(ctx, wt, baseOld, baseNew, "run-x", "item-x", "lane-x")
			if err != nil || commit == "" {
				t.Fatalf("snapshot: %q %v", commit, err)
			}
			wantParent := baseNew
			if tc.wantParent == "head" {
				wantParent = baseOld
			}
			if p := gitIn(t, root, "rev-parse", commit+"^"); p != wantParent {
				t.Errorf("parent = %s, want %s", p, wantParent)
			}

			ref := preserved.Prefix + "run-x"
			gitIn(t, root, "update-ref", ref, commit)
			body := gitIn(t, root, "show", "-s", "--format=%B", ref)
			var p preserved.PreservedWork
			if err := json.Unmarshal([]byte(body), &p); err != nil {
				t.Fatalf("preserved body is not JSON: %v\n%s", err, body)
			}
			if p.RunID != "run-x" || p.ItemID != "item-x" || p.LaneID != "lane-x" || p.Ref != ref {
				t.Errorf("identity fields: %+v", p)
			}
			if p.Repository != root {
				t.Errorf("repository = %q, want main repo %q", p.Repository, root)
			}
			if p.Files == nil || len(p.Files) != 1 || p.Files[0].Path != "a.txt" || p.Files[0].Added != "1" || p.Files[0].Deleted != "0" {
				t.Errorf("files = %+v", p.Files)
			}
			if p.Summary == "" || p.Reason == "" {
				t.Errorf("summary/reason empty: %+v", p)
			}
		})
	}
}
