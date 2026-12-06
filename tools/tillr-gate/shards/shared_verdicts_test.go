package shards

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/internal/testverdicts"
)

func setupShardsSharedVerdictRepo(t *testing.T) (string, string) {
	t.Helper()
	repo := t.TempDir()
	files := map[string]string{
		".tillr.toml":                        "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n",
		"tools/gate/disabled-tests.json":     "{\"version\":1,\"disabled\":[]}\n",
		"tools/gate/go-test-edges.json":      "{}\n",
		"tools/go-test-durations.json":       "{}\n",
		"tools/tillr-sample/go.mod":          "module github.com/mschulkind-oss/tillr-sample\n\ngo 1.24\n",
		"tools/tillr-sample/pkg/pkg.go":      "package pkg\n\nfunc Value() int { return 1 }\n",
		"tools/tillr-sample/pkg/pkg_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) { if Value() != 1 { t.Fatal(\"bad\") } }\n",
	}
	for rel, content := range files {
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo, filepath.Join(repo, "tools", "tillr-sample")
}

func TestShardsSharedVerdictStoreAcrossWorktrees(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	_, modA := setupShardsSharedVerdictRepo(t)
	_, modB := setupShardsSharedVerdictRepo(t)
	tvDir := t.TempDir()

	calls := 0
	var countsA CacheCounts
	_, err := RunCached(modA, 2, nil, t.TempDir(), "0", RunOptions{
		Cache:             true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		CacheCounts:       &countsA,
		runCachedGroupFn: func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
			calls++
			return []TestEvent{{Action: "pass", Package: pkg}}, "miss", nil
		},
	})
	if err != nil || calls != 1 || countsA.Miss != 1 {
		t.Fatalf("modA RunCached: calls=%d counts=%+v err=%v", calls, countsA, err)
	}
	entries, _ := os.ReadDir(tvDir)
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".pass.json") {
		t.Fatalf("expected 1 .pass.json in tvDir, got %v", entries)
	}

	var countsB CacheCounts
	_, err = RunCached(modB, 2, nil, t.TempDir(), "0", RunOptions{
		Cache:             true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		CacheCounts:       &countsB,
		runCachedGroupFn: func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
			t.Fatal("runCachedGroupFn should not run when shared verdict hits across worktrees")
			return nil, "", nil
		},
	})
	if err != nil || countsB.Hit != 1 || countsB.CachedGroups != 1 {
		t.Fatalf("modB RunCached: counts=%+v err=%v", countsB, err)
	}
}

