//go:build linux

package proctest

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hangGuard bounds a wait for a process that should end at once; it only catches a hang.
const hangGuard = 5 * time.Minute

func TestSignalIgnoresPidsThatAreNotTheTests(t *testing.T) {
	// Pid 1, the test's parent and the test itself are live but not the test's descendants:
	// signaling them is a no-op, never a kill.
	for _, pid := range []int{1, os.Getppid(), os.Getpid()} {
		if err := Signal(t, pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if Resolve(pid) != 0 || Alive(t, pid) {
			t.Fatalf("pid %d must not resolve to an owned process", pid)
		}
	}
}

func TestSignalOwnedIgnoresPidsThatAreNotTheTests(t *testing.T) {
	// SIGTERM to any of these would end the test process or an unrelated process, so the
	// refusal is observable only by the test surviving the call.
	for _, pid := range []int{1, 0, -1, os.Getppid(), os.Getpid()} {
		if err := SignalOwned(pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSignalOwnedKillsDescendant(t *testing.T) {
	c := exec.Command("sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	if err := SignalOwned(c.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("child not killed")
	}
}

func TestSignalKillsDescendantAndOwnedOrphan(t *testing.T) {
	c := exec.Command("sleep", "60")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	if !Alive(t, c.Process.Pid) {
		t.Fatal("child should be alive")
	}
	if err := Signal(t, c.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("child not killed")
	}
	// A grandchild whose parent exits is an orphan: not a descendant, still marked.
	pid := startOrphan(t)
	if ok, _ := Owned(pid); !ok {
		t.Fatalf("orphan %d carries the mark and must be owned", pid)
	}
	Kill(t, pid)
}

// A child in its own PID namespace reports a small inner pid. Resolve translates it to the outer
// pid, and translating the outer pid again returns it unchanged, so a pid already translated is
// still alive and signalable.
func TestResolveIsIdempotentForANamespacedChild(t *testing.T) {
	c := exec.Command("sh", "-c", "sleep 60 & echo $!; wait")
	c.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Skipf("cannot create a PID namespace here: %v", err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	buf := make([]byte, 32)
	n, _ := out.Read(buf)
	inner, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil {
		t.Fatalf("reading inner pid: %v", err)
	}
	outer := Resolve(inner)
	if outer == 0 || outer == inner {
		t.Fatalf("Resolve(%d) = %d, want the distinct outer pid", inner, outer)
	}
	if got := Resolve(outer); got != outer {
		t.Fatalf("Resolve(outer %d) = %d, want %d", outer, got, outer)
	}
	if !Alive(t, outer) || !Alive(t, inner) {
		t.Fatalf("outer %d and inner %d must both report alive", outer, inner)
	}
	Kill(t, outer)
}

// startOrphan waits for the launcher to exit and for the orphan itself to report
// its PID. The launcher's $! is available before exec, when /proc may not yet
// show the mark. Give only the final shell the mark and keep it in a builtin
// read until cleanup closes the pipe, even if an ownership assertion fails.
func startOrphan(t *testing.T) int {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	t.Cleanup(func() { writer.Close() })

	const launch = OwnerEnv + `="$1" sh -c 'echo "$$"; exec >&- 2>&-; read -r stop <&3' &`
	cmd := exec.Command("sh", "-c", launch, "sh", os.Getenv(OwnerEnv))
	cmd.Env = append(os.Environ(), OwnerEnv+"=")
	cmd.ExtraFiles = []*os.File{reader}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func TestOwnedHoldsForManyFreshOrphans(t *testing.T) {
	for i := 0; i < 200; i++ {
		pid := startOrphan(t)
		if ok, _ := Owned(pid); !ok {
			t.Fatalf("orphan %d (iteration %d) carries the mark and must be owned", pid, i)
		}
	}
}
