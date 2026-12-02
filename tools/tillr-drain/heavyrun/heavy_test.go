package heavyrun

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHeavyCoalescesLandingsAndHasOneWriter(t *testing.T) {
	root, base := heavyRepo(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var tips []string
	runner := heavyFixture(t, root, func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		tip := heavyGit(t, dir, "rev-parse", "HEAD")
		if branch := heavyGit(t, dir, "branch", "--show-current"); branch != "" {
			t.Errorf("not detached: %s", branch)
		}
		mu.Lock()
		tips = append(tips, tip)
		n := len(tips)
		mu.Unlock()
		if n == 1 {
			close(entered)
			<-release
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	})
	done := make(chan error, 1)
	go func() { _, err := runner.Run(context.Background()); done <- err }()
	<-entered
	other := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
		t.Error("second writer ran")
		return nil, nil
	})
	out, err := other.Run(context.Background())
	if err != nil || !out.Busy {
		t.Fatalf("second: %+v %v", out, err)
	}
	heavyCommit(t, root, "one")
	heavyCommit(t, root, "two")
	newest := heavyCommit(t, root, "three")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(tips) != 2 || tips[0] != base || tips[1] != newest {
		t.Fatalf("runs=%v", tips)
	}
	if green := heavyGit(t, root, "rev-parse", GreenRef); green != newest {
		t.Fatalf("green=%s", green)
	}
}
func TestHeavyRefusesRewrittenGreenAndCAS(t *testing.T) {
	root, base := heavyRepo(t)
	tip := heavyCommit(t, root, "new")
	heavyGit(t, root, "update-ref", GreenRef, base)
	runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
		heavyGit(t, root, "update-ref", GreenRef, tip)
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	})
	if _, err := runner.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "compare-and-swap") {
		t.Fatalf("CAS=%v", err)
	}
	heavyGit(t, root, "checkout", "--orphan", "other")
	alien := heavyCommit(t, root, "alien")
	heavyGit(t, root, "checkout", "main")
	heavyGit(t, root, "update-ref", GreenRef, alien)
	runner.Judge = func(context.Context, string, string) ([]HeavyCheck, error) {
		t.Error("rewritten pointer ran")
		return nil, nil
	}
	if _, err := runner.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "not an ancestor") {
		t.Fatalf("rewrite=%v", err)
	}
	status, err := ReadHeavyStatus(context.Background(), root, "")
	if err != nil || !strings.Contains(status.Detail, "not an ancestor") {
		t.Fatalf("status=%+v %v", status, err)
	}
}
func TestHeavyRebasedTrunkLeavesGreenUnchanged(t *testing.T) {
	t.Run("rebased during proof keeps green unchanged and records both tips", func(t *testing.T) {
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		provedTip := heavyCommit(t, root, "before-rebase")
		var rebasedTip string
		runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
			if rebasedTip == "" {
				// Simulate a host `git pull --rebase` while the proof runs:
				// move main onto a sibling history rooted at base so provedTip leaves the trunk.
				heavyGit(t, root, "reset", "--hard", base)
				heavyCommit(t, root, "remote-change")
				rebasedTip = heavyCommit(t, root, "replayed-change")
			}
			return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
		})
		out, err := runner.Run(context.Background())
		if err == nil {
			t.Fatalf("expected error when proved tip %s left trunk %s; out=%+v", provedTip, rebasedTip, out)
		}
		if !strings.Contains(err.Error(), provedTip) || !strings.Contains(err.Error(), rebasedTip) {
			t.Fatalf("error must name proved tip %s and trunk tip %s, got %q", provedTip, rebasedTip, err.Error())
		}
		if green := heavyGit(t, root, "rev-parse", GreenRef); green != base {
			t.Fatalf("refs/tillr/green = %s, want unchanged base %s", green, base)
		}
		if len(out.Runs) != 1 || out.Runs[0].Result != "unknown" || !strings.Contains(out.Runs[0].Detail, provedTip) || !strings.Contains(out.Runs[0].Detail, rebasedTip) {
			t.Fatalf("run must record proved tip %s and trunk tip %s: %+v", provedTip, rebasedTip, out.Runs)
		}
		dir, dirErr := HeavyDirectory(context.Background(), root)
		if dirErr != nil {
			t.Fatal(dirErr)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "green-"+provedTip+".json")); !os.IsNotExist(statErr) {
			t.Fatalf("green-%s.json should not be published for an off-trunk tip, statErr=%v", provedTip, statErr)
		}
		status, statusErr := ReadHeavyStatus(context.Background(), root, "")
		if statusErr != nil {
			t.Fatal(statusErr)
		}
		if status.GreenCommit != base {
			t.Fatalf("status.GreenCommit = %s, want %s", status.GreenCommit, base)
		}
		if !strings.Contains(status.Detail, provedTip) || !strings.Contains(status.Detail, rebasedTip) {
			t.Fatalf("status.Detail must name proved tip %s and trunk tip %s, got %q", provedTip, rebasedTip, status.Detail)
		}

		// A subsequent proof of the rebased trunk tip succeeds and advances refs/tillr/green as before.
		next, err := runner.Run(context.Background())
		if err != nil {
			t.Fatalf("follow-up proof of rebased tip failed: %v", err)
		}
		if len(next.Runs) != 1 || next.Runs[0].Result != "green" || next.Runs[0].TipSHA != rebasedTip {
			t.Fatalf("follow-up runs=%+v, want green at %s", next.Runs, rebasedTip)
		}
		if green := heavyGit(t, root, "rev-parse", GreenRef); green != rebasedTip {
			t.Fatalf("refs/tillr/green = %s, want rebased tip %s", green, rebasedTip)
		}
	})

	t.Run("tip still on trunk after fast-forward moves green as before", func(t *testing.T) {
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		firstTip := heavyCommit(t, root, "first")
		var secondTip string
		var greensAfterReport []string
		runner := heavyFixture(t, root, func(_ context.Context, dir, _ string) ([]HeavyCheck, error) {
			sha := heavyGit(t, dir, "rev-parse", "HEAD")
			if sha == firstTip && secondTip == "" {
				secondTip = heavyCommit(t, root, "second")
			}
			return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
		})
		runner.Report = func(HeavyRun) {
			greensAfterReport = append(greensAfterReport, heavyGit(t, root, "rev-parse", GreenRef))
		}
		out, err := runner.Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Runs) != 2 || out.Runs[0].Result != "green" || out.Runs[1].Result != "green" {
			t.Fatalf("runs=%+v", out.Runs)
		}
		if len(greensAfterReport) != 2 || greensAfterReport[0] != firstTip || greensAfterReport[1] != secondTip {
			t.Fatalf("greensAfterReport=%v, want [%s %s]", greensAfterReport, firstTip, secondTip)
		}
		if green := heavyGit(t, root, "rev-parse", GreenRef); green != secondTip {
			t.Fatalf("refs/tillr/green = %s, want %s", green, secondTip)
		}
	})
}
func TestHeavyOverrunIsReportedButGreen(t *testing.T) {
	root, tip := heavyRepo(t)
	var runner HeavyRunner
	runner = heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
		started := runner.Now()
		measured := runner.Now().Sub(started).Milliseconds()
		return []HeavyCheck{{CheckID: "unit", Result: "pass", DurationMS: measured, BudgetMS: 100}, {CheckID: "optional", Result: "not-owed"}}, nil
	})
	at := time.UnixMilli(0)
	runner.Now = func() time.Time { at = at.Add(125 * time.Millisecond); return at }
	out, err := runner.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out.Runs[0].Checks[0].OverBudgetMS != 25 {
		t.Fatalf("overrun=%+v", out)
	}
	status, err := ReadHeavyStatus(context.Background(), root, "")
	if err != nil || status.GreenCommit != tip || len(status.UnavailableChecks) != 1 || len(status.Overruns) != 1 {
		t.Fatalf("status=%+v %v", status, err)
	}
}

