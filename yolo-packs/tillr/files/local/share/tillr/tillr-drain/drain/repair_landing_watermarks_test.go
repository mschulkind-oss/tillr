package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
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

func TestLandedRepairWatermarksRetireNamedSelectorOnlyWithSameTreePass(t *testing.T) {
	ctx := context.Background()
	const selector = "go-test:tools/tillr-drain:./drain:TestWatermarkFix"
	for _, tc := range []struct {
		name       string
		pass       string
		proofHead  string
		wantStatus string
	}{
		{name: "same-tree selector pass", pass: selector, wantStatus: "green"},
		{name: "wrong-tree selector pass", pass: selector, proofHead: "base", wantStatus: "red"},
		{name: "hinted skip", pass: "check-a", wantStatus: "red"},
		{name: "unrelated pass", pass: "check-a", wantStatus: "red"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t)
			l.gatePolicy.LandingStrategy = "after-merge"
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			writeForkFile(t, filepath.Join(f.root, "changed"), "repair\n")
			runGit(t, f.root, "add", "changed")
			runGit(t, f.root, "commit", "-qm", "fix: named selector")
			landed := runGit(t, f.root, "rev-parse", TrunkRef)
			dir, err := heavyDirectory(ctx, f.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			seed := heavy.CheckWatermarks{
				Version: heavy.CheckWatermarksVersion,
				Checks: map[string]heavy.CheckWatermark{
					selector: {CheckID: selector, Status: "red", RedSinceCommit: base, LastJudgedCommit: base},
				},
			}
			if err := heavyrun.PublishHeavyJSON(dir, heavy.CheckWatermarksFile, seed); err != nil {
				t.Fatal(err)
			}

			head := landed
			if tc.proofHead == "base" {
				head = base
			}
			checks := []map[string]string{{"check_id": tc.pass, "result": "pass"}}
			if tc.name == "hinted skip" {
				checks = []map[string]string{{"check_id": selector, "result": "skipped"}, {"check_id": "check-a", "result": "pass"}}
			}
			candidate := Candidate{ItemID: TrunkFixerID(base), RunID: "run-" + strings.ReplaceAll(tc.name, " ", "-"), BaseSHA: base, HeadSHA: head}
			path := filepath.Join(RunDir(f.root, candidate.RunID), fixerPhase1File)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := writeJSONAtomic(path, persistedFixerPhase1{RunID: candidate.RunID, BaseSHA: base, HeadSHA: head, Checks: checks}); err != nil {
				t.Fatal(err)
			}
			if err := l.recordLandedRepairWatermarks(ctx, candidate, landed); err != nil {
				t.Fatal(err)
			}
			got, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			wm := got.Checks[selector]
			if wm.Status != tc.wantStatus {
				t.Fatalf("selector watermark status = %q, want %q; watermark=%+v", wm.Status, tc.wantStatus, wm)
			}
			if tc.wantStatus == "green" && (wm.GreenCommit != landed || wm.LastJudgedCommit != landed) {
				t.Fatalf("selector passing evidence = green commit %q, last judged %q; want landed commit %q", wm.GreenCommit, wm.LastJudgedCommit, landed)
			}
		})
	}
}
