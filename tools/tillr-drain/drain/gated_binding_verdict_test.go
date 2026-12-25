package drain

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// writeGateVerdictBoundTo writes a gate.verdict.json in runDir that binds base and tree and
// fails the check lint, the way the gate writes it.
func writeGateVerdictBoundTo(t *testing.T, runDir, base, tree string) {
	t.Helper()
	body := fmt.Sprintf(`{"record_version":1,"kind":"gate.verdict","id":"v-bound","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-28T00:00:00Z","payload":{"base_sha":%q,"tree_sha":%q,"result":"fail","checks":[{"check_id":"lint","result":"fail","duration_ms":1,"log_ref":""}]}}`, base, tree)
	if err := os.WriteFile(filepath.Join(runDir, GateVerdictRecord), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A candidate moved onto a newer trunk tip after its gate failed reads the verdict bound to
// the pair that gate judged. A verdict bound to the moved pair, or to only one half of it
// against the other half of the gated pair, is foreign and ignored.
func TestGateFailingChecksForCandidateBindsMovedCandidateToGatedPair(t *testing.T) {
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	writeForkFile(t, filepath.Join(root, "a.txt"), "base\n")
	runGit(t, root, "add", "a.txt")
	runGit(t, root, "commit", "-qm", "base")
	gatedBase := runGit(t, root, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(root, "a.txt"), "gated\n")
	runGit(t, root, "commit", "-qam", "gated change")
	gatedHead := runGit(t, root, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(root, "a.txt"), "tip\n")
	runGit(t, root, "commit", "-qam", "trunk tip")
	tip := runGit(t, root, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(root, "a.txt"), "moved\n")
	runGit(t, root, "commit", "-qam", "moved change")
	movedHead := runGit(t, root, "rev-parse", "HEAD")
	tree := func(rev string) string { return runGit(t, root, "rev-parse", rev+"^{tree}") }

	// The gate judged (gatedBase, gatedHead); the candidate was then moved onto tip.
	candidate := Candidate{RunID: "run-moved-verdict", BaseSHA: gatedBase, HeadSHA: gatedHead}
	recordGatedBinding(&candidate)
	candidate.BaseSHA, candidate.HeadSHA = tip, movedHead

	for _, tc := range []struct {
		name, base, tree string
		want             bool
	}{
		{"gated base and gated tree", gatedBase, tree(gatedHead), true},
		{"moved base and moved tree", tip, tree(movedHead), false},
		{"gated base and moved tree", gatedBase, tree(movedHead), false},
		{"moved base and gated tree", tip, tree(gatedHead), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runDir := t.TempDir()
			writeGateVerdictBoundTo(t, runDir, tc.base, tc.tree)
			checks := gateFailingChecksForCandidate(runDir, candidate, root)
			if got := len(checks) > 0; got != tc.want {
				t.Fatalf("verdict read = %v, want %v (checks %+v)", got, tc.want, checks)
			}
			if tc.want && checks[0].CheckID != "lint" {
				t.Fatalf("failing check = %q, want lint", checks[0].CheckID)
			}
		})
	}
}