func TestHeavyRunnerDefaultRegistryLocksHoldLandAndRegistryLocks(t *testing.T) {
	root, _ := heavyRepo(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := scratchUnderDurable(t)
	script := fmt.Sprintf(`#!/usr/bin/env python3
import fcntl, os, sys
args=sys.argv[1:]
def assert_locked(name, action):
    try:
        with open(os.path.join(os.environ['TILLR_TEST_COMMON'],name),'r') as lock:
            fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
    except BlockingIOError:
        return
    except FileNotFoundError:
        pass
    sys.exit('registry command ran without '+name+': '+action)

if 'worktree' in args:
    action=args[args.index('worktree')+1]
    if action in ('add','remove','prune'):
        assert_locked('worktree-registry.lock',action)
        assert_locked('land.lock',action)
os.execv(%q,[%q]+args)
`, real, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_TEST_COMMON", filepath.Join(root, ".git"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner := heavyFixture(t, root, func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		lock, err := land.OpenLock(filepath.Join(root, ".git", "land.lock"))
		if err != nil {
			return nil, err
		}
		bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := lock.Acquire(bounded, 0); err != nil {
			return nil, err
		}
		lock.Release()
		return []HeavyCheck{{CheckID: "fixture", Result: "pass"}}, nil
	})
	if _, err := runner.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHeavyRunnerReplayWithoutNowOrLock(t *testing.T) {
	root, tip := heavyRepo(t)
	called := false
	runner := HeavyRunner{
		Root:  root,
		Work:  filepath.Join(scratchUnderDurable(t), "worktree-replay"),
		Trunk: "refs/heads/main",
		Judge: func(_ context.Context, _ string, only string) ([]HeavyCheck, error) {
			called = true
			if only != "unit" {
				t.Fatalf("only = %q, want unit", only)
			}
			return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
		},
	}
	red, err := runner.Replay(context.Background(), tip, "unit", "revert-check")
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if red {
		t.Fatalf("red = true, want false")
	}
	if !called {
		t.Fatal("Judge was not called")
	}
}

func TestHeavyUnavailableFailsRedWithoutAdvancingGreen(t *testing.T) {
	root, tip := heavyRepo(t)
	runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
		return []HeavyCheck{
			{CheckID: "unit", Result: "pass"},
			{CheckID: "landing-only", Result: "not-owed"},
			{CheckID: "missing-tool", Result: "unavailable", Detail: "tool missing"},
		}, nil
	})
	out, err := runner.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Runs) != 1 || out.Runs[0].Result != "red" {
		t.Fatalf("run result = %+v, want red", out.Runs)
	}
	if _, err := exec.Command("git", "-C", root, "rev-parse", "--verify", GreenRef).CombinedOutput(); err == nil {
		t.Fatalf("%s advanced on unavailable check (tip=%s)", GreenRef, tip)
	}
	status, err := ReadHeavyStatus(context.Background(), root, "")
	if err != nil {
		t.Fatal(err)
	}
	if status.GreenCommit != "" || len(status.FailingChecks) != 1 || status.FailingChecks[0].CheckID != "missing-tool" || len(status.UnavailableChecks) != 1 || status.UnavailableChecks[0].CheckID != "landing-only" {
		t.Fatalf("status = %+v", status)
	}
}

