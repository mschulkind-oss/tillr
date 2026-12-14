//go:build linux

package keep

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

func setTestProcessName(name string) {
	// PR_SET_NAME only changes the calling thread. Process reads the leader's
	// comm, even when Go schedules this helper on a different thread.
	if err := os.WriteFile("/proc/self/comm", []byte(name), 0); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func sendThreadSIGTERM() error {
	return unix.Tgkill(os.Getpid(), unix.Gettid(), unix.SIGTERM)
}

func TestSetTestProcessNameFromWorkerThread(t *testing.T) {
	// Only change the name of a disposable child, never the test runner.
	if os.Getenv("TILLR_KEEP_NAME_PROBE") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), "TILLR_KEEP_NAME_PROBE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("name probe: %v\n%s", err, out)
		}
		return
	}

	const name = "keep-name-probe"
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	tid := unix.Gettid()
	if tid == os.Getpid() {
		// Occupy the leader so the rename must run on another thread.
		done := make(chan int)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			setTestProcessName(name)
			done <- unix.Gettid()
		}()
		tid = <-done
	} else {
		setTestProcessName(name)
	}
	if info, ok := Process(os.Getpid()); !ok || info.Comm != name {
		t.Fatalf("rename from tid %d: pid %d comm = %q, want %q", tid, os.Getpid(), info.Comm, name)
	}
}
