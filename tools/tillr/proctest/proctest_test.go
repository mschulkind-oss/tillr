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
	sh := exec.Command("sh", "-c", "sleep 60 >/dev/null 2>&1 & echo $!")
	out, err := sh.Output()
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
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

// Owned must hold for every orphan the test starts, even one still in exec when it is checked.
func TestOwnedHoldsForManyFreshOrphans(t *testing.T) {
	var pids []int
	t.Cleanup(func() {
		for _, pid := range pids {
			Kill(t, pid)
		}
	})
	for i := 0; i < 200; i++ {
		out, err := exec.Command("sh", "-c", "sleep 60 >/dev/null 2>&1 & echo $!").Output()
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
		if ok, _ := Owned(pid); !ok {
			t.Fatalf("orphan %d (iteration %d) carries the mark and must be owned", pid, i)
		}
	}
}
