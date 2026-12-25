//go:build linux

package run

import (
	"bufio"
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
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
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
		<-poll.C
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
	// PR_SET_CHILD_SUBREAPER and the final zombie census are process-wide.
	// Another test's child can be awaiting cmd.Wait even when all ours are gone.
	if os.Getenv("GO_WANT_ISOLATED_SUBREAPER") != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSubreaperReapsOrphanGrandchildWhileDirectCmdWaitKeepsExitCode$")
		cmd.Env = append(os.Environ(), "GO_WANT_ISOLATED_SUBREAPER=1")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("isolated subreaper: %v", err)
		}
		return
	}
	if err := setChildSubreaper(); err != nil {
		t.Fatalf("setChildSubreaper: %v", err)
	}

	// EOF releases the orphans and concurrent direct children together. Use
	// shell builtins only so no extra sleep processes can outlive a parent.
	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer release.Close()
	const workerScript = `
set -eu
i=0
while [ "$i" -lt 8 ]; do
	(
		(read -r line <&3 || :) >/dev/null &
		echo "$!"
		if [ "$i" -eq 7 ]; then read -r adopt; fi
	)
	i=$((i + 1))
done
echo adopted
read -r stop
exit 19
`
	worker := exec.Command("/bin/sh", "-c", workerScript)
	worker.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	worker.ExtraFiles = []*os.File{gate}
	control, err := worker.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	status, err := worker.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	releaseWorker, err := startSubreaperCmd(worker, snapshotSelfChildren())
	if err != nil {
		t.Fatalf("startSubreaperCmd(worker): %v", err)
	}
	defer releaseWorker()
	defer func() {
		if worker.ProcessState == nil {
			control.Close()
			_ = worker.Wait()
		}
	}()

	reader := bufio.NewReader(status)
	var orphanPIDs [8]int
	for i := range orphanPIDs {
		if _, err := fmt.Fscanln(reader, &orphanPIDs[i]); err != nil {
			t.Fatalf("reading orphan %d: %v", i, err)
		}
	}
	// The last intermediate parent is blocked on stdin. Its child must not
	// be mistaken for a recycled PID before the subreaper adopts it.
	if err := waitForPIDReaped(orphanPIDs[7], worker.Process.Pid, 0); err == nil {
		t.Errorf("grandchild %d reported reaped before adoption", orphanPIDs[7])
	}
	if _, err := fmt.Fprintln(control, "adopt"); err != nil {
		t.Fatal(err)
	}
	var ready string
	if _, err := fmt.Fscanln(reader, &ready); err != nil || ready != "adopted" {
		t.Fatalf("worker readiness: got %q, err=%v", ready, err)
	}
	for _, pid := range orphanPIDs {
		state, ppid, pgid, _, err := readProcStat(pid)
		if err != nil || state == "Z" || ppid != os.Getpid() || pgid != worker.Process.Pid {
			t.Fatalf("orphan %d not adopted alive: state=%q ppid=%d pgid=%d err=%v", pid, state, ppid, pgid, err)
		}
	}

	// Six plain commands inherit our process group; four use protected groups.
	for _, code := range []int{40, 41, 42, 43, 44, 45, 60, 61, 62, 63} {
		cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("read -r line; exit %d", code))
		cmd.Stdin = gate
		var rel func()
		if code >= 60 {
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			rel, err = startSubreaperCmd(cmd, nil)
		} else {
			err = cmd.Start()
		}
		if err != nil {
			t.Fatalf("starting direct cmd %d: %v", code, err)
		}
		wg.Go(func() {
			if rel != nil {
				defer rel()
			}
			waitErr := cmd.Wait()
			var exitErr *exec.ExitError
			if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != code {
				t.Errorf("direct cmd.Wait: got %v, want exit code %d", waitErr, code)
			}
		})
	}
	if err := release.Close(); err != nil {
		t.Fatal(err)
	}

	// Every orphaned grandchild must be reaped within <1s WHILE the worker is still alive.
	for _, pid := range orphanPIDs {
		if err := waitForPIDReaped(pid, worker.Process.Pid, 900*time.Millisecond); err != nil {
			t.Fatalf("orphan grandchild not reaped while worker alive: %v", err)
		}
	}

	wg.Wait()

	if zombies := countSelfZombies(t); len(zombies) > 0 {
		t.Fatalf("leftover zombie children of subreaper: %v", zombies)
	}

	// Now let the worker exit and confirm its exact exit code is preserved.
	if _, err := fmt.Fprintln(control, "stop"); err != nil {
		t.Fatal(err)
	}
	waitErr := worker.Wait()
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) || exitErr.ExitCode() != 19 {
		t.Fatalf("worker wait: got %v, want exit code 19", waitErr)
	}
}

func TestSubreaperReapsOrphanGrandchildrenDuringExec(t *testing.T) {
	// PR_SET_CHILD_SUBREAPER and the final zombie census are process-wide. Other
	// tests in this package can leave their own children unreaped in this process,
	// so run the Exec scenario in an isolated subprocess where only it exists.
	if os.Getenv("GO_WANT_ISOLATED_EXEC_SUBREAPER") != "1" {
		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSubreaperReapsOrphanGrandchildrenDuringExec$")
		cmd.Env = append(os.Environ(), "GO_WANT_ISOLATED_EXEC_SUBREAPER=1")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("isolated exec subreaper: %v", err)
		}
		return
	}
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
