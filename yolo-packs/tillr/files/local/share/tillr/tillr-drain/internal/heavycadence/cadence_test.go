package heavycadence

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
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

func TestShouldRunCadence(t *testing.T) {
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

	// At green: never due.
	if due, _, err := ShouldRun(ctx, root, policy, State{}, shas[4], shas[4], true, now); err != nil || due {
		t.Fatalf("at green: due=%v err=%v", due, err)
	}

	// The former stabilization override no longer bypasses the already-judged tip.
	if due, reason, err := ShouldRun(ctx, root, policy, State{LastRunAt: now, LastTipSHA: shas[4]}, shas[0], shas[4], true, now); err != nil || due || reason != "already-judged-tip" {
		t.Fatalf("retired stabilization override: due=%v reason=%q err=%v", due, reason, err)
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

func TestShouldRunAndCheckDueSkipTrunkProofDisableCommit(t *testing.T) {
	t.Parallel()
	root, shas := initTestRepo(t, 2)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}

	// Quarantine commit carrying Tillr-Disabled-By: trunk-proof <sha>.
	disabledPath := filepath.Join(root, "tools", "gate", "disabled-tests.json")
	if err := os.MkdirAll(filepath.Dir(disabledPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disabledPath, []byte(`{"disabled":[{"selector":"go-test:m:TestFlaky"}]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "tools/gate/disabled-tests.json")
	git("commit", "-m", "chore(gate): disable tests that failed the trunk proof of "+shas[1][:7], "-m", "Tillr-Disabled-By: trunk-proof "+shas[1])
	quarantineSHA := git("rev-parse", "HEAD")
	quarantineSHA = quarantineSHA[:len(quarantineSHA)-1]

	// Quarantine tip is skipped regardless of cadence mode in both ShouldRun and CheckDue.
	if due, reason, err := ShouldRun(ctx, root, testbudgets.HeavyCadencePolicy{}, State{}, shas[1], quarantineSHA, false, now); err != nil || due || reason != "trunk-proof-disable-commit" {
		t.Fatalf("ShouldRun(every-landing, quarantine): due=%v reason=%q err=%v", due, reason, err)
	}
	if due, reason, err := ShouldRun(ctx, root, testbudgets.HeavyCadencePolicy{Present: true, IntervalMinutes: 60, DecoupleTrunk: true}, State{}, shas[1], quarantineSHA, true, now); err != nil || due || reason != "trunk-proof-disable-commit" {
		t.Fatalf("ShouldRun(cadence, quarantine): due=%v reason=%q err=%v", due, reason, err)
	}
	if due, reason := CheckDue(ctx, root, "", testbudgets.HeavyCadencePolicy{}, quarantineSHA, now); due || reason != "trunk-proof-disable-commit" {
		t.Fatalf("CheckDue(every-landing, quarantine): due=%v reason=%q", due, reason)
	}

	// Negative case 1: prose mentioning Tillr-Disabled-By in a non-trailer paragraph is not skipped.
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "note.txt")
	git("commit", "-m", "docs: mention trailer", "-m", "Tillr-Disabled-By: trunk-proof "+shas[1]+"\n\nBody continues after blank line.")
	proseSHA := git("rev-parse", "HEAD")
	proseSHA = proseSHA[:len(proseSHA)-1]
	if due, reason, err := ShouldRun(ctx, root, testbudgets.HeavyCadencePolicy{}, State{}, shas[1], proseSHA, false, now); err != nil || !due || reason != "every-landing" {
		t.Fatalf("ShouldRun(prose-mention): due=%v reason=%q err=%v", due, reason, err)
	}

	// Negative case 2: manual edit to disabled-tests.json without the trailer is proved normally.
	if err := os.WriteFile(disabledPath, []byte(`{"disabled":[]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "tools/gate/disabled-tests.json")
	git("commit", "-m", "chore(gate): re-enable TestFlaky")
	manualSHA := git("rev-parse", "HEAD")
	manualSHA = manualSHA[:len(manualSHA)-1]
	if due, reason, err := ShouldRun(ctx, root, testbudgets.HeavyCadencePolicy{}, State{}, shas[1], manualSHA, false, now); err != nil || !due || reason != "every-landing" {
		t.Fatalf("ShouldRun(manual-edit): due=%v reason=%q err=%v", due, reason, err)
	}
	if due, reason := CheckDue(ctx, root, "", testbudgets.HeavyCadencePolicy{}, manualSHA, now); !due || reason != "every-landing" {
		t.Fatalf("CheckDue(manual-edit): due=%v reason=%q", due, reason)
	}
}

func TestShouldRunRedRequiresProofOfRepairs(t *testing.T) {
	t.Parallel()
	root, shas := initTestRepo(t, 32)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, result, reason    string
		elapsedMinutes, commits int
		cleared, due            bool
	}{
		{"red at earlier timer threshold", "red", "red-checks-unproved", 10, 1, false, false},
		{"red at normal timer threshold", "red", "red-checks-unproved", 120, 1, false, false},
		{"red at earlier commit threshold", "red", "red-checks-unproved", 1, 5, false, false},
		{"red at normal commit threshold", "red", "red-checks-unproved", 1, 30, false, false},
		{"red at both thresholds", "red", "red-checks-unproved", 120, 30, false, false},
		{"red all checks proved on later tip", "red", "red-checks-cleared", 1, 1, true, true},
		{"red same-tree selectors settled at same tip", "red", "red-checks-cleared", 1, 0, true, true},
		{"green keeps calm cadence", "green", "cadence-not-due", 119, 29, false, false},
		{"green time trigger", "green", "interval-elapsed", 120, 1, false, true},
		{"green commit trigger", "green", "commit-threshold", 1, 30, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := State{LastRunAt: now.Add(-time.Duration(tc.elapsedMinutes) * time.Minute), LastTipSHA: shas[1], LastResult: tc.result}
			policy := testbudgets.HeavyCadencePolicy{IntervalMinutes: 120, CommitThreshold: 30}
			due, reason, err := ShouldRun(context.Background(), root, policy, st, shas[0], shas[1+tc.commits], tc.cleared, now)
			if err != nil || due != tc.due || reason != tc.reason {
				t.Fatalf("got %v, %q, %v; want %v, %q, nil", due, reason, err, tc.due, tc.reason)
			}
		})
	}
}

func TestCheckDueRequiresEveryRedCheckProvedByLandedFix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, shas := initTestRepo(t, 4)
	red, tip := shas[1], shas[2]
	policy := testbudgets.HeavyCadencePolicy{IntervalMinutes: 1, CommitThreshold: 1}
	now := time.Now()
	RecordRun(ctx, root, red, "red", now.Add(-2*time.Hour))
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	write := func(file string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("heavy.json", heavy.HeavyRun{TipSHA: red, Result: "red", Checks: []heavy.HeavyCheck{
		{CheckID: "a", Result: "fail"}, {CheckID: "b", Result: "fail"}, {CheckID: "c", Result: "pass"},
	}})
	for _, tc := range []struct {
		name, proofB string
		want         bool
	}{
		{"missing proof", "", false},
		{"proof predates red", shas[0], false},
		{"proof not in tip", shas[3], false},
		{"both fixes landed", tip, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(heavy.CheckWatermarksFile, heavy.CheckWatermarks{Version: heavy.CheckWatermarksVersion, Checks: map[string]heavy.CheckWatermark{
				"a": {CheckID: "a", Status: "green", GreenCommit: tip},
				"b": {CheckID: "b", Status: "green", GreenCommit: tc.proofB},
			}})
			if due, reason := CheckDue(ctx, root, "", policy, tip, now); due != tc.want {
				t.Fatalf("CheckDue = %v (%s), want %v", due, reason, tc.want)
			}
		})
	}
}
