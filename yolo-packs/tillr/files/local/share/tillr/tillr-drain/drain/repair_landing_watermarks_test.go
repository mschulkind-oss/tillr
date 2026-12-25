package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

func TestLandedRepairWatermarksRequireAPassOnTheLandedTree(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	l.gatePolicy.LandingStrategy = "after-merge"
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(f.root, "changed"), "new tree\n")
	runGit(t, f.root, "add", "changed")
	runGit(t, f.root, "commit", "-qm", "test: change the tree")
	landed := runGit(t, f.root, "rev-parse", TrunkRef)
	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, head, result string
	}{
		{"missing evidence", landed, ""},
		{"dropped check", landed, "dropped"},
		{"different tree", base, "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := Candidate{ItemID: TrunkFixerID(base), RunID: "run-" + tc.name, BaseSHA: base, HeadSHA: tc.head}
			if tc.result != "" {
				path := filepath.Join(RunDir(f.root, candidate.RunID), fixerPhase1File)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := writeJSONAtomic(path, persistedFixerPhase1{
					RunID: candidate.RunID, BaseSHA: base, HeadSHA: tc.head,
					Checks: []map[string]string{{"check_id": "check-a", "result": tc.result}},
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := l.recordLandedRepairWatermarks(ctx, candidate, landed); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, heavy.CheckWatermarksFile)); !os.IsNotExist(err) {
				t.Fatalf("unproved repair wrote watermarks: stat err=%v", err)
			}
		})
	}
}
