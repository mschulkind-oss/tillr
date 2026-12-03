package heavycadence

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/testbudgets"
)

func initTestRepo(t *testing.T, commits int) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	var shas []string
	for i := 0; i < commits; i++ {
		p := filepath.Join(dir, "f.txt")
		if err := os.WriteFile(p, []byte{byte('a' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", "f.txt")
		run("commit", "-m", "commit")
		out := run("rev-parse", "HEAD")
		shas = append(shas, out[:len(out)-1])
	}
	return dir, shas
}

func TestStateRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := ReadState(dir)
	if err != nil {
		t.Fatalf("absent ReadState: %v", err)
	}
	if !st.LastRunAt.IsZero() || st.LastTipSHA != "" {
		t.Fatalf("absent = %+v", st)
	}
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	want := State{LastRunAt: now, LastTipSHA: "abc123", LastResult: "red"}
	if err := WriteState(dir, want); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	got, err := ReadState(dir)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !got.LastRunAt.Equal(want.LastRunAt) || got.LastTipSHA != want.LastTipSHA || got.LastResult != want.LastResult {
		t.Fatalf("got = %+v, want %+v", got, want)
	}
}

func TestShouldRunCadenceAndReleaseMode(t *testing.T) {
	t.Parallel()
	root, shas := initTestRepo(t, 5)
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	policy := testbudgets.HeavyCadencePolicy{
		Present:         true,
		IntervalMinutes: 60,
		CommitThreshold: 3,
		DecoupleTrunk:   true,
	}

	// At green: never due even in release mode.
	if due, _, err := ShouldRun(ctx, root, policy, State{}, shas[4], shas[4], true, now); err != nil || due {
		t.Fatalf("at green: due=%v err=%v", due, err)
	}

	// Release mode: always due when tip != green.
	if due, reason, err := ShouldRun(ctx, root, policy, State{LastRunAt: now, LastTipSHA: shas[4]}, shas[0], shas[4], true, now); err != nil || !due || reason != "release-mode" {
		t.Fatalf("release mode: due=%v reason=%q err=%v", due, reason, err)
	}

	// Already judged this exact tip in normal mode: not due.
	if due, reason, err := ShouldRun(ctx, root, policy, State{LastRunAt: now.Add(-2 * time.Hour), LastTipSHA: shas[4]}, shas[0], shas[4], false, now); err != nil || due || reason != "already-judged-tip" {
		t.Fatalf("already judged: due=%v reason=%q err=%v", due, reason, err)
	}

	// 1 commit since last run and 10 minutes elapsed: not due.
	if due, reason, err := ShouldRun(ctx, root, policy, State{LastRunAt: now.Add(-10 * time.Minute), LastTipSHA: shas[3]}, shas[0], shas[4], false, now); err != nil || due || reason != "cadence-not-due" {
		t.Fatalf("not due: due=%v reason=%q err=%v", due, reason, err)
	}

	// 3 commits since last run (shas[1] -> shas[4]): due by commit threshold.
	if due, reason, err := ShouldRun(ctx, root, policy, State{LastRunAt: now.Add(-10 * time.Minute), LastTipSHA: shas[1]}, shas[0], shas[4], false, now); err != nil || !due || reason != "commit-threshold" {
		t.Fatalf("commit threshold: due=%v reason=%q err=%v", due, reason, err)
	}

	// 60 minutes elapsed: due by interval.
	if due, reason, err := ShouldRun(ctx, root, policy, State{LastRunAt: now.Add(-60 * time.Minute), LastTipSHA: shas[3]}, shas[0], shas[4], false, now); err != nil || !due || reason != "interval-elapsed" {
		t.Fatalf("interval elapsed: due=%v reason=%q err=%v", due, reason, err)
	}

	// Disabled cadence (absent policy): always due on every landing.
	if due, reason, err := ShouldRun(ctx, root, testbudgets.HeavyCadencePolicy{}, State{LastRunAt: now, LastTipSHA: shas[3]}, shas[0], shas[4], false, now); err != nil || !due || reason != "every-landing" {
		t.Fatalf("every-landing: due=%v reason=%q err=%v", due, reason, err)
	}
}
