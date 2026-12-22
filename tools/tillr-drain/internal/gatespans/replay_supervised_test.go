package gatespans

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/stallwatch"
)

// quickTicks makes the stall rule sample every millisecond so a silent child is
// classified in well under a second; the sample rule itself is unchanged.
func quickTicks(t *testing.T, every time.Duration) {
	t.Helper()
	prev := replaySupervisedSources
	replaySupervisedSources = func(ctx context.Context, sample func(int, *os.File) (stallwatch.Sample, error)) *stallwatch.Sources {
		return &stallwatch.Sources{Context: ctx, Sample: sample, Now: time.Now,
			Ticks: func() (<-chan time.Time, func()) {
				ticker := time.NewTicker(every)
				return ticker.C, ticker.Stop
			},
			Command: func(args []string) *exec.Cmd { return exec.Command(args[0], args[1:]...) }}
	}
	t.Cleanup(func() { replaySupervisedSources = prev })
}

func TestSupervisedSilentGroupIsStallErrorNotExitCode(t *testing.T) {
	quickTicks(t, time.Millisecond)
	var out bytes.Buffer
	cmd := exec.CommandContext(context.Background(), "sh", "-c", "sleep 30")
	cmd.Stdout, cmd.Stderr = &out, &out
	err := runSupervisedGroupStarted(context.Background(), cmd, nil, &out)
	var stall *ReplayStallError
	if !errors.As(err, &stall) {
		t.Fatalf("silent group error = %v, want *ReplayStallError", err)
	}
	if replayStall(err) == nil {
		t.Fatal("replayStall did not recognize the stall error")
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Exited() && cmd.ProcessState.ExitCode() == 0 {
		t.Fatalf("stalled group must be killed, not exit cleanly: %v", cmd.ProcessState)
	}
}

func TestSupervisedContextCancelIsNotStall(t *testing.T) {
	quickTicks(t, time.Hour) // no sample lands before the cancel
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 30")
	cmd.Stdout, cmd.Stderr = &bytes.Buffer{}, &bytes.Buffer{}
	time.AfterFunc(50*time.Millisecond, cancel)
	err := runSupervisedGroupStarted(ctx, cmd, nil, nil)
	if replayStall(err) != nil {
		t.Fatalf("canceled group reported as stall: %v", err)
	}
	if err == nil {
		t.Fatal("canceled group returned nil error")
	}
}
