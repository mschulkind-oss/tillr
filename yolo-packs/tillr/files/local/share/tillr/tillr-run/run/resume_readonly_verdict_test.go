package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A resumed read-only review session must be told the current run's writable artifacts
// directory and must not be sent back to commit-or-edit wording; a prior run's artifacts
// directory is read-only and must not be the verdict target.
func TestResumedReadOnlyContinuationNamesCurrentVerdictPath(t *testing.T) {
	for _, sessionTurn := range []bool{false, true} {
		dir := t.TempDir()
		lane := filepath.Join(dir, "lane")
		worktree := filepath.Join(lane, "worktree")
		durable := filepath.Join(lane, "durable", "run")
		for _, path := range []string{worktree, durable} {
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		outputs := filepath.Join(dir, "loop", "run-review-r2", "artifacts")
		req := Request{RunID: "run-review-r2", ItemID: "item-r", LaneID: "lane-r", Backend: "alpha", Resume: true, SessionTurn: sessionTurn, Access: AccessReadOnly}
		_, promptPath, _, _, err := prepareContinuationSession(req, PauseAtGap, lane, worktree, durable, AccessReadOnly, outputs, true)
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(promptPath)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		if !strings.Contains(text, outputs) {
			t.Fatalf("sessionTurn=%v: continuation omits current outputs dir %q:\n%s", sessionTurn, outputs, text)
		}
		if strings.Contains(text, "make only the one requested commit") || strings.Contains(text, "make only the newly requested change") {
			t.Fatalf("sessionTurn=%v: read-only continuation carries writer wording:\n%s", sessionTurn, text)
		}
		if !strings.Contains(text, "read-only") {
			t.Fatalf("sessionTurn=%v: read-only continuation does not say it is read-only:\n%s", sessionTurn, text)
		}
		if strings.Count(text, outputs) != 1 {
			t.Fatalf("sessionTurn=%v: outputs dir duplicated:\n%s", sessionTurn, text)
		}
	}
}

// The writable verdict target is created before confinement so the mount carve-out pins
// an existing directory; a read-only continuation prompt never names a prior run's directory.
func TestLaneMountOpsCarvesCurrentRunArtifactsWritable(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	current := filepath.Join(repo, ".tillr", "loop", "run-review-r2", "artifacts")
	if err := os.MkdirAll(current, 0o755); err != nil {
		t.Fatal(err)
	}
	ops := laneMountOps(LaneConfinement{RepoRoot: repo, ArtifactDir: current, ReadOnly: true})
	var found bool
	for _, op := range ops {
		if op.Dst == canonicalPathWithMissing(current) {
			found = true
			if op.ReadOnly {
				t.Fatalf("current run artifacts %q mounted read-only", op.Dst)
			}
		}
	}
	if !found {
		t.Fatalf("current run artifacts %q not carved writable: %+v", current, ops)
	}
}

// A missing current-run output directory beneath a symlinked repository root is carved out
// writable under the real path, the path the sandbox resolves the write to.
func TestLaneMountOpsCarvesMissingOutputDirUnderSymlinkedRoot(t *testing.T) {
	dir := canonicalPath(t.TempDir())
	realRepo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(realRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "repo-link")
	if err := os.Symlink(realRepo, link); err != nil {
		t.Fatal(err)
	}
	outputs := filepath.Join(link, ".tillr", "loop", "run-review-r2", "artifacts")
	ops := laneMountOps(LaneConfinement{RepoRoot: link, ArtifactDir: filepath.Join(link, ".tillr", "lanes", "item-rv"), OutputDir: outputs, ReadOnly: true})
	want := canonicalPathWithMissing(outputs)
	if want != filepath.Join(realRepo, ".tillr", "loop", "run-review-r2", "artifacts") {
		t.Fatalf("canonical output path = %q", want)
	}
	for _, op := range ops {
		if op.Dst == want {
			if op.ReadOnly {
				t.Fatalf("missing current outputs %q mounted read-only", op.Dst)
			}
			return
		}
	}
	t.Fatalf("missing current outputs %q not carved writable: %+v", want, ops)
}
