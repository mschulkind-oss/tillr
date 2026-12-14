//go:build linux

package keep

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func init() {
	switch os.Getenv("TILLR_KEEP_TEST_HELPER") {
	case "drain-stub", "name-probe":
	default:
		return
	}
	// Go runs init on the startup thread. Keep that leader pinned in the
	// disposable child: PR_SET_NAME changes only the calling thread's comm.
	runtime.LockOSThread()
	name := os.Getenv("TILLR_KEEP_TEST_PROC_NAME")
	if name == "" {
		name = "tillr-drain"
	}
	if err := setThreadName(name); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func setThreadName(name string) error {
	buf := append([]byte(name), 0)
	_, _, errno := unix.Syscall(unix.SYS_PRCTL, unix.PR_SET_NAME, uintptr(unsafe.Pointer(&buf[0])), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func sendThreadSIGTERM() error {
	return unix.Tgkill(os.Getpid(), unix.Gettid(), unix.SIGTERM)
}

func TestSetTestProcessNameFromWorkerThread(t *testing.T) {
	const name = "keep-name-probe"
	if os.Getenv("TILLR_KEEP_TEST_HELPER") != "name-probe" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), "TILLR_KEEP_TEST_HELPER=name-probe", "TILLR_KEEP_TEST_PROC_NAME="+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("name probe: %v\n%s", err, out)
		}
		return
	}

	// The leader is pinned to main, so this test goroutine must be on a
	// worker. Give it a distinct name to prove Process reads the leader.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	tid := unix.Gettid()
	if tid == os.Getpid() {
		t.Fatal("name probe ran on the leader, not a worker")
	}
	if err := setThreadName("keep-worker"); err != nil {
		t.Fatal(err)
	}
	if info, ok := Process(os.Getpid()); !ok || info.Comm != name {
		t.Fatalf("worker tid %d: pid %d comm = %q, want %q", tid, os.Getpid(), info.Comm, name)
	}
}
