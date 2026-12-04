package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
)

// outsideWriterProbe runs in a child of this test binary that has no running-loop stand-in
// (TestMain skips it). It writes refs/tillr/runs/run-a through Loop.git in a repository
// with unheld writer lock files, optionally inside the scoped authorization an operator
// face takes, and exits 0 when the write was accepted and 3 when it was refused.
func outsideWriterProbe(mode string) int {
	root, err := os.MkdirTemp("", "authority-probe-")
	if err != nil {
		return 1
	}
	defer os.RemoveAll(root)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			os.Stderr.Write(out)
			return 1
		}
	}
	for _, n := range []string{"tillr-loop.lock", "land.lock"} {
		if err := os.WriteFile(filepath.Join(root, ".git", n), nil, 0o644); err != nil {
			return 1
		}
	}
	if mode == "scoped" {
		defer boundaryPkg.EnterLoop()()
	}
	l := &Loop{cfg: LoopConfig{Root: root}}
	if _, err := l.git(context.Background(), root, "update-ref", "refs/tillr/runs/run-a", "HEAD"); err != nil {
		if strings.Contains(err.Error(), "write refused") {
			return 3
		}
		return 1
	}
	return 0
}

// TestLoopGitRefusesAnOutsideWriterAndAcceptsAScopedLoop: with unheld lock files, a Loop not
// inside Run (no loop authorization) is refused on a refs/tillr write, and the same write
// inside the authorization Run takes is accepted.
func TestLoopGitRefusesAnOutsideWriterAndAcceptsAScopedLoop(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]int{"outside": 3, "scoped": 0} {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "TILLR_DRAIN_OUTSIDE_WRITER_PROBE="+mode)
		out, err := cmd.CombinedOutput()
		got := 0
		if err != nil {
			ee, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatalf("%s: %v", mode, err)
			}
			got = ee.ExitCode()
		}
		if got != want {
			t.Fatalf("%s writer: exit %d, want %d\n%s", mode, got, want, out)
		}
	}
}

// TestRunSettlePinAcceptedWithoutSuiteStandIn re-runs a Run-driven case in a child test
// binary with no suite-wide running-loop stand-in. The case settles a run, and its fixture
// repository holds unheld writer lock files, so the settle pin of refs/tillr/runs/<run> is
// accepted only through the authorization Run itself takes. Deleting Run's
// `defer boundaryPkg.EnterLoop()()` makes the child hold the item settle-failed ("refs/tillr/*
// write refused") and this test fail.
func TestRunSettlePinAcceptedWithoutSuiteStandIn(t *testing.T) {
	t.Parallel()
	if os.Getenv("TILLR_DRAIN_NO_LOOP_STANDIN") != "" {
		t.Skip("this is the parent's case; the child runs the Run-driven one")
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestRestartMechanicalNotHeldDuringGateOrLandExecution$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TILLR_DRAIN_NO_LOOP_STANDIN=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("a running loop's settle pin was refused or the case failed: %v\n%s", err, out)
	}
}