func TestHeavyRunnerFilesFixerImmediatelyOnCheckCompletion(t *testing.T) {
	root, _ := heavyRepo(t)
	lintFailed := HeavyCheck{CheckID: "lint-ci", Result: "fail", Detail: "unused import"}
	testPassed := HeavyCheck{CheckID: "test-fast", Result: "pass"}

	var fixMu sync.Mutex
	var fixed [][]HeavyCheck
	earlySeen := make(chan struct{})
	var closeOnce sync.Once

	runner := heavyFixture(t, root, func(ctx context.Context, _, only string) ([]HeavyCheck, error) {
		if only != "" {
			return nil, fmt.Errorf("unexpected single-check call %q", only)
		}
		HeavyCheckEnded(ctx, lintFailed)
		const hangGuard = 5 * time.Minute
		select {
		case <-earlySeen:
		case <-time.After(hangGuard):
			t.Fatal("Fix was not called immediately after lint-ci exited red")
		}
		HeavyCheckEnded(ctx, testPassed)
		return []HeavyCheck{lintFailed, testPassed}, nil
	})
	runner.Fix = func(_ context.Context, _ string, checks []HeavyCheck) error {
		fixMu.Lock()
		fixed = append(fixed, append([]HeavyCheck(nil), checks...))
		fixMu.Unlock()
		closeOnce.Do(func() { close(earlySeen) })
		return nil
	}

	out, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(out.Runs) != 1 || out.Runs[0].Result != "red" {
		t.Fatalf("runs = %+v, want 1 red run", out.Runs)
	}
	fixMu.Lock()
	defer fixMu.Unlock()
	if len(fixed) != 1 || len(fixed[0]) != 1 || fixed[0][0].CheckID != "lint-ci" {
		t.Fatalf("Fix calls = %+v, want exactly 1 early call for lint-ci", fixed)
	}
}

func TestHeavyRunnerColdStartNeverGreenProgressAndStatus(t *testing.T) {
	root, tip := heavyRepo(t)
	storePath := filepath.Join(t.TempDir(), "state.db")

	// Seed an open fixer-main-* item to verify FixerID is reported when active.
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	fixerID := "fixer-main-" + ShortSHA(tip)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, rank, updated_at) VALUES(?, 'fix broken trunk', 'in-queue', 1, 1000)`, fixerID)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	lintCheck := HeavyCheck{CheckID: "lint-ci", Result: "fail", Detail: "lint failed: unused var"}
	runner := heavyFixture(t, root, func(ctx context.Context, _, _ string) ([]HeavyCheck, error) {
		HeavyStoreWholeStepCheck(ctx, lintCheck)
		HeavyCheckEnded(ctx, lintCheck)
		return []HeavyCheck{lintCheck}, nil
	})
	runner.Store = storePath

	out, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(out.Runs) != 1 || out.Runs[0].Result != "red" {
		t.Fatalf("runs = %+v, want 1 red run", out.Runs)
	}

	facts := readHeavyProgressFacts(t, storePath)
	if len(facts) != 3 {
		t.Fatalf("facts = %+v, want 3 (started, progress, ended)", facts)
	}
	if facts[1].Phase != "progress" || facts[1].CheckID != "lint-ci" || facts[1].Outcome != "fail" ||
		facts[1].FailureSummary != "lint failed: unused var" || facts[1].FixerID != fixerID {
		t.Fatalf("progress fact = %+v", facts[1])
	}
	if facts[2].Phase != "ended" || facts[2].Outcome != "red" || facts[2].FailingChecks != "lint-ci" ||
		!strings.Contains(facts[2].FailureSummary, "lint failed: unused var") || facts[2].FixerID != fixerID {
		t.Fatalf("ended fact = %+v", facts[2])
	}

	status, err := ReadHeavyStatus(context.Background(), root, storePath)
	if err != nil {
		t.Fatal(err)
	}
	line := heavy.UnprovedLine(status, time.Now())
	for _, want := range []string{"green none", "failing: lint-ci", "lint failed: unused var", "fixer: none"} {
		if !strings.Contains(line, want) {
			t.Fatalf("UnprovedLine %q missing %q", line, want)
		}
	}
}