func TestShardsSharedVerdictContradiction(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	_, modA := setupShardsSharedVerdictRepo(t)
	_, modB := setupShardsSharedVerdictRepo(t)
	tvDir := t.TempDir()

	// Populate pass from modA.
	_, err := RunCached(modA, 2, nil, t.TempDir(), "0", RunOptions{
		Cache:             true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		runCachedGroupFn: func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
			return []TestEvent{{Action: "pass", Package: pkg}}, "miss", nil
		},
	})
	if err != nil {
		t.Fatalf("modA RunCached: %v", err)
	}
	entries, _ := os.ReadDir(tvDir)
	key := strings.TrimSuffix(entries[0].Name(), ".pass.json")

	// Forget, then simulate concurrent pass+fail in modB -> ShardError.Contradicted == true.
	if err := testverdicts.OpenDir(tvDir).Forget(key); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	_, err = RunCached(modB, 2, nil, t.TempDir(), "0", RunOptions{
		Cache:             true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		runCachedGroupFn: func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
			_ = testverdicts.OpenDir(tvDir).RecordPass(key, testverdicts.Verdict{
				Package:  pkg,
				Landlock: true,
			})
			return nil, "", &ShardError{
				Message: "failed",
				Pinned:  true,
				Events:  []TestEvent{{Action: "fail", Package: pkg, Test: "TestValue"}},
			}
		},
	})
	var se *ShardError
	if !errors.As(err, &se) || !se.Contradicted {
		t.Fatalf("expected ShardError with Contradicted=true, got %v", err)
	}
	repoB := filepath.Dir(filepath.Dir(modB))
	if out, gerr := exec.Command("git", "-C", repoB, "init", "-q").CombinedOutput(); gerr != nil {
		t.Fatalf("git init: %v\n%s", gerr, out)
	}
	// Without TILLR_GO_SHARDS_DISABLE_FAILED_OUT (a landing gate or replay) the contradiction
	// is published for the drain to disable, and the run does not block.
	if rc := finishRunError(cliConfig{module: "tools/tillr-sample"}, modB, "", err); rc != 0 {
		t.Fatalf("finishRunError without DisableFailedOut = %d, want 0 (published contradiction)", rc)
	}
	outbox, _ := filepath.Glob(filepath.Join(repoB, ".git", "tillr-gate", "test-verdicts", "*."+testverdicts.ContradictionSuffix+".json"))
	if len(outbox) != 1 {
		t.Fatalf("contradiction outbox = %v, want one record", outbox)
	}
	if raw, rerr := os.ReadFile(outbox[0]); rerr != nil || !strings.Contains(string(raw), "TestValue") {
		t.Fatalf("outbox record = %q (%v), want TestValue", raw, rerr)
	}
	disableOut := filepath.Join(t.TempDir(), "disabled.json")
	if rc := finishRunError(cliConfig{module: "tools/tillr-sample"}, modB, disableOut, err); rc != 0 {
		t.Fatalf("finishRunError with DisableFailedOut = %d, want 0", rc)
	}
	if raw, rerr := os.ReadFile(disableOut); rerr != nil || !strings.Contains(string(raw), "TestValue") {
		t.Fatalf("expected disabled failure for TestValue, got %q (%v)", raw, rerr)
	}
}

func TestShardsSharedVerdictStoreNonTillrModule(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	setupMod := func(t *testing.T) string {
		t.Helper()
		repo := t.TempDir()
		files := map[string]string{
			".tillr.toml":                    "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n",
			"tools/gate/disabled-tests.json": "{\"version\":1,\"disabled\":[]}\n",
			"tools/gate/go-test-edges.json":  "{}\n",
			"tools/go-test-durations.json":   "{}\n",
			"tools/statemap/go.mod":          "module github.com/mschulkind-oss/statemap\n\ngo 1.24\n",
			"tools/statemap/sm.go":           "package statemap\n\nfunc Value() int { return 1 }\n",
			"tools/statemap/sm_test.go":      "package statemap\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) { if Value() != 1 { t.Fatal(\"bad\") } }\n",
		}
		for rel, content := range files {
			p := filepath.Join(repo, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(repo, "tools", "statemap")
	}
	modA := setupMod(t)
	modB := setupMod(t)
	tvDir := t.TempDir()

	calls := 0
	var countsA CacheCounts
	_, err := RunCached(modA, 2, nil, t.TempDir(), "0", RunOptions{
		Cache:             true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		CacheCounts:       &countsA,
		runCachedGroupFn: func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
			calls++
			return []TestEvent{{Action: "pass", Package: pkg}}, "miss", nil
		},
	})
	if err != nil || calls != 1 || countsA.Miss != 1 {
		t.Fatalf("modA RunCached: calls=%d counts=%+v err=%v", calls, countsA, err)
	}
	entries, _ := os.ReadDir(tvDir)
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".pass.json") {
		t.Fatalf("expected 1 .pass.json in tvDir for non-tillr-* module, got %v", entries)
	}

	var countsB CacheCounts
	_, err = RunCached(modB, 2, nil, t.TempDir(), "0", RunOptions{
		Cache:             true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		CacheCounts:       &countsB,
		runCachedGroupFn: func(pkg, cwd string, names []string, index int, scratchKey, durable, timeout string, baseEnv map[string]string, gitValues [][2]string, explicitScratch bool, edgeDigest, runPattern string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, string, error) {
			t.Fatal("runCachedGroupFn should not run when shared verdict hits across worktrees for non-tillr-* module")
			return nil, "", nil
		},
	})
	if err != nil || countsB.Hit != 1 || countsB.CachedGroups != 1 {
		t.Fatalf("modB RunCached: counts=%+v err=%v", countsB, err)
	}
}
