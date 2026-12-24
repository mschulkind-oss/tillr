package supervisor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
)

func TestBuildEnvOnlyForwardsEnvRefsAndSafeBase(t *testing.T) {
	t.Parallel()
	envMap := map[string]string{
		"PATH":            "/usr/bin",
		"HOME":            "/home/test",
		"FLAPBOARD_TOKEN": "secret-fb",
		"GH_TOKEN":        "secret-gh",
		"AWS_SECRET":      "secret-aws",
	}
	lookup := func(k string) (string, bool) {
		v, ok := envMap[k]
		return v, ok
	}
	got := supervisor.BuildEnv([]string{"FLAPBOARD_TOKEN", "MISSING_VAR"}, lookup)
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "PATH=/usr/bin") {
		t.Fatalf("missing PATH in env: %v", got)
	}
	if !strings.Contains(joined, "FLAPBOARD_TOKEN=secret-fb") {
		t.Fatalf("missing FLAPBOARD_TOKEN in env: %v", got)
	}
	if strings.Contains(joined, "GH_TOKEN") || strings.Contains(joined, "AWS_SECRET") {
		t.Fatalf("leaked unlisted secret into env: %v", got)
	}
	if strings.Contains(joined, "MISSING_VAR") {
		t.Fatalf("unexpected unset env_ref in env: %v", got)
	}
}

func TestCapsConstantsMatchSpec(t *testing.T) {
	t.Parallel()
	if supervisor.MaxUnaryStdoutBytes != 4*1024*1024 {
		t.Fatalf("MaxUnaryStdoutBytes = %d, want 4 MiB", supervisor.MaxUnaryStdoutBytes)
	}
	if supervisor.MaxWatchLineBytes != 1024*1024 {
		t.Fatalf("MaxWatchLineBytes = %d, want 1 MiB", supervisor.MaxWatchLineBytes)
	}
	if supervisor.DefaultKillGracePeriod != 5*time.Second {
		t.Fatalf("DefaultKillGracePeriod = %v, want 5s", supervisor.DefaultKillGracePeriod)
	}
}

func writeTestScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "adapter.sh")
	// Serialize file creation against concurrent fork/exec in parallel tests so
	// another goroutine's pre-exec child cannot inherit the write fd and cause ETXTBSY.
	syscall.ForkLock.Lock()
	err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755)
	syscall.ForkLock.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunUnaryEnvRefsAndSuccess(t *testing.T) {
	t.Setenv("ALLOWED_TOKEN", "tok-abc")
	t.Setenv("FORBIDDEN_SECRET", "nope-xyz")

	script := writeTestScript(t, `
cat >/dev/null
if [ "$ALLOWED_TOKEN" != "tok-abc" ]; then
  echo '{"code":"missing_token","message":"missing ALLOWED_TOKEN"}'
  exit 1
fi
if [ -n "${FORBIDDEN_SECRET:-}" ]; then
  echo '{"code":"leaked","message":"FORBIDDEN_SECRET leaked"}'
  exit 1
fi
printf '{"record_version":1,"kind":"ticket.adapter.capabilities-result","id":"r1","producer":{"system":"tillr","utility":"fake","version":"0.1.0"},"created_at":"2026-12-07T00:00:00Z","payload":{"adapter_name":"sh","adapter_version":"1","watch":false,"list":true,"get":true,"update":true,"file":true,"threads":false}}\n'
`)
	sup, err := supervisor.New(supervisor.Config{
		Argv:    []string{script},
		EnvRefs: []string{"ALLOWED_TOKEN"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var res contract.CapabilitiesResult
	err = sup.RunUnary(context.Background(), contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{
		Config: map[string]any{},
		Actor:  "project:tillr/agent",
	}, contract.KindCapabilitiesResult, &res)
	if err != nil {
		t.Fatalf("RunUnary: %v", err)
	}
	if res.AdapterName != "sh" || !res.List {
		t.Fatalf("unexpected capabilities: %+v", res)
	}
}

func TestRunUnaryTimeoutKillsProcessGroupWithSIGTERMThenSIGKILL(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	sigFile := filepath.Join(t.TempDir(), "got.term")
	// Spawn a background grandchild that ignores SIGTERM, and parent also traps SIGTERM.
	script := writeTestScript(t, fmt.Sprintf(`
trap 'echo term > %q' TERM
cat >/dev/null
(
  trap '' TERM
  sleep 30
) &
echo $! > %q
wait
`, sigFile, pidFile))

	sup, err := supervisor.New(supervisor.Config{
		Argv:            []string{script},
		UnaryTimeout:    1 * time.Second,
		KillGracePeriod: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	var res contract.CapabilitiesResult
	err = sup.RunUnary(context.Background(), contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{}, contract.KindCapabilitiesResult, &res)
	if !errors.Is(err, supervisor.ErrTimeout) {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
	if _, serr := os.Stat(sigFile); serr != nil {
		t.Fatalf("expected SIGTERM to be delivered before SIGKILL: %v", serr)
	}
	rawPID, rerr := os.ReadFile(pidFile)
	if rerr != nil {
		t.Fatalf("read grandchild pid: %v", rerr)
	}
	gcPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatalf("parse grandchild pid %q: %v", rawPID, err)
	}
	// By the time RunUnary returns after process-group SIGKILL, stdout/stderr pipes
	// held by the grandchild have closed and the kernel is terminating the process.
	// Allow a brief window for the kernel to transition from exit_files() to
	// exit_notify() (zombie/ESRCH) under load; in containers where PID 1 does not
	// reap reparented zombies immediately, a killed grandchild may remain in 'Z'.
	deadline := time.Now().Add(5 * time.Minute)
	for {
		if err := syscall.Kill(gcPID, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if stat, rerr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", gcPID)); rerr == nil {
			// Format: pid (comm) state ...
			if idx := strings.LastIndex(string(stat), ") "); idx != -1 && len(stat) > idx+2 && stat[idx+2] == 'Z' {
				return
			}
		}
		if time.Now().After(deadline) {
			break
		}
		runtime.Gosched()
	}
	t.Fatalf("grandchild pid %d still alive after process-group SIGKILL", gcPID)
}

func TestRunUnaryStdoutCapExceeded(t *testing.T) {
	t.Parallel()
	script := writeTestScript(t, `
cat >/dev/null
dd if=/dev/zero bs=2048 count=1 2>/dev/null | tr '\0' 'x'
`)
	sup, err := supervisor.New(supervisor.Config{
		Argv:                []string{script},
		MaxUnaryStdoutBytes: 1024,
		KillGracePeriod:     100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	var res contract.CapabilitiesResult
	err = sup.RunUnary(context.Background(), contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{}, contract.KindCapabilitiesResult, &res)
	if !errors.Is(err, supervisor.ErrStdoutLimitExceeded) {
		t.Fatalf("want ErrStdoutLimitExceeded, got %v", err)
	}
}

func TestRunUnaryStdoutCapExceededLargeOutputDoesNotHangUntilTimeout(t *testing.T) {
	t.Parallel()
	// Write far more than MaxUnaryStdoutBytes + kernel pipe buffer (64 KiB),
	// then sleep longer than UnaryTimeout so a failure to drain/kill returns ErrTimeout.
	script := writeTestScript(t, `
cat >/dev/null
dd if=/dev/zero bs=65536 count=8 2>/dev/null | tr '\0' 'x'
sleep 30
`)
	sup, err := supervisor.New(supervisor.Config{
		Argv:                []string{script},
		MaxUnaryStdoutBytes: 1024,
		UnaryTimeout:        5 * time.Second,
		KillGracePeriod:     200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	var res contract.CapabilitiesResult
	err = sup.RunUnary(context.Background(), contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{}, contract.KindCapabilitiesResult, &res)
	if !errors.Is(err, supervisor.ErrStdoutLimitExceeded) {
		t.Fatalf("want ErrStdoutLimitExceeded, got %v", err)
	}
}

func TestRunUnaryLargeStderrDoesNotBlock(t *testing.T) {
	t.Parallel()
	// Emit 512 KiB (> MaxStderrBytes + 64 KiB pipe buffer) to stderr, then valid JSON on stdout.
	script := writeTestScript(t, `
cat >/dev/null
dd if=/dev/zero bs=65536 count=8 2>/dev/null | tr '\0' 'e' >&2
printf '{"record_version":1,"kind":"ticket.adapter.capabilities-result","id":"r1","producer":{"system":"tillr","utility":"fake","version":"0.1.0"},"created_at":"2026-12-07T00:00:00Z","payload":{"adapter_name":"sh","adapter_version":"1","watch":false,"list":true,"get":true,"update":true,"file":true,"threads":false}}\n'
`)
	sup, err := supervisor.New(supervisor.Config{
		Argv:         []string{script},
		UnaryTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	var res contract.CapabilitiesResult
	err = sup.RunUnary(context.Background(), contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{}, contract.KindCapabilitiesResult, &res)
	if err != nil {
		t.Fatalf("RunUnary with large stderr failed: %v", err)
	}
	if res.AdapterName != "sh" {
		t.Fatalf("unexpected capabilities: %+v", res)
	}
}

func TestRunWatchLargeStderrDoesNotBlock(t *testing.T) {
	t.Parallel()
	// Emit 512 KiB (> MaxStderrBytes + 64 KiB pipe buffer) to stderr, then one heartbeat and exit 0.
	script := writeTestScript(t, `
cat >/dev/null
dd if=/dev/zero bs=65536 count=8 2>/dev/null | tr '\0' 'e' >&2
printf '{"record_version":1,"kind":"ticket.adapter.event","id":"e1","producer":{"system":"tillr","utility":"fake","version":"0.1.0"},"created_at":"2026-12-07T00:00:00Z","payload":{"event_type":"heartbeat","cursor":"1:1","timestamp":"2026-12-07T00:00:00Z"}}\n'
`)
	sup, err := supervisor.New(supervisor.Config{
		Argv:                []string{script},
		WatchSilenceTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	var count int
	err = sup.RunWatch(context.Background(), contract.WatchRequest{Config: map[string]any{}}, func(evt contract.WatchEvent) error {
		count++
		return nil
	})
	if err != nil {
		t.Fatalf("RunWatch with large stderr failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("count = %d, want 1", count)
	}
}

func TestRunWatchStopWithFullLineBufferDoesNotRace(t *testing.T) {
	t.Parallel()
	// Emit many events rapidly so lineCh (buffer 16) fills up, then stop on callback error.
	readyFile := filepath.Join(t.TempDir(), "ready")
	script := writeTestScript(t, fmt.Sprintf(`
cat >/dev/null
i=0
while [ "$i" -lt 18 ]; do
  printf '{"record_version":1,"kind":"ticket.adapter.event","id":"e1","producer":{"system":"tillr","utility":"fake","version":"0.1.0"},"created_at":"2026-12-07T00:00:00Z","payload":{"event_type":"heartbeat","cursor":"1:1","timestamp":"2026-12-07T00:00:00Z"}}\n'
  i=$((i + 1))
done
touch %q
sleep 10
`, readyFile))
	sup, err := supervisor.New(supervisor.Config{
		Argv:                []string{script},
		WatchSilenceTimeout: 5 * time.Second,
		KillGracePeriod:     100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	stopErr := errors.New("stop watch")
	// Wait until the child has emitted all 18 lines (filling lineCh, buffer 16, without exceeding a 4KB pipe buffer) before returning stopErr.
	err = sup.RunWatch(context.Background(), contract.WatchRequest{Config: map[string]any{}}, func(evt contract.WatchEvent) error {
		for {
			if _, serr := os.Stat(readyFile); serr == nil {
				break
			}
			runtime.Gosched()
		}
		return stopErr
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("want stopErr, got %v", err)
	}
}

func TestRunWatchCancellationKillsGroupAfterAdapterExits(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	script := writeTestScript(t, fmt.Sprintf(`
cat >/dev/null
trap 'exit 0' TERM
(
  trap '' TERM
  exec sleep 30
) &
echo $! > %q
printf '{"record_version":1,"kind":"ticket.adapter.event","id":"e1","producer":{"system":"tillr","utility":"fake","version":"0.1.0"},"created_at":"2026-12-07T00:00:00Z","payload":{"event_type":"heartbeat","cursor":"1:1","timestamp":"2026-12-07T00:00:00Z"}}\n'
wait
`, pidFile))
	sup, err := supervisor.New(supervisor.Config{
		Argv:                []string{script},
		WatchSilenceTimeout: 10 * time.Second,
		KillGracePeriod:     150 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	err = sup.RunWatch(ctx, contract.WatchRequest{Config: map[string]any{}}, func(contract.WatchEvent) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunWatch cancellation error = %v, want context.Canceled", err)
	}
	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read grandchild pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatalf("parse grandchild pid %q: %v", rawPID, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			if idx := strings.LastIndex(string(stat), ") "); idx != -1 && len(stat) > idx+2 && stat[idx+2] == 'Z' {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild pid %d survived RunWatch cancellation", pid)
		}
		runtime.Gosched()
	}
}

func TestRunWatchStreamHeartbeatAndSilenceTimeout(t *testing.T) {
	t.Parallel()
	script := writeTestScript(t, `
cat >/dev/null
printf '{"record_version":1,"kind":"ticket.adapter.event","id":"e1","producer":{"system":"tillr","utility":"fake","version":"0.1.0"},"created_at":"2026-12-07T00:00:00Z","payload":{"event_type":"heartbeat","cursor":"1:1","timestamp":"2026-12-07T00:00:00Z"}}\n'
sleep 5
`)
	sup, err := supervisor.New(supervisor.Config{
		Argv:                []string{script},
		WatchSilenceTimeout: 1 * time.Second,
		KillGracePeriod:     200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	var events []contract.WatchEvent
	err = sup.RunWatch(context.Background(), contract.WatchRequest{Config: map[string]any{}}, func(evt contract.WatchEvent) error {
		events = append(events, evt)
		return nil
	})
	if !errors.Is(err, supervisor.ErrWatchSilenceTimeout) {
		t.Fatalf("want ErrWatchSilenceTimeout, got %v", err)
	}
	if len(events) != 1 || events[0].EventType != contract.EventHeartbeat {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestRunWatchLineCapExceeded(t *testing.T) {
	t.Parallel()
	script := writeTestScript(t, `
cat >/dev/null
dd if=/dev/zero bs=2048 count=1 2>/dev/null | tr '\0' 'x'
printf '\n'
`)
	sup, err := supervisor.New(supervisor.Config{
		Argv:              []string{script},
		MaxWatchLineBytes: 1024,
		KillGracePeriod:   100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = sup.RunWatch(context.Background(), contract.WatchRequest{Config: map[string]any{}}, nil)
	if !errors.Is(err, supervisor.ErrWatchLineLimitExceeded) {
		t.Fatalf("want ErrWatchLineLimitExceeded, got %v", err)
	}
}

func TestRunWatchCursorExpiredExit1(t *testing.T) {
	t.Parallel()
	errJSON, _ := json.Marshal(contract.AdapterError{
		Code:    contract.ErrorCodeCursorExpired,
		Message: "cursor expired",
	})
	script := writeTestScript(t, fmt.Sprintf(`
cat >/dev/null
printf '%%s\n' %q
exit 1
`, string(errJSON)))

	sup, err := supervisor.New(supervisor.Config{
		Argv: []string{script},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = sup.RunWatch(context.Background(), contract.WatchRequest{SinceCursor: "old"}, nil)
	var exitErr *supervisor.AdapterExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("want AdapterExitError, got %v", err)
	}
	if exitErr.ExitCode != contract.ExitNegative || !exitErr.HasErr || exitErr.Err.Code != contract.ErrorCodeCursorExpired {
		t.Fatalf("unexpected AdapterExitError: %+v", exitErr)
	}
}

func TestRunUnaryExitCodes0Through5(t *testing.T) {
	t.Parallel()
	for code := 1; code <= 5; code++ {
		t.Run(fmt.Sprintf("exit-%d", code), func(t *testing.T) {
			t.Parallel()
			body := "cat >/dev/null\n"
			if code == 1 {
				body += `echo '{"code":"not_found","message":"missing"}'` + "\n"
			} else {
				body += "echo 'diag' >&2\n"
			}
			body += fmt.Sprintf("exit %d\n", code)
			script := writeTestScript(t, body)
			sup, err := supervisor.New(supervisor.Config{Argv: []string{script}})
			if err != nil {
				t.Fatal(err)
			}
			var res contract.CapabilitiesResult
			err = sup.RunUnary(context.Background(), contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{}, contract.KindCapabilitiesResult, &res)
			var exitErr *supervisor.AdapterExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("want AdapterExitError, got %v", err)
			}
			if exitErr.ExitCode != code {
				t.Fatalf("ExitCode = %d, want %d", exitErr.ExitCode, code)
			}
			if code == 1 && (!exitErr.HasErr || exitErr.Err.Code != contract.ErrorCodeNotFound) {
				t.Fatalf("expected structured AdapterError on exit 1, got %+v", exitErr)
			}
		})
	}
}
