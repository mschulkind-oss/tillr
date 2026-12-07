package testverdicts

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestStorePassNoWallClockExpiryAndNeverReuseFail(t *testing.T) {
	store := OpenDir(t.TempDir())
	key := UnitKey("abc123", "")

	// Un-sandboxed pass is refused.
	if err := store.RecordPass(key, Verdict{Package: "example.com/pkg", Landlock: false}); err == nil {
		t.Fatal("RecordPass without Landlock succeeded, want error")
	}

	// Old pass verdict (years ago) never expires on a wall-clock timer (OQ-GC4).
	oldTime := "2020-01-01T00:00:00Z"
	if err := store.RecordPass(key, Verdict{
		Package:  "example.com/pkg",
		Landlock: true,
		Time:     oldTime,
	}); err != nil {
		t.Fatalf("RecordPass: %v", err)
	}
	ok, got, err := store.HasReusablePass(key)
	if err != nil || !ok || got == nil || got.Time != oldTime {
		t.Fatalf("HasReusablePass = (%v, %+v, %v), want true with oldTime", ok, got, err)
	}

	// Recorded failure is never reused and blocks pass reuse (contradiction).
	failKey := UnitKey("def456", "")
	contradicted, err := store.RecordFail(failKey, Verdict{
		Package:  "example.com/pkg",
		Landlock: true,
	})
	if err != nil {
		t.Fatalf("RecordFail: %v", err)
	}
	if contradicted {
		t.Fatal("contradicted = true with no prior pass, want false")
	}
	if ok, _, err := store.HasReusablePass(failKey); err != nil || ok {
		t.Fatalf("HasReusablePass on failed key = (%v, %v), want false", ok, err)
	}
}

func TestStoreContradictionAndForgetTombstone(t *testing.T) {
	store := OpenDir(t.TempDir())
	key := UnitKey("samekey", "")

	if err := store.RecordPass(key, Verdict{
		Package:  "example.com/pkg",
		Landlock: true,
		Time:     time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatalf("RecordPass: %v", err)
	}

	contradicted, err := store.RecordFail(key, Verdict{
		Package:  "example.com/pkg",
		Landlock: true,
	})
	if err != nil {
		t.Fatalf("RecordFail: %v", err)
	}
	if !contradicted {
		t.Fatal("contradicted = false after pass+fail on identical key, want true")
	}
	if ok, _, err := store.HasReusablePass(key); err != nil || ok {
		t.Fatalf("HasReusablePass on contradicted key = (%v, %v), want false", ok, err)
	}

	if err := store.Forget(key); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	pass, fail, err := store.Read(key)
	if err != nil || pass != nil || fail != nil {
		t.Fatalf("Read after Forget = (%+v, %+v, %v), want nil, nil, nil", pass, fail, err)
	}

	// Recording a fresh pass after the tombstone succeeds and is reusable.
	if err := store.RecordPass(key, Verdict{
		Package:  "example.com/pkg",
		Landlock: true,
		Time:     time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatalf("RecordPass after Forget: %v", err)
	}
	if ok, _, err := store.HasReusablePass(key); err != nil || !ok {
		t.Fatalf("HasReusablePass after Forget+RecordPass = (%v, %v), want true", ok, err)
	}
}

func TestOpenResolvesGitCommonDirAcrossWorktrees(t *testing.T) {
	repo := t.TempDir()
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run(repo, "init", "-q")
	run(repo, "config", "user.name", "Test")
	run(repo, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", "a.txt")
	run(repo, "commit", "-qm", "init")

	wt := filepath.Join(t.TempDir(), "wt2")
	run(repo, "worktree", "add", "-q", "-b", "wt2", wt)

	s1, err := Open(repo)
	if err != nil {
		t.Fatalf("Open(repo): %v", err)
	}
	s2, err := Open(wt)
	if err != nil {
		t.Fatalf("Open(wt): %v", err)
	}
	if s1.Dir() != s2.Dir() {
		t.Fatalf("store dirs differ across worktrees: %q vs %q", s1.Dir(), s2.Dir())
	}
	if filepath.Base(s1.Dir()) != "test-verdicts" || filepath.Base(filepath.Dir(s1.Dir())) != "tillr-gate" {
		t.Fatalf("unexpected store dir %q", s1.Dir())
	}
}

func TestUnitKeyWithBinarySensitivity(t *testing.T) {
	if got := UnitKeyWithBinary("", "abc", ""); got != "" {
		t.Fatalf("empty packageDigest should yield empty key, got %q", got)
	}
	if a, b := UnitKeyWithBinary("pkg", "", ""), UnitKey("pkg", ""); a != b {
		t.Fatalf("empty binaryDigest should match UnitKey: %q vs %q", a, b)
	}
	k1 := UnitKeyWithBinary("pkg", "bin1", "")
	k2 := UnitKeyWithBinary("pkg", "bin2", "")
	k3 := UnitKeyWithBinary("pkg", "bin1", "")
	if k1 == k2 {
		t.Fatalf("different binary digests produced same key %q", k1)
	}
	if k1 != k3 {
		t.Fatalf("identical inputs produced different keys %q vs %q", k1, k3)
	}
}
