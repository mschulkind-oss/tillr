package goaffected_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr-gate/internal/testverdicts"
)

func setupSharedVerdictFixtureRepo(t *testing.T) (string, *goaffected.Graph, *goaffected.Selection) {
	t.Helper()
	repo := t.TempDir()
	writeFiles(t, repo, map[string]string{
		".tillr.toml":                        "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n",
		"tools/gate/disabled-tests.json":     "{\"version\":1,\"disabled\":[]}\n",
		"tools/gate/go-test-edges.json":      "{}\n",
		"tools/go-test-durations.json":       "{}\n",
		"tools/tillr-sample/go.mod":          "module github.com/mschulkind-oss/tillr-sample\n\ngo 1.24\n",
		"tools/tillr-sample/pkg/pkg.go":      "package pkg\n\nfunc Value() int { return 1 }\n",
		"tools/tillr-sample/pkg/pkg_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) { if Value() != 1 { t.Fatal(\"bad\") } }\n",
	})
	graph, err := goaffected.LoadTillrGraph(repo, nil)
	if err != nil {
		t.Fatalf("LoadTillrGraph: %v", err)
	}
	sel, err := goaffected.SelectAffectedPackages(repo, []string{"tools/tillr-sample/pkg/pkg.go"}, nil, graph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages: %v", err)
	}
	if len(sel.Selected) != 1 {
		t.Fatalf("selected = %d, want 1", len(sel.Selected))
	}
	return repo, graph, sel
}

func TestSharedVerdictStoreAcrossWorktreesAndGuards(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	repoA, graphA, selA := setupSharedVerdictFixtureRepo(t)
	repoB, graphB, selB := setupSharedVerdictFixtureRepo(t)
	tvDir := t.TempDir()

	// 1. Landlock inactive -> never writes or reuses shared verdicts.
	calls := 0
	passCmd := func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
		calls++
		return 0, "{\"Action\":\"pass\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\"}\n", nil
	}
	rc, _, _, err := goaffected.RunSelectedTests(repoA, selA, goaffected.RunOptions{
		Graph:             graphA,
		DisableProgress:   true,
		Landlock:          true,
		LandlockAvailable: func() bool { return false },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		RunCommand:        passCmd,
	})
	if err != nil || rc != 0 || calls != 1 {
		t.Fatalf("no-landlock run: rc=%d calls=%d err=%v", rc, calls, err)
	}
	if entries, _ := os.ReadDir(tvDir); len(entries) != 0 {
		t.Fatalf("expected empty tvDir when Landlock inactive, got %d entries", len(entries))
	}

	// 2. TILLR_RUN_ID set -> skips store writes (D-ER9, OQ-ER1).
	t.Setenv("TILLR_RUN_ID", "run-worker-1")
	rc, _, _, err = goaffected.RunSelectedTests(repoA, selA, goaffected.RunOptions{
		Graph:             graphA,
		DisableProgress:   true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		RunCommand:        passCmd,
	})
	if err != nil || rc != 0 || calls != 2 {
		t.Fatalf("worker run: rc=%d calls=%d err=%v", rc, calls, err)
	}
	if entries, _ := os.ReadDir(tvDir); len(entries) != 0 {
		t.Fatalf("expected empty tvDir when TILLR_RUN_ID set, got %d entries", len(entries))
	}

	// 3. Landlock active + TILLR_RUN_ID unset -> populates shared store from repoA.
	t.Setenv("TILLR_RUN_ID", "")
	rc, _, _, err = goaffected.RunSelectedTests(repoA, selA, goaffected.RunOptions{
		Graph:             graphA,
		DisableProgress:   true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		RunCommand:        passCmd,
	})
	if err != nil || rc != 0 || calls != 3 {
		t.Fatalf("populate run: rc=%d calls=%d err=%v", rc, calls, err)
	}
	entries, _ := os.ReadDir(tvDir)
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), ".pass.json") {
		t.Fatalf("expected 1 .pass.json in tvDir, got %v", entries)
	}

	// 4. Distinct worktree repoB reuses the pass verdict without running RunCommand.
	rc, _, evB, err := goaffected.RunSelectedTests(repoB, selB, goaffected.RunOptions{
		Graph:             graphB,
		DisableProgress:   true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		RunCommand: func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
			t.Fatal("RunCommand should not be called when shared verdict hits across worktrees")
			return 1, "", nil
		},
	})
	if err != nil || rc != 0 || len(evB.Packages) != 1 || !evB.Packages[0].Cached {
		t.Fatalf("cross-worktree reuse: rc=%d ev=%+v err=%v", rc, evB, err)
	}

	// 5. Forget tombstone invalidates the key so the next run re-executes.
	key := strings.TrimSuffix(entries[0].Name(), ".pass.json")
	if err := testverdicts.OpenDir(tvDir).Forget(key); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	rc, _, _, err = goaffected.RunSelectedTests(repoB, selB, goaffected.RunOptions{
		Graph:             graphB,
		DisableProgress:   true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		RunCommand:        passCmd,
	})
	if err != nil || rc != 0 || calls != 4 {
		t.Fatalf("post-forget run: rc=%d calls=%d err=%v", rc, calls, err)
	}
}

