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
	pidsDir := filepath.Join(stateDir, "pids")
	if err := os.MkdirAll(pidsDir, 0o755); err != nil {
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

	// Supersession can kill a gate between publishing its PID and installing
	// a cleanup trap. Leave the PID files behind on purpose: only a live gate
	// or child at the next gate's entry constitutes overlap.
	newest := worktrees[len(worktrees)-1]
	gateBin := writeFakeRollingGate(t, stateDir, fmt.Sprintf(`
set -eu
state=%q
for marker in "$state"/pids/*; do
  [ -f "$marker" ] || continue
  pid=${marker##*/}
  if kill -0 "$pid" 2>/dev/null; then
    echo "overlap:$$ prior:$pid" >> "$state/overlap"
  fi
done
if [ "${PWD##*/}" != %q ]; then
  sleep 60 &
  : > "$state/pids/$$"
  : > "$state/pids/$!"
  : > "$state/${PWD##*/}.ready"
  wait
  exit 1
fi
printf '%%s\n' '%s'
`, stateDir, filepath.Base(newest), string(verdictJSON)))

	cfg := HeavyJudgeConfig{
		LaneRoot:    laneRoot,
		GateProgram: gateBin,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	unownedCtx := context.WithValue(ctx, HeavyUnownedKey{}, true)

	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for _, wt := range worktrees[:len(worktrees)-1] {
		done := make(chan struct{})
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(done)
			_, err := JudgeHeavy(unownedCtx, cfg, wt, "unit")
			if !heavyrun.IsHeavySuperseded(err) {
				t.Errorf("JudgeHeavy(%s) error = %v, want superseded", wt, err)
			}
		}()
		// Advance HEAD as soon as this gate and its child can be observed.
		ready := filepath.Join(stateDir, filepath.Base(wt)+".ready")
		for {
			if _, err := os.Stat(ready); err == nil {
				break
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
			select {
			case <-done:
				t.Fatalf("gate for %s exited before supersession", wt)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	checks, err := JudgeHeavy(unownedCtx, cfg, newest, "unit")
	if err != nil || len(checks) != 1 || checks[0].Result != "pass" {
		t.Errorf("JudgeHeavy(%s) = %+v, %v, want one passing check", newest, checks, err)
	}

	if overlap, err := os.ReadFile(overlapFile); err == nil {
		t.Fatalf("concurrent rolling check overlap detected:\n%s", overlap)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
