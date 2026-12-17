package claude

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestGateTimeoutReapsProcessGroup holds a gate whose shell backgrounds a long sleep. When the
// wall expires, the sleep, which is a grandchild in the gate's group, must be gone within a
// second of the call returning.
func TestGateTimeoutReapsProcessGroup(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })

	cmd := exec.Command("sh", "-c", "sleep 30 & echo $!; wait")
	cmd.Stdout = w
	errCh := make(chan error, 1)
	go func() { errCh <- runGateProcessGroup(cmd, 500*time.Millisecond) }()

	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		t.Fatalf("read grandchild pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("grandchild pid %q: %v", line, err)
	}
	if processGone(pid) {
		t.Fatalf("grandchild %d is not running before the wall expires", pid)
	}

	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "exceeded its") {
			t.Fatalf("runGateProcessGroup error = %v, want a wall-expiry error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runGateProcessGroup did not return after its wall expired")
	}

	reaped := time.NewTicker(time.Millisecond)
	defer reaped.Stop()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for !processGone(pid) {
		select {
		case <-reaped.C:
		case <-deadline.C:
			t.Fatalf("grandchild %d survived the group kill for over 1s", pid)
		}
	}
}

// TestGateTimeoutLetsFastGateReturnItsStatus checks that a gate finishing inside its wall
// returns its own exit status and is not reported as a timeout.
func TestGateTimeoutLetsFastGateReturnItsStatus(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 3")
	err := runGateProcessGroup(cmd, time.Minute)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("runGateProcessGroup error = %v, want exit status 3", err)
	}
}

// processGone reports whether pid no longer runs: it has been reaped, or it is a zombie.
func processGone(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	if err := proc.Signal(syscall.Signal(0)); err != nil {
		return true
	}
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	// The state is the first field after the parenthesised command name.
	rest := stat[strings.LastIndexByte(string(stat), ')')+1:]
	fields := strings.Fields(string(rest))
	return len(fields) > 0 && fields[0] == "Z"
}