func TestSharedVerdictContradictionDisabling(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	repo, graph, sel := setupSharedVerdictFixtureRepo(t)
	tvDir := t.TempDir()
	edges, err := goaffected.LoadEdges(repo)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	dig := goaffected.ComputePackageVerdictDigest(repo, "github.com/mschulkind-oss/tillr-sample/pkg", graph, edges, nil, nil)
	ukey := testverdicts.UnitKey(dig, "")
	if ukey == "" {
		t.Fatal("empty unit key")
	}
	// Seed a prior pass on the identical unit key, then make the test fail.
	if err := testverdicts.OpenDir(tvDir).RecordPass(ukey, testverdicts.Verdict{
		Package:  "github.com/mschulkind-oss/tillr-sample/pkg",
		Landlock: true,
	}); err != nil {
		t.Fatalf("RecordPass: %v", err)
	}

	// Write a tombstone-free fail directly via RunSelectedTests? Note: RunSelectedTests skips
	// when HasReusablePass is true; contradiction occurs when a pass exists alongside a fail
	// (e.g. concurrent runner or uncached run) or when RecordFail is triggered.
	// Simulate a concurrent pass+fail by removing the pass? No: seed pass AFTER HasReusablePass
	// is checked, i.e. inside RunCommand!
	disableOut := filepath.Join(t.TempDir(), "disabled.json")
	if err := os.Remove(filepath.Join(tvDir, ukey+".pass.json")); err != nil {
		t.Fatal(err)
	}

	rc, out, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Graph:             graph,
		DisableProgress:   true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		DisableFailedOut:  disableOut,
		RunCommand: func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
			// Concurrent writer records a pass on the identical unit key before this run fails.
			_ = testverdicts.OpenDir(tvDir).RecordPass(ukey, testverdicts.Verdict{
				Package:  "github.com/mschulkind-oss/tillr-sample/pkg",
				Landlock: true,
			})
			return 1, "{\"Action\":\"fail\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\",\"Test\":\"TestValue\"}\n" +
				"{\"Action\":\"fail\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\"}\n", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests: %v", err)
	}
	if rc != 0 {
		t.Fatalf("rc = %d, want 0 (contradiction-disabled under D-GR21); out:\n%s", rc, out)
	}
	if !strings.Contains(out, "contradiction disabled go-test:tools/tillr-sample:github.com/mschulkind-oss/tillr-sample/pkg:TestValue") {
		t.Fatalf("missing contradiction notice in output:\n%s", out)
	}
	rawDisabled, err := os.ReadFile(disableOut)
	if err != nil {
		t.Fatalf("read DisableFailedOut: %v", err)
	}
	var entries []struct {
		Selector string `json:"selector"`
	}
	if err := json.Unmarshal(rawDisabled, &entries); err != nil || len(entries) != 1 ||
		entries[0].Selector != "go-test:tools/tillr-sample:github.com/mschulkind-oss/tillr-sample/pkg:TestValue" {
		t.Fatalf("unexpected DisableFailedOut: %s (%v)", rawDisabled, err)
	}
	// Subsequent run must NOT reuse the contradicted pass.
	if ok, _, _ := testverdicts.OpenDir(tvDir).HasReusablePass(ukey); ok {
		t.Fatal("HasReusablePass = true on contradicted unit key, want false")
	}

	// Without DisableFailedOut (a landing gate or replay) the contradiction is published to the
	// store's outbox for the drain to disable and repair (D-GR21), and the run does not block.
	if err := testverdicts.OpenDir(tvDir).Forget(ukey); err != nil {
		t.Fatal(err)
	}
	rcNoDisable, outNoDisable, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Graph:             graph,
		DisableProgress:   true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		DisableFailedOut:  "",
		RunCommand: func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
			_ = testverdicts.OpenDir(tvDir).RecordPass(ukey, testverdicts.Verdict{
				Package:  "github.com/mschulkind-oss/tillr-sample/pkg",
				Landlock: true,
			})
			return 1, "{\"Action\":\"fail\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\",\"Test\":\"TestValue\"}\n" +
				"{\"Action\":\"fail\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\"}\n", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests without DisableFailedOut: %v", err)
	}
	if rcNoDisable != 0 {
		t.Fatalf("rc = %d without DisableFailedOut, want 0 (published contradiction); out:\n%s", rcNoDisable, outNoDisable)
	}
	rawBox, err := os.ReadFile(filepath.Join(tvDir, ukey+"."+testverdicts.ContradictionSuffix+".json"))
	if err != nil {
		t.Fatalf("contradiction outbox record missing: %v", err)
	}
	if !strings.Contains(string(rawBox), "go-test:tools/tillr-sample:github.com/mschulkind-oss/tillr-sample/pkg:TestValue") {
		t.Fatalf("outbox record lacks the selector: %s", rawBox)
	}
	if ok, _, _ := testverdicts.OpenDir(tvDir).HasReusablePass(ukey); ok {
		t.Fatal("HasReusablePass = true after contradiction without DisableFailedOut, want false")
	}
}

