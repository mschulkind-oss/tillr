package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
)

func fastFailRepo(t *testing.T) (dir string, run func(args ...string) string) {
	t.Helper()
	dir = t.TempDir()
	run = func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir,
			"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("commit", "-q", "--allow-empty", "-m", "base")
	return dir, run
}

// TestCandidateDiffEmpty pins the pure-Git predicate: identical and --allow-empty commits are
// empty, a real change is not, and an unreadable base is an error rather than a silent no-op.
func TestCandidateDiffEmpty(t *testing.T) {
	dir, run := fastFailRepo(t)
	base := run("rev-parse", "HEAD")
	l := &Loop{}
	ctx := context.Background()

	if empty, err := l.candidateDiffEmpty(ctx, dir, base, base); err != nil || !empty {
		t.Fatalf("identical commits: empty=%v err=%v, want empty", empty, err)
	}

	run("commit", "-q", "--allow-empty", "-m", "no-op")
	allowEmpty := run("rev-parse", "HEAD")
	if empty, err := l.candidateDiffEmpty(ctx, dir, base, allowEmpty); err != nil || !empty {
		t.Fatalf("--allow-empty commit: empty=%v err=%v, want empty", empty, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "change")
	changed := run("rev-parse", "HEAD")
	if empty, err := l.candidateDiffEmpty(ctx, dir, base, changed); err != nil || empty {
		t.Fatalf("real change: empty=%v err=%v, want non-empty", empty, err)
	}

	if _, err := l.candidateDiffEmpty(ctx, dir, "0000000000000000000000000000000000000001", changed); err == nil {
		t.Fatal("unresolvable base: want an error, not a silent empty verdict")
	}
}

// TestReadOnlyCandidateSeatExempts pins the read-only seat exemption: scouts are always
// read-only, and a seat is read-only when the policy lists it.
func TestReadOnlyCandidateSeatExempts(t *testing.T) {
	l := &Loop{cfg: LoopConfig{Policy: &Policy{ReadOnlySeats: []string{"review"}}}}
	if !l.readOnlyCandidateSeat("scout") {
		t.Fatal("scout seat: want read-only")
	}
	if !l.readOnlyCandidateSeat("review") {
		t.Fatal("policy read-only seat review: want read-only")
	}
	if l.readOnlyCandidateSeat("build") || l.readOnlyCandidateSeat("") {
		t.Fatal("build or empty seat: want not read-only")
	}
	bare := &Loop{}
	if bare.readOnlyCandidateSeat("review") {
		t.Fatal("nil policy: only scout is read-only")
	}
}

// TestEmptyDiffExemptLegitimateExits pins the no-commit exits that are settled by their own
// path and must never be refused as an empty diff.
func TestEmptyDiffExemptLegitimateExits(t *testing.T) {
	l := &Loop{cfg: LoopConfig{Policy: &Policy{ReadOnlySeats: []string{"review"}}}}
	ctx := context.Background()
	cases := map[string]Candidate{
		"no_change": {ItemID: "TILLR-1", NoChange: &flowgraph.NoChangeRecord{}},
		"scout":     {ItemID: "TILLR-2", Seat: "scout"},
		"comment":   {ItemID: "item-comments-TILLR-5-1"},
		"revert":    {ItemID: drainmodel.RevertItemPrefix + "TILLR-3"},
	}
	for name, c := range cases {
		exempt, err := l.emptyDiffExempt(ctx, c)
		if err != nil || !exempt {
			t.Errorf("%s: exempt=%v err=%v, want exempt", name, exempt, err)
		}
	}
	plain := Candidate{ItemID: "TILLR-4", Seat: "build"}
	if exempt, err := l.emptyDiffExempt(ctx, plain); err != nil || exempt {
		t.Fatalf("plain build candidate: exempt=%v err=%v, want not exempt", exempt, err)
	}
}

// TestWorkerCandidateUsesWorkerHead pins that fence and diff checks judge the commit the worker
// wrote, not a rebased replay head.
func TestWorkerCandidateUsesWorkerHead(t *testing.T) {
	c := Candidate{HeadSHA: "rebased", WorkerHeadSHA: "worker"}
	if got := workerCandidate(c).HeadSHA; got != "worker" {
		t.Fatalf("worker head: got %q, want worker", got)
	}
	if got := workerCandidate(Candidate{HeadSHA: "h"}).HeadSHA; got != "h" {
		t.Fatalf("no worker head: got %q, want h", got)
	}
}
