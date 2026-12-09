package gatespans

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
)

func initRollingGateTestRepo(t *testing.T) (string, []string) {
	t.Helper()
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")

	checksDir := filepath.Join(repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	decl := `{"id":"unit","label":"unit","scope":"tree","tier":"heavy","timeout_ms":60000,"command":["true"]}`
	if err := os.WriteFile(filepath.Join(checksDir, "unit.json"), []byte(decl), 0o644); err != nil {
		t.Fatal(err)
	}
	var shas []string
	for i := 0; i < 4; i++ {
		if err := os.WriteFile(filepath.Join(repo, "step.txt"), []byte(fmt.Sprintf("step-%d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit("add", ".")
		runGit("commit", "-m", fmt.Sprintf("commit %d", i))
		shas = append(shas, runGit("rev-parse", "HEAD"))
	}
	return repo, shas
}

func addDetachedWorktree(t *testing.T, repo, dst, sha string) {
	t.Helper()
	cmd := exec.Command("git", "-C", repo, "worktree", "add", "--detach", dst, sha)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add %s %s: %v\n%s", dst, sha, err, string(out))
	}
}

func writeFakeRollingGate(t *testing.T, dir string, script string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-tillr-gate")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestJudgeHeavySupersedesOlderRollingSHAAndBoundsConcurrency(t *testing.T) {
	repo, shas := initRollingGateTestRepo(t)
	oldSHA, newSHA := shas[0], shas[1]

	laneRoot := t.TempDir()
	oldWT := filepath.Join(laneRoot, ".rolling", "wt-old")
	newWT := filepath.Join(laneRoot, ".rolling", "wt-new")
	addDetachedWorktree(t, repo, oldWT, oldSHA)
	addDetachedWorktree(t, repo, newWT, newSHA)

	stateDir := t.TempDir()
	oldStarted := filepath.Join(stateDir, "old.started")
	oldChildPID := filepath.Join(stateDir, "old.child.pid")
	activeDir := filepath.Join(stateDir, "active")
	if err := os.MkdirAll(activeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	overlapFile := filepath.Join(stateDir, "overlap")

	verdictJSON, err := json.Marshal(map[string]any{
		"kind": "gate.verdict",
		"payload": map[string]any{
			"result": "pass",
			"checks": []map[string]any{
				{"check_id": "unit", "result": "pass", "duration_ms": 5},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	gateBin := writeFakeRollingGate(t, stateDir, fmt.Sprintf(`
rev=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "--head" ]; then rev="$arg"; fi
  prev="$arg"
done
# Detect concurrent execution of the same rolling check.
if [ "$(ls -A %q 2>/dev/null | wc -l)" -gt 0 ]; then
  echo "overlap:$rev" >> %q
fi
marker=%q/"$$"
touch "$marker"
trap 'rm -f "$marker"; exit 143' TERM INT
if [ "$rev" = %q ]; then
  sleep 60 &
  echo $! > %q
  touch %q
  wait
  rm -f "$marker"
  exit 0
fi
rm -f "$marker"
printf '%%s\n' '%s'
`, activeDir, overlapFile, activeDir, oldSHA, oldChildPID, oldStarted, string(verdictJSON)))

	cfg := HeavyJudgeConfig{
		LaneRoot:    laneRoot,
		GateProgram: gateBin,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	unownedCtx := context.WithValue(ctx, HeavyUnownedKey{}, true)

	oldErrCh := make(chan error, 1)
	go func() {
		_, err := JudgeHeavy(unownedCtx, cfg, oldWT, "unit")
		oldErrCh <- err
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(oldStarted); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for oldSHA rolling gate to start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Now start a newer rolling check for the same check ID at newSHA.
	checks, err := JudgeHeavy(unownedCtx, cfg, newWT, "unit")
	if err != nil {
		t.Fatalf("JudgeHeavy(newSHA) error: %v", err)
	}
	if len(checks) != 1 || checks[0].CheckID != "unit" || checks[0].Result != "pass" {
		t.Fatalf("JudgeHeavy(newSHA) = %+v, want single passing unit check", checks)
	}

	select {
	case oldErr := <-oldErrCh:
		if !heavyrun.IsHeavySuperseded(oldErr) {
			t.Fatalf("JudgeHeavy(oldSHA) err = %v, want IsHeavySuperseded", oldErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for superseded oldSHA rolling run to exit")
	}

	if overlap, err := os.ReadFile(overlapFile); err == nil && len(overlap) > 0 {
		t.Fatalf("concurrent rolling check overlap detected: %s", string(overlap))
	}

	if rawPID, err := os.ReadFile(oldChildPID); err == nil {
		if pid, parseErr := strconv.Atoi(strings.TrimSpace(string(rawPID))); parseErr == nil && pid > 0 {
			if sigErr := syscall.Kill(pid, 0); sigErr == nil {
				t.Fatalf("superseded oldSHA child pid %d still alive", pid)
			}
		}
	}
}

func TestJudgeHeavyBoundsConcurrencyUnderRapidHEADAdvances(t *testing.T) {
	repo, shas := initRollingGateTestRepo(t)
	laneRoot := t.TempDir()
	worktrees := make([]string, len(shas))
	for i, sha := range shas {
		wt := filepath.Join(laneRoot, ".rolling", fmt.Sprintf("wt-%d", i))
		addDetachedWorktree(t, repo, wt, sha)
		worktrees[i] = wt
	}

	stateDir := t.TempDir()
	activeDir := filepath.Join(stateDir, "active")
	if err := os.MkdirAll(activeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	overlapFile := filepath.Join(stateDir, "overlap")

	verdictJSON, err := json.Marshal(map[string]any{
		"kind": "gate.verdict",
		"payload": map[string]any{
			"result": "pass",
			"checks": []map[string]any{
				{"check_id": "unit", "result": "pass", "duration_ms": 5},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	gateBin := writeFakeRollingGate(t, stateDir, fmt.Sprintf(`
if [ "$(ls -A %q 2>/dev/null | wc -l)" -gt 0 ]; then
  echo "overlap:$$" >> %q
fi
marker=%q/"$$"
touch "$marker"
trap 'rm -f "$marker"; exit 143' TERM INT
sleep 0.15
rm -f "$marker"
printf '%%s\n' '%s'
`, activeDir, overlapFile, activeDir, string(verdictJSON)))

	cfg := HeavyJudgeConfig{
		LaneRoot:    laneRoot,
		GateProgram: gateBin,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	unownedCtx := context.WithValue(ctx, HeavyUnownedKey{}, true)

	var wg sync.WaitGroup
	var passed atomic.Int32
	var superseded atomic.Int32
	for _, wt := range worktrees {
		wg.Add(1)
		go func(dir string) {
			defer wg.Done()
			checks, err := JudgeHeavy(unownedCtx, cfg, dir, "unit")
			if err != nil {
				if heavyrun.IsHeavySuperseded(err) {
					superseded.Add(1)
					return
				}
				t.Errorf("unexpected error for %s: %v", dir, err)
				return
			}
			if len(checks) == 1 && checks[0].Result == "pass" {
				passed.Add(1)
			}
		}(wt)
		time.Sleep(25 * time.Millisecond)
	}
	wg.Wait()

	if overlap, err := os.ReadFile(overlapFile); err == nil && len(overlap) > 0 {
		t.Fatalf("concurrent rolling check overlap detected:\n%s", string(overlap))
	}
	if passed.Load() == 0 {
		t.Fatalf("expected at least the newest rolling check to pass (passed=%d superseded=%d)", passed.Load(), superseded.Load())
	}
	if superseded.Load() == 0 {
		t.Fatalf("expected earlier rolling checks to be superseded (passed=%d superseded=%d)", passed.Load(), superseded.Load())
	}
}
