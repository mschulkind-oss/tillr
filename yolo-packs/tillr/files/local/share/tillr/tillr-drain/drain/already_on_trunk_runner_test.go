package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestAlreadyOnTrunkRunnerPropagatesRestartAndCancellation pins the error contract of the shared
// closing-check runner: a pending restart or a cancelled context comes back as an error so the
// caller pauses, while an ordinary failure or a missing verifier reads as no verdict with a nil error.
func TestAlreadyOnTrunkRunnerPropagatesRestartAndCancellation(t *testing.T) {
	if err := pausedError(context.Background(), errRestartPending); !errors.Is(err, errRestartPending) {
		t.Fatalf("restart pending err = %v, want it propagated", err)
	}
	if err := pausedError(context.Background(), errors.New("verifier unavailable")); err != nil {
		t.Fatalf("ordinary failure err = %v, want nil so the check fails open", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := pausedError(cancelled, errors.New("exec failed")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled err = %v, want context.Canceled", err)
	}

	t.Run("missing verifier is no verdict", func(t *testing.T) {
		f, l, _ := workflowLoopFixture(t, "")
		delete(l.cfg.Policy.Seats, "verify")
		head := runGit(t, f.root, "rev-parse", TrunkRef)
		v, err := l.runAlreadyOnTrunkCheck(context.Background(), alreadyOnTrunkCheck{
			itemID: "item-runner-x", runID: "preflight-run-x", repo: f.root, head: head,
			commits: []string{head}, pool: "already-on-trunk", replaces: "run-x",
		})
		if err != nil || v.Parsed {
			t.Fatalf("missing verifier: verdict=%+v err=%v, want no verdict and nil error", v, err)
		}
	})

	t.Run("restart pending propagates errRestartPending", func(t *testing.T) {
		f, l, _ := workflowLoopFixture(t, "")
		l.cfg.Policy.Seats["verify"] = "fixture"
		head := runGit(t, f.root, "rev-parse", TrunkRef)
		binPath := filepath.Join(t.TempDir(), "tillr-drain.bin")
		if err := os.WriteFile(binPath, []byte("build-1"), 0o755); err != nil {
			t.Fatal(err)
		}
		l.cfg.Restart = fixtureRestartConfig(t, binPath, nil, nil)
		l.restartReplaced.Store(true)
		v, err := l.runAlreadyOnTrunkCheck(context.Background(), alreadyOnTrunkCheck{
			itemID: "item-runner-x", runID: "preflight-run-x", repo: f.root, head: head,
			commits: []string{head}, pool: "already-on-trunk", replaces: "run-x",
		})
		if v.Parsed || !errors.Is(err, errRestartPending) {
			t.Fatalf("restart pending: verdict=%+v err=%v, want no verdict and errRestartPending", v, err)
		}
	})

	t.Run("cancelled context propagates context.Canceled", func(t *testing.T) {
		f, l, _ := workflowLoopFixture(t, "")
		l.cfg.Policy.Seats["verify"] = "fixture"
		head := runGit(t, f.root, "rev-parse", TrunkRef)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		v, err := l.runAlreadyOnTrunkCheck(ctx, alreadyOnTrunkCheck{
			itemID: "item-runner-x", runID: "preflight-run-x", repo: f.root, head: head,
			commits: []string{head}, pool: "already-on-trunk", replaces: "run-x",
		})
		if v.Parsed || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled context: verdict=%+v err=%v, want no verdict and context.Canceled", v, err)
		}
	})
}
