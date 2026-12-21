package heavyrun

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestHeavyFailureFingerprintNormalizesVolatileOutput(t *testing.T) {
	left := HeavyCheck{CheckID: "go-test:tools/x:./pkg:TestX", Detail: "same diagnostic"}
	right := left
	left.LogPath = filepath.Join(t.TempDir(), "left.log")
	right.LogPath = filepath.Join(t.TempDir(), "right.log")
	if err := os.WriteFile(left.LogPath, []byte("--- FAIL: TestX (0.12s)\n/tmp/build-one/pkg.log: 0xabcdef failed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(right.LogPath, []byte("--- FAIL: TestX (9.87s)\n/var/folders/a/build-two/pkg.log: 0x123 failed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if a, b := HeavyFailureFingerprint(left), HeavyFailureFingerprint(right); a == "" || a != b {
		t.Fatalf("normalized fingerprints differ: %q != %q", a, b)
	}
	right.Detail = "different diagnostic"
	if err := os.WriteFile(right.LogPath, []byte("fatal error: different diagnostic\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if a, b := HeavyFailureFingerprint(left), HeavyFailureFingerprint(right); a == b {
		t.Fatalf("different diagnostics share fingerprint %q", a)
	}
}

func TestFindFirstRedReusesGoTestEpisodeAcrossAdvancingTip(t *testing.T) {
	root, base := heavyRepo(t)
	culprit := heavyCommit(t, root, "culprit")
	tip := heavyCommit(t, root, "still-red")
	calls := 0
	checkID := "go-test:tools/x:./pkg:TestX"
	runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
		calls++
		return []HeavyCheck{{CheckID: checkID, Result: "fail", Detail: "same diagnostic"}}, nil
	})
	ctx := context.Background()
	got, err := runner.FindFirstRed(ctx, HeavyRun{BaseSHA: base, TipSHA: tip}, HeavyCheck{CheckID: checkID, Result: "fail", Detail: "same diagnostic"})
	if err != nil || got != culprit {
		t.Fatalf("first attribution = %q, %v; want %q", got, err, culprit)
	}
	firstCalls := calls
	nextTip := heavyCommit(t, root, "advanced")
	got, err = runner.FindFirstRed(ctx, HeavyRun{BaseSHA: base, TipSHA: nextTip}, HeavyCheck{CheckID: checkID, Result: "fail", Detail: "same diagnostic"})
	if err != nil || got != culprit {
		t.Fatalf("reused attribution = %q, %v; want %q", got, err, culprit)
	}
	if calls != firstCalls {
		t.Fatalf("episode reuse re-ran attribution: calls %d -> %d", firstCalls, calls)
	}
}
