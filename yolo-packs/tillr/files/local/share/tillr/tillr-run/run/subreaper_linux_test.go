//go:build linux

package run

import (
	"context"
	"errors"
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

	"github.com/mschulkind-oss/tillr/store"
)

func waitForPIDReaped(pid, workerPGID int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		state, ppid, pgid, _, err := readProcStat(pid)
		if processGone(err) {
			return nil
		}
		// Adoption changes PPID, but the worker's group survives both forks.
		if err == nil && pgid != workerPGID {
			// The PID was recycled outside the worker's group.
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("pid %d still present after %s (state=%q ppid=%d err=%v)", pid, timeout, state, ppid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func countSelfZombies(t *testing.T) []int {
	t.Helper()
	selfPID := os.Getpid()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatalf("reading /proc: %v", err)
	}
	var zombies []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 1 || pid == selfPID {
			continue
		}
		state, ppid, _, _, err := readProcStat(pid)
		if err == nil && state == "Z" && ppid == selfPID {
			zombies = append(zombies, pid)
		}
	}
	return zombies
}

func TestSubreaperReapsOrphanGrandchildWhileDirectCmdWaitKeepsExitCode(t *testing.T) {
	if err := setChildSubreaper(); err != nil {
		t.Fatalf("setChildSubreaper: %v", err)
	}

	dir := t.TempDir()
	adoptFile := filepath.Join(dir, "adopt-last")
	stopFile := filepath.Join(dir, "worker.stop")

	// Worker double-forks 8 short-lived orphaned grandchildren that write their
	// real PIDs to separate files and exit while the worker stays alive.
	workerScript := `
set -eu
dir="$1"
adopt="$2"
stop="$3"
i=0
while [ "$i" -lt 8 ]; do
	(
		/bin/sh -c '
			echo "$$" > "$1/orphan-$2.pid"
			# Keep the last child alive until its parent has exited.
			if [ "$2" -eq 7 ]; then
				while [ -d "$1" ] && [ ! -f "$1/orphans.ready" ]; do sleep 0.01; done
			fi
			sleep 0.05
			exit 0
		' orphan "$dir" "$i" </dev/null >/dev/null 2>&1 &
		# Hold the last parent until the test observes its child's PID.
		if [ "$i" -eq 7 ]; then
			while [ ! -f "$adopt" ] && [ ! -f "$stop" ]; do
				sleep 0.01
			done
		fi
		exit 0
	)
	i=$((i + 1))
done
touch "$dir/orphans.ready"
while [ ! -f "$stop" ]; do
	sleep 0.02
done
exit 19
`
	worker := exec.Command("/bin/sh", "-c", workerScript, "worker", dir, adoptFile, stopFile)
	worker.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	preExisting := snapshotSelfChildren()
	releaseWorker, err := startSubreaperCmd(worker, preExisting)
	if err != nil {
		t.Fatalf("startSubreaperCmd(worker): %v", err)
	}
	defer func() {
		_ = os.WriteFile(stopFile, []byte("1"), 0o600)
		_ = worker.Wait()
		releaseWorker()
	}()

	// Run concurrent direct exec.Command children (both plain and Setpgid-protected)
	// while the subreaper is actively reaping orphaned grandchildren.
	var wg sync.WaitGroup
	errCh := make(chan error, 12)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			wantCode := 40 + idx
			cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("sleep 0.05; exit %d", wantCode))
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				errCh <- fmt.Errorf("direct cmd %d: want ExitError(%d), got %v", idx, wantCode, err)
				return
			}
			if got := exitErr.ExitCode(); got != wantCode {
				errCh <- fmt.Errorf("direct cmd %d: exit code %d, want %d", idx, got, wantCode)
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			wantCode := 60 + idx
			cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("sleep 0.05; exit %d", wantCode))
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			rel, startErr := startSubreaperCmd(cmd, nil)
			if startErr != nil {
				errCh <- fmt.Errorf("protected cmd %d start: %v", idx, startErr)
				return
			}
			waitErr := cmd.Wait()
			rel()
			var exitErr *exec.ExitError
			if !errors.As(waitErr, &exitErr) {
				errCh <- fmt.Errorf("protected cmd %d: want ExitError(%d), got %v", idx, wantCode, waitErr)
				return
			}
			if got := exitErr.ExitCode(); got != wantCode {
				errCh <- fmt.Errorf("protected cmd %d: exit code %d, want %d", idx, got, wantCode)
			}
		}(i)
	}

	// Wait for all 8 orphan PID files to be written while worker is still running.
	var orphanPIDs []int
	deadline := time.Now().Add(2 * time.Second)
	for {
		orphanPIDs = orphanPIDs[:0]
		allWritten := true
		for i := 0; i < 8; i++ {
			raw, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("orphan-%d.pid", i)))
			if err != nil || strings.TrimSpace(string(raw)) == "" {
				allWritten = false
				break
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				allWritten = false
				break
			}
			orphanPIDs = append(orphanPIDs, pid)
		}
		if allWritten {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("timed out waiting for 8 orphan pid files (got %d)", len(orphanPIDs))
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A PID file can appear before the intermediate parent exits. The last
	// grandchild is still live and must not be mistaken for a recycled PID.
	if err := waitForPIDReaped(orphanPIDs[7], worker.Process.Pid, 0); err == nil {
		t.Errorf("grandchild %d reported reaped before adoption", orphanPIDs[7])
	}
	if err := os.WriteFile(adoptFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Every orphaned grandchild must be reaped within <1s WHILE the worker is still alive.
	for _, pid := range orphanPIDs {
		if err := waitForPIDReaped(pid, worker.Process.Pid, 900*time.Millisecond); err != nil {
			t.Fatalf("orphan grandchild not reaped while worker alive: %v", err)
		}
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	if zombies := countSelfZombies(t); len(zombies) > 0 {
		t.Fatalf("leftover zombie children of subreaper: %v", zombies)
	}

	// Now let the worker exit and confirm its exact exit code is preserved.
	if err := os.WriteFile(stopFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitErr := worker.Wait()
	releaseWorker()
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 19 {
		t.Fatalf("worker wait: got %v, want exit code 19", waitErr)
	}
}

func TestSubreaperReapsOrphanGrandchildrenDuringExec(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	zombiesAfterFile := filepath.Join(dir, "zombies-during-run.txt")
	// Spawn 10 double-forked grandchildren that exit quickly, then wait 300ms and
	// count any zombie children of PID 1 (when confined in a PID namespace) or of
	// our runner parent before exiting.
	script := `
set -eu
out="$1"
i=0
while [ "$i" -lt 10 ]; do
	(
		(
			sleep 0.02
			exit 0
		) </dev/null >/dev/null 2>&1 &
		exit 0
	)
	i=$((i + 1))
done
sleep 0.4
z=0
for stat in /proc/[0-9]*/stat; do
	[ -r "$stat" ] || continue
	state=$(sed -E 's/^[0-9]+ \([^)]*\) ([^ ]+) .*/\1/' "$stat" 2>/dev/null || true)
	if [ "$state" = "Z" ]; then
		z=$((z + 1))
	fi
done
echo "$z" > "$out"
`
	directDone := make(chan error, 1)
	go func() {
		cmd := exec.Command("/bin/sh", "-c", "sleep 0.15; exit 42")
		err := cmd.Run()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
			directDone <- fmt.Errorf("concurrent direct exec.Command: got %v, want exit code 42", err)
			return
		}
		directDone <- nil
	}()

	req := Request{
		RunID:      "subreaper-zombie-during-exec",
		Backend:    "command",
		Command:    []string{"/bin/sh", "-c", script, "worker", zombiesAfterFile},
		WorkingDir: WorktreeDir,
	}
	_, err = Exec(context.Background(), st, req, ExecOptions{
		LaneRoot: filepath.Join(dir, "lanes"),
		Now:      time.Now(),
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if err := <-directDone; err != nil {
		t.Fatal(err)
	}
	if laneNSUnavailable() == nil {
		// In a private PID namespace, /proc only contains this run's processes, so
		// zero zombies in /proc proves PID 1 (superviseNSTarget) reaped all 10 orphans.
		raw, err := os.ReadFile(zombiesAfterFile)
		if err != nil {
			t.Fatalf("reading %s: %v", zombiesAfterFile, err)
		}
		if got := strings.TrimSpace(string(raw)); got != "0" {
			t.Fatalf("zombies remaining inside PID namespace during run: %s, want 0", got)
		}
	}
	if zombies := countSelfZombies(t); len(zombies) > 0 {
		t.Fatalf("leftover zombie children after Exec: %v", zombies)
	}
}
