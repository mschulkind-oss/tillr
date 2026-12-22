package heavyrun

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/mschulkind-oss/tillr/procgroup"
)

// A superseded supervisor owns its descendants' cleanup. Terminating it with a grace
// shorter than that cleanup must not SIGKILL it: a killed supervisor abandons its
// descendants and leaves a cleanup guard that no live process acknowledges.
func TestTerminateHeavySupervisorWaitsForCleanupAcknowledgement(t *testing.T) {
	ack := filepath.Join(t.TempDir(), "ack")
	// The trap is installed before the shell prints its readiness line, so TERM cannot
	// arrive before the handler exists.
	cmd := exec.Command("sh", "-c", "trap 'sleep 0.05; touch "+ack+"; exit 0' TERM; echo ready; while :; do sleep 0.01; done")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = procgroup.Kill(cmd.Process.Pid); <-waited })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("readiness line=%q err=%v", line, err)
	}
	pid := cmd.Process.Pid
	ticks, err := HeavyProcessStartTicks(pid)
	if err != nil {
		t.Fatal(err)
	}
	// One TERM per supersession, with a grace far shorter than the cleanup window.
	TerminateHeavySupervisorGroup(pid, ticks, 1)
	<-waited
	if _, err := os.Stat(ack); err != nil {
		t.Fatalf("supervisor was killed before acknowledging its cleanup: %v", err)
	}
}