func TestNarrowedShardedSubsetUsesPerBucketUnitKeysAndSubtestPattern(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "")
	repo := t.TempDir()
	writeFiles(t, repo, map[string]string{
		".tillr.toml":                        "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n",
		"tools/gate/disabled-tests.json":     "{\"version\":1,\"disabled\":[]}\n",
		"tools/gate/go-test-edges.json":      "{}\n",
		"tools/go-test-durations.json":       "{\"github.com/mschulkind-oss/tillr-sample/pkg\":{\"TestA\":20,\"TestB\":20}}\n",
		"tools/tillr-sample/go.mod":          "module github.com/mschulkind-oss/tillr-sample\n\ngo 1.24\n",
		"tools/tillr-sample/pkg/pkg.go":      "package pkg\n\nfunc Value() int { return 1 }\n",
		"tools/tillr-sample/pkg/pkg_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\nfunc TestB(t *testing.T) {}\n",
	})
	graph, err := goaffected.LoadTillrGraph(repo, nil)
	if err != nil {
		t.Fatalf("LoadTillrGraph: %v", err)
	}
	tvDir := t.TempDir()
	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{{
			ImportPath:    "github.com/mschulkind-oss/tillr-sample/pkg",
			Module:        "tools/tillr-sample",
			DirRel:        "tools/tillr-sample/pkg",
			TestFiles:     []string{"pkg_test.go"},
			SelectedTests: []string{"TestA", "TestB"},
		}},
	}

	// TestA passes in shard 0, TestB fails deterministically in shard 1 -> must NOT
	// trigger contradiction disabling across disjoint buckets (rc must be 1, not 0).
	rc, _, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		Graph:             graph,
		DisableProgress:   true,
		Landlock:          true,
		LandlockAvailable: func() bool { return true },
		SharedVerdicts:    true,
		TestVerdictsDir:   tvDir,
		RunCommand: func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
			joined := strings.Join(cmd, " ")
			if strings.Contains(joined, "TestA") {
				return 0, "{\"Action\":\"pass\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\"}\n", nil
			}
			return 1, "{\"Action\":\"fail\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\",\"Test\":\"TestB\"}\n" +
				"{\"Action\":\"fail\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\"}\n", nil
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests: %v", err)
	}
	if rc == 0 {
		t.Fatal("rc = 0 when shard TestB failed deterministically, want non-zero")
	}

	// Verify subtest SelectedTests ("Parent/Sub") uses per-segment ^Parent$/^Sub$ -run pattern.
	var gotPatterns []string
	subSel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{{
			ImportPath:    "github.com/mschulkind-oss/tillr-sample/pkg",
			Module:        "tools/tillr-sample",
			DirRel:        "tools/tillr-sample/pkg",
			TestFiles:     []string{"pkg_test.go"},
			SelectedTests: []string{"TestParent/sub case"},
		}},
	}
	rc, _, _, err = goaffected.RunSelectedTests(repo, subSel, goaffected.RunOptions{
		Graph:           graph,
		DisableProgress: true,
		RunCommand: func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
			for i := 0; i+1 < len(cmd); i++ {
				if cmd[i] == "-run" {
					gotPatterns = append(gotPatterns, cmd[i+1])
				}
			}
			return 0, "{\"Action\":\"pass\",\"Package\":\"github.com/mschulkind-oss/tillr-sample/pkg\"}\n", nil
		},
	})
	if err != nil || rc != 0 {
		t.Fatalf("subtest run: rc=%d err=%v", rc, err)
	}
	if len(gotPatterns) != 1 || gotPatterns[0] != "^TestParent$/^sub case$" {
		t.Fatalf("subtest -run patterns = %v, want [^TestParent$/^sub case$]", gotPatterns)
	}
}
