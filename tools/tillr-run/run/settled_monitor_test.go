package run

import (
	"context"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/proctest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func settledScratch(t *testing.T) string {
	t.Helper()
	root := os.Getenv("YOLO_DURABLE_DIR")
	if root == "" {
		t.Fatal("YOLO_DURABLE_DIR required")
	}
	dir, err := os.MkdirTemp(root, "settled-monitor-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// hangGuard is how long a test waits for an event that is certain to happen before it
// concludes the code deadlocked. It is a deadlock detector and never an expectation: no
// passing run reaches it however loaded the machine is, and no test may assert that
// something happened "quickly".
const hangGuard = 5 * time.Minute

func TestSilentHarnessRequiresSettlementAndFooter(t *testing.T) {
	for _, tc := range []struct{ name, stream string }{
		{"unsettled", "RESULT: done\n"},
		{"no-footer", "{\"type\":\"agent_settled\"}\nunfinished\n"},
		{"quoted-settlement", "{\"type\":\"message_end\",\"text\":\"agent_settled\"}\nRESULT: done\n"},
		{"aborted", "{\"type\":\"agent_settled\",\"aborted\":true}\nRESULT: done\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := settledScratch(t)
			log := filepath.Join(dir, "stream")
			os.WriteFile(log, []byte(tc.stream), 0600)
			cmd := exec.Command("/bin/sleep", "60")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { cmd.Process.Kill(); cmd.Wait() }()
			monitor := settledMonitor{log: log, stderr: filepath.Join(dir, "err")}
			// These are injected observation instants, not time passing in the test.
			epoch := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
			for i := 0; i < 10*SettledIdleSamples; i++ {
				at := epoch.Add(time.Duration(i) * SettledSampleInterval)
				if monitor.sample(context.Background(), cmd.Process.Pid) {
					t.Fatalf("ended silent unfinished harness at injected sample %v", at)
				}
				if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
					t.Fatalf("harness gone: %v", err)
				}
			}
		})
	}
}

func TestSettledActivityRestartsSampleCount(t *testing.T) {
	for _, kind := range []string{"stdout", "stderr", "cpu", "new-turn"} {
		t.Run(kind, func(t *testing.T) {
			dir := settledScratch(t)
			log := filepath.Join(dir, "stream")
			errPath := filepath.Join(dir, "err")
			os.WriteFile(log, []byte("{\"type\":\"agent_settled\"}\nRESULT: done\n"), 0600)
			os.WriteFile(errPath, nil, 0600)
			cmd := exec.Command("/bin/sleep", "60")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { cmd.Process.Kill(); cmd.Wait() }()
			ticks := 0
			monitor := settledMonitor{log: log, stderr: errPath, cpu: func(int) (string, error) { return fmt.Sprint(ticks), nil }}
			monitor.sample(context.Background(), cmd.Process.Pid)
			for i := 0; i < SettledIdleSamples-1; i++ {
				if monitor.sample(context.Background(), cmd.Process.Pid) {
					t.Fatal("early termination")
				}
			}
			switch kind {
			case "stdout":
				f, _ := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0600)
				fmt.Fprintln(f, "one line\nRESULT: done")
				f.Close()
			case "stderr":
				os.WriteFile(errPath, []byte("one line\n"), 0600)
			case "cpu":
				ticks++ // Inject increased CPU ticks without burning wall time.
			case "new-turn":
				f, _ := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0600)
				fmt.Fprintln(f, `{"type":"agent_start"}`)
				f.Close()
			}
			if monitor.sample(context.Background(), cmd.Process.Pid) || monitor.idle != 0 {
				t.Fatalf("%s did not reset: %d", kind, monitor.idle)
			}
			if kind == "new-turn" {
				return
			} // The session is no longer settled.
			for i := 1; i <= SettledIdleSamples; i++ {
				ended := monitor.sample(context.Background(), cmd.Process.Pid)
				if ended != (i == SettledIdleSamples) {
					t.Fatalf("sample %d ended=%v", i, ended)
				}
			}
		})
	}
}

func TestSettledReportUsesFreshExtractor(t *testing.T) {
	dir := settledScratch(t)
	log := filepath.Join(dir, "stream")
	os.WriteFile(log, []byte("{\"type\":\"agent_settled\"}\n"), 0600)
	os.WriteFile(filepath.Join(dir, "extract-report"), []byte("#!/bin/sh\nexit 4\n"), 0755)
	os.MkdirAll(filepath.Join(dir, "settled-probe"), 0700)
	os.WriteFile(filepath.Join(dir, "settled-probe", "report.md"), []byte("RESULT: done\n"), 0600)
	m := settledMonitor{log: log, durable: dir, adapter: filepath.Join(dir, "run-stub"), backendDir: dir}
	if err := m.observe(); err != nil {
		t.Fatal(err)
	}
	if m.reportReady(context.Background()) {
		t.Fatal("accepted old report")
	}
}

// Child cleanup and unrelated process exits can race the /proc enumeration.
// Linux returns both ENOENT and ESRCH for a stat entry that disappeared; neither
// may turn a still-live worker group into a failed observation.
func TestGroupCPUSkipsExitedProcessesButRejectsUnreadableCounters(t *testing.T) {
	self := filepath.Join("/proc", fmt.Sprint(os.Getpid()), "stat")
	for _, gone := range []error{os.ErrNotExist, syscall.ESRCH, syscall.EACCES} {
		t.Run(gone.Error(), func(t *testing.T) {
			cpu, err := groupCPUWithStat(syscall.Getpgrp(), func(path string) ([]byte, error) {
				if path == self {
					return os.ReadFile(path)
				}
				return nil, &os.PathError{Op: "read", Path: path, Err: gone}
			})
			if gone == syscall.EACCES {
				if !errors.Is(err, gone) {
					t.Fatalf("unreadable counter ignored: cpu=%q err=%v", cpu, err)
				}
				return
			}
			if err != nil || !strings.Contains(cpu, fmt.Sprint(os.Getpid())+":") {
				t.Fatalf("exited process broke the live group observation: cpu=%q err=%v", cpu, err)
			}
		})
	}
}

