//go:build linux

package heavyrun

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const execOwnerEnv = "TILLR_TEST_EXEC_OWNER"

// TestMain-free helper: the test binary re-runs itself as a multi-threaded process
// that execs from a thread other than the group leader, as the loop's in-place
// restart does.
func TestExecOwnerHelper(t *testing.T) {
	if os.Getenv(execOwnerEnv) != "1" {
		t.Skip("helper process")
	}
	for i := 0; i < 16; i++ {
		go func() { runtime.LockOSThread(); time.Sleep(time.Minute) }()
	}
	time.Sleep(100 * time.Millisecond)
	os.Stdout.WriteString("ready\n")
	time.Sleep(300 * time.Millisecond) // the observer attaches
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		done <- syscall.Exec("/bin/sleep", []string{"sleep", "2"}, os.Environ())
	}()
	<-done
}

// startExecOwner returns an owner process that will exec in place after "ready".
func startExecOwner(t *testing.T) (*exec.Cmd, HeavyProcess) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestExecOwnerHelper$")
	cmd.Env = append(os.Environ(), execOwnerEnv+"=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	buf := make([]byte, 6)
	if _, err := out.Read(buf); err != nil {
		t.Fatal(err)
	}
	p, err := ReadHeavyProcess(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return cmd, p
}

// execExited reports whether the owner has finished its exec.
func execExited(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	return err == nil && strings.TrimSpace(string(raw)) == "sleep"
}

// During an in-place restart the owner is observed as not running for an instant,
// although it is the same process and carries on.
func TestHeavySupervisorRunningSeesExecWindow(t *testing.T) {
	sawGone := false
	for attempt := 0; attempt < 5 && !sawGone; attempt++ {
		cmd, p := startExecOwner(t)
		deadline := time.Now().Add(5 * time.Minute)
		for time.Now().Before(deadline) {
			running, err := HeavySupervisorRunning(p.PID, p.Start)
			if err == nil && !running {
				sawGone = true
				break
			}
			if execExited(p.PID) {
				break
			}
		}
		_ = cmd
	}
	if !sawGone {
		t.Skip("exec window not observed on this host")
	}
}

// The proof's owner watch must ride out that window: an in-place restart is not a
// stop, so the watch reports the owner gone only once it stays gone.
func TestOwnerWatchSurvivesInPlaceExec(t *testing.T) {
	for attempt := 0; attempt < 5; attempt++ {
		_, p := startExecOwner(t)
		watch := NewOwnerWatch(p.PID, p.Start, OwnerGoneGrace)
		deadline := time.Now().Add(5 * time.Minute)
		for time.Now().Before(deadline) {
			if watch.Gone() {
				t.Fatalf("attempt %d: owner reported gone during its in-place exec", attempt)
			}
			if execExited(p.PID) {
				break
			}
		}
	}
}

// A loop stop without a restart still ends the watch.
func TestOwnerWatchReportsStoppedOwner(t *testing.T) {
	cmd, p := startExecOwner(t)
	watch := NewOwnerWatch(p.PID, p.Start, 100*time.Millisecond)
	if watch.Gone() {
		t.Fatal("running owner reported gone")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if watch.Gone() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("stopped owner never reported gone")
}
