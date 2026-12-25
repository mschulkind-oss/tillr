package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Red-trunk independence end to end: a known red check (suite-a, reads pkg/)
// with an open fixer-main-* must not hint, stall, or re-gate an ordinary
// candidate whose changed paths are disjoint from the red check's reads. A
// scope-overlapping candidate keeps its scoped hints (D-TG8).
func redTrunkIndependenceFixture(t *testing.T) (refusalLoopFixture, *Loop, *ProcessSteps, Candidate) {
	t.Helper()
	f, l, s, c := ordinaryHintFixture(t)
	ordinaryHintWatermark(t, f.root, "red", "")
	ordinaryHintFixer(t, f, l, "fixer-main-red", runGit(t, f.root, "rev-parse", TrunkRef))
	return f, l, s, c
}

// commitCandidateAt replaces the candidate's commit with one touching only path.
func commitCandidateAt(t *testing.T, l *Loop, f refusalLoopFixture, c Candidate, path string) Candidate {
	t.Helper()
	base := c.BaseSHA
	runGit(t, c.Worktree, "reset", "-q", "--hard", base)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(c.Worktree, path)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(c.Worktree, path), "changed\n")
	runGit(t, c.Worktree, "add", path)
	runGit(t, c.Worktree, "commit", "-qm", "change "+path)
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")
	return c
}

func TestRedTrunkIndependenceDisjointCandidateGetsNoHints(t *testing.T) {
	f, l, s, c := redTrunkIndependenceFixture(t)
	c = commitCandidateAt(t, l, f, c, "docs/unrelated.md")
	gateDir := t.TempDir()
	if env := s.ordinaryGateHintEnv(context.Background(), f.root, gateDir, c); len(env) != 0 {
		t.Fatalf("disjoint candidate received hints %v; want none", env)
	}
	if _, err := os.Stat(filepath.Join(gateDir, gateHintsFile)); !os.IsNotExist(err) {
		t.Fatalf("disjoint candidate wrote a hints marker: %v", err)
	}
	// Nothing hinted means no hinted verdict can demand a duplicate full gate.
	writeVerdictRecord(t, filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord), map[string]any{"result": "fail", "checks": []map[string]any{
		{"check_id": "suite-a", "result": "fail"},
	}})
	if err := l.checkHintedGateVerdict(context.Background(), c); err != nil {
		t.Fatalf("disjoint candidate forced a duplicate full gate: %v", err)
	}
}

func TestRedTrunkIndependenceOverlappingCandidateKeepsScopedHints(t *testing.T) {
	f, _, s, c := redTrunkIndependenceFixture(t)
	gateDir := t.TempDir()
	env := s.ordinaryGateHintEnv(context.Background(), f.root, gateDir, c)
	if len(env) == 0 {
		t.Fatal("overlapping candidate lost its scoped red-check hints")
	}
	if _, err := os.Stat(filepath.Join(gateDir, gateHintsFile)); err != nil {
		t.Fatalf("overlapping candidate wrote no hints marker: %v", err)
	}
}
