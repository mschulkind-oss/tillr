package claude

import (
	"context"
	"fmt"
	"os/exec"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

// offerCheckGateTimeout caps one offer-check gate run. A gate that exceeds it has its whole
// process group killed, so a hung check tree cannot hold the lane's landing call open.
var offerCheckGateTimeout = 30 * time.Minute

// runGateProcessGroup starts cmd in its own process group and waits for it. When timeout
// elapses first, the group is SIGKILLed, so grandchildren die with the gate, and the call
// returns a timeout error once the gate has been reaped. When the gate exits on its own,
// any stragglers left in its group are killed too, so none outlive the run.
func runGateProcessGroup(cmd *exec.Cmd, timeout time.Duration) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		_ = procgroup.Kill(pgid)
		return err
	case <-timer.C:
		_ = procgroup.Kill(pgid)
		<-done
		return fmt.Errorf("offer-check gate exceeded its %s wall and its process group was killed: %w", timeout, context.DeadlineExceeded)
	}
}