func TestSilenceLivenessTreatsSamplingFailureAsInconclusive(t *testing.T) {
	m := settledMonitor{
		pid: 42,
		cpu: func(int) (string, error) {
			return "", syscall.EACCES
		},
	}
	m.initSilenceLiveness()
	if m.silenceLivenessInitialized {
		t.Fatal("failed sample initialized silence baseline")
	}
	if m.observeSilenceLiveness() {
		t.Fatal("failed sample reported conclusive liveness")
	}
	if m.silenceLivenessRevision != 0 {
		t.Fatalf("failed sample advanced revision to %d", m.silenceLivenessRevision)
	}
}

func TestSilenceLivenessSamplesBeforeWatchdogDeadline(t *testing.T) {
	cpu := "42:1:10:0:0:0;"
	m := settledMonitor{
		pid: 42,
		cpu: func(int) (string, error) {
			return cpu, nil
		},
	}
	m.initSilenceLiveness()
	cpu = "42:1:11:0:0:0;"
	if !m.observeSilenceLiveness() {
		t.Fatal("readable sample was inconclusive")
	}
	if m.silenceLivenessRevision != 1 {
		t.Fatalf("CPU growth revision = %d, want 1", m.silenceLivenessRevision)
	}
}

func TestGroupCPUReadsHelperTicks(t *testing.T) {
	dir := settledScratch(t)
	cmd := exec.Command("/bin/sh", "-c", "sleep 60 & echo $! > child; wait")
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { procgroup.Kill(cmd.Process.Pid); cmd.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	var child string
	for child == "" {
		b, _ := os.ReadFile(filepath.Join(dir, "child"))
		child = strings.TrimSpace(string(b))
		if child == "" {
			select {
			case <-ctx.Done():
				t.Fatal("child missing")
			default:
				time.Sleep(time.Millisecond)
			}
		}
	}
	if reported, err := strconv.Atoi(child); err != nil {
		t.Fatal(err)
	} else if outer := proctest.Resolve(reported); outer == 0 {
		t.Fatalf("helper pid %d is not a live process this test owns", reported)
	} else {
		child = strconv.Itoa(outer)
	}
	cpu, err := groupCPU(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cpu, child+":") || !strings.Contains(cpu, fmt.Sprint(cmd.Process.Pid)+":") {
		t.Fatalf("group missed harness or helper: %s", cpu)
	}
}

func TestSettledMonitorBufferedEnvelopeObserve(t *testing.T) {
	dir := settledScratch(t)
	logPath := filepath.Join(dir, "run.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(workDir, ".git", "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".git", "refs", "heads", "main"), []byte("1111111111111111111111111111111111111111\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cpuTicks := 10
	m := settledMonitor{
		log:              logPath,
		durable:          dir,
		workDir:          workDir,
		pid:              42,
		bufferedEnvelope: true,
		cpu:              func(int) (string, error) { return fmt.Sprintf("42:1:%d:0:0:0;", cpuTicks), nil },
	}
	m.initBufferedLiveness()
	if err := m.observe(); err != nil {
		t.Fatal(err)
	}
	if m.revision != 0 {
		t.Fatalf("initial revision with no changes = %d, want 0", m.revision)
	}

	// 1. New commit advances revision even with 0-byte run.log.
	if err := os.WriteFile(filepath.Join(workDir, ".git", "refs", "heads", "main"), []byte("2222222222222222222222222222222222222222\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.observe(); err != nil {
		t.Fatal(err)
	}
	if m.revision != 1 {
		t.Fatalf("revision after new commit = %d, want 1", m.revision)
	}

	// 2. Progress event advances revision.
	if err := os.WriteFile(filepath.Join(dir, "progress"), []byte("c1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.observe(); err != nil {
		t.Fatal(err)
	}
	if m.revision != 2 {
		t.Fatalf("revision after progress event = %d, want 2", m.revision)
	}

	// 3. Active CPU time advances revision.
	cpuTicks = 25
	if err := m.observe(); err != nil {
		t.Fatal(err)
	}
	if m.revision != 3 {
		t.Fatalf("revision after CPU tick = %d, want 3", m.revision)
	}

	// 4. Streaming backend does NOT treat commits/progress/CPU as byte-stream progress.
	stream := settledMonitor{
		log:              logPath,
		durable:          dir,
		workDir:          workDir,
		pid:              42,
		bufferedEnvelope: false,
		cpu:              func(int) (string, error) { return fmt.Sprintf("42:1:%d:0:0:0;", cpuTicks), nil },
	}
	if err := stream.observe(); err != nil {
		t.Fatal(err)
	}
	cpuTicks = 99
	if err := os.WriteFile(filepath.Join(dir, "progress"), []byte("c1\nc2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := stream.observe(); err != nil {
		t.Fatal(err)
	}
	if stream.revision != 0 {
		t.Fatalf("streaming backend revision with 0-byte log = %d, want 0", stream.revision)
	}
}
