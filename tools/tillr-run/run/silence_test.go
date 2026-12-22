package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHelperSilenceProcess(t *testing.T) {
	if os.Getenv("GO_WANT_SILENCE_HELPER") != "1" {
		return
	}
	switch os.Getenv("TILLR_SILENCE_MODE") {
	case "active":
		stepDir := os.Getenv("TILLR_SILENCE_STEP_DIR")
		for i := 0; i < 4; i++ {
			fmt.Printf("tick %d\n", i)
			if i < 3 {
				stepFile := filepath.Join(stepDir, fmt.Sprintf("step-%d", i))
				for {
					if _, err := os.Stat(stepFile); err == nil {
						break
					}
					runtime.Gosched()
				}
			}
		}
	case "busy":
		readyFile := os.Getenv("TILLR_SILENCE_READY")
		finishFile := os.Getenv("TILLR_SILENCE_FINISH")
		if err := os.WriteFile(readyFile, nil, 0o644); err != nil {
			os.Exit(2)
		}
		var work uint64
		for {
			work++
			if work%10000 != 0 {
				continue
			}
			if _, err := os.Stat(finishFile); err == nil {
				break
			}
			runtime.Gosched()
		}
	case "unbounded":
		readyFile := os.Getenv("TILLR_SILENCE_READY")
		finishFile := os.Getenv("TILLR_SILENCE_FINISH")
		fmt.Println("started")
		if err := os.WriteFile(readyFile, nil, 0o644); err != nil {
			os.Exit(2)
		}
		fmt.Println("heartbeat")
		for {
			if _, err := os.Stat(finishFile); err == nil {
				break
			}
			runtime.Gosched()
		}
	default:
		os.Exit(1)
	}
	os.Exit(0)
}

func TestSilenceWatchdogTerminatesWedgedProcessGroupAndDetachedChild(t *testing.T) {
	dir := scratch(t)
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	pidFile := filepath.Join(dir, "child.pid")
	parentPidFile := filepath.Join(dir, "parent.pid")
	adapter := filepath.Join(dir, "run-stub")
	// Parent emits an initial line, spawns a detached background child (simulating
	// a wedged subagent), and then goes completely silent on stdout/stderr.
	script := "#!/bin/sh\n" +
		"echo '{\"type\":\"tool_call_stall\"}' \n" +
		"echo $$ > \"" + parentPidFile + "\"\n" +
		"setsid sleep 300 >/dev/null 2>&1 &\n" +
		"echo $! > \"" + pidFile + "\"\n" +
		"sleep 300\n"
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	root := filepath.Join(dir, "lanes")
	req := run.Request{
		RunID:      "run-silence-kill",
		LaneID:     "lane-silence",
		Backend:    "stub",
		Command:    []string{adapter},
		WorkingDir: ".",
		TimeoutMS:  0,
	}
	opts := run.ExecOptions{
		LaneRoot:       root,
		Now:            time.Now().UTC(),
		SilenceTimeout: 300 * time.Millisecond,
		PausePoll:      20 * time.Millisecond,
	}
	env, err := run.Exec(ctx, s, req, opts)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.State != run.StateTimedOut {
		t.Fatalf("state = %q, want %q", rec.State, run.StateTimedOut)
	}
	if rec.EndCause != run.EndStreamSilence {
		t.Fatalf("end_cause = %q, want %q", rec.EndCause, run.EndStreamSilence)
	}
	if rec.ExitCode != nil {
		t.Fatalf("exit_code = %v, want nil", *rec.ExitCode)
	}
	if rec.StatedEnding != nil {
		t.Fatalf("stated_ending = %+v, want nil", rec.StatedEnding)
	}

	// Verify the lane was released.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var laneState string
		var runID, leasedUntil *string
		if err := r.QueryRow(`SELECT state, run_id, leased_until FROM lanes WHERE lane_id = ?`, "lane-silence").Scan(&laneState, &runID, &leasedUntil); err != nil {
			return err
		}
		if laneState != run.LaneStateIdle || runID != nil || leasedUntil != nil {
			t.Fatalf("lane after silence kill: state=%q run_id=%v leased_until=%v, want idle/nil/nil", laneState, runID, leasedUntil)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify both parent and detached child processes were terminated.
	for _, pf := range []string{parentPidFile, pidFile} {
		raw, err := os.ReadFile(pf)
		if err != nil {
			t.Fatalf("reading %s: %v", pf, err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			t.Fatalf("parsing %s: %v", pf, err)
		}
		t.Cleanup(func() { proctest.Kill(t, pid) })
		deadline := time.Now().Add(hangGuard)
		for time.Now().Before(deadline) {
			if !proctest.Alive(t, pid) {
				break
			}
			runtime.Gosched()
		}
		if proctest.Alive(t, pid) {
			t.Fatalf("process %d (%s) survived silence watchdog kill", pid, pf)
		}
	}
}

func TestSilenceWatchdogDoesNotTriggerWhileProcessTreeIsBusy(t *testing.T) {
	dir := scratch(t)
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	readyFile := filepath.Join(dir, "ready")
	finishFile := filepath.Join(dir, "finish")
	t.Setenv("GO_WANT_SILENCE_HELPER", "1")
	t.Setenv("TILLR_SILENCE_MODE", "busy")
	t.Setenv("TILLR_SILENCE_READY", readyFile)
	t.Setenv("TILLR_SILENCE_FINISH", finishFile)
	// A race-instrumented binary sleeps for one second after os.Exit by default.
	// That is instrumentation quiescence, not process-tree work, and would be a
	// legitimate stream-silence timeout after the helper has finished its work.
	gorace := strings.TrimSpace(os.Getenv("GORACE"))
	if gorace != "" {
		gorace += " "
	}
	t.Setenv("GORACE", gorace+"atexit_sleep_ms=0")

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	req := run.Request{
		RunID:      "run-silent-busy",
		LaneID:     "lane-silent-busy",
		Backend:    "stub",
		Command:    []string{self, "-test.run=^TestHelperSilenceProcess$"},
		WorkingDir: ".",
		TimeoutMS:  0,
	}
	opts := run.ExecOptions{
		LaneRoot:       filepath.Join(dir, "lanes"),
		Now:            time.Now().UTC(),
		SilenceTimeout: 200 * time.Millisecond,
		PausePoll:      10 * time.Millisecond,
	}
	type result struct {
		payload []byte
		err     error
	}
	done := make(chan result, 1)
	go func() {
		env, err := run.Exec(ctx, s, req, opts)
		done <- result{payload: env.Payload, err: err}
	}()

	for {
		if _, err := os.Stat(readyFile); err == nil {
			break
		}
		select {
		case res := <-done:
			t.Fatalf("run ended before the busy child was ready: %v", res.err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for the busy child")
		default:
			runtime.Gosched()
		}
	}

	// Wait for several silence windows. No stdout or stderr is emitted, but the
	// process group remains busy and repeatedly advances its CPU counters.
	time.Sleep(600 * time.Millisecond)
	select {
	case res := <-done:
		t.Fatalf("busy silent process was killed: %v", res.err)
	default:
	}
	if err := os.WriteFile(finishFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	res := <-done
	if res.err != nil {
		t.Fatalf("Exec: %v", res.err)
	}
	var rec run.Record
	if err := json.Unmarshal(res.payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.State != run.StateExited || rec.EndCause != run.EndNormalExit {
		t.Fatalf("got state=%q end_cause=%q, want exited/normal-exit", rec.State, rec.EndCause)
	}
	logRaw, err := os.ReadFile(filepath.Join(dir, "lanes", "lane-silent-busy", "run-silent-busy.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(logRaw)) != "" {
		t.Fatalf("busy child unexpectedly wrote output: %q", logRaw)
	}
}

func TestSilenceWatchdogDoesNotTriggerWhileOutputContinues(t *testing.T) {
	dir := scratch(t)
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stepDir := filepath.Join(dir, "steps")
	if err := os.MkdirAll(stepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GO_WANT_SILENCE_HELPER", "1")
	t.Setenv("TILLR_SILENCE_MODE", "active")
	t.Setenv("TILLR_SILENCE_STEP_DIR", stepDir)

	resetCh := make(chan chan time.Time, 16)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	req := run.Request{
		RunID:      "run-active",
		LaneID:     "lane-active",
		Backend:    "stub",
		Command:    []string{self, "-test.run=^TestHelperSilenceProcess$"},
		WorkingDir: ".",
		TimeoutMS:  0,
	}
	opts := run.ExecOptions{
		LaneRoot:       filepath.Join(dir, "lanes"),
		Now:            time.Now().UTC(),
		SilenceTimeout: 120 * time.Millisecond,
		PausePoll:      10 * time.Millisecond,
		SilenceAfter: func(time.Duration) <-chan time.Time {
			ch := make(chan time.Time, 1)
			resetCh <- ch
			return ch
		},
	}
	type result struct {
		payload []byte
		err     error
	}
	done := make(chan result, 1)
	go func() {
		env, err := run.Exec(ctx, s, req, opts)
		done <- result{payload: env.Payload, err: err}
	}()

	// Initial timer channel from newSilenceWatchdog.
	var prevCh chan time.Time
	select {
	case prevCh = <-resetCh:
	case res := <-done:
		t.Fatalf("run ended before initial silence timer: %v", res.err)
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial silence timer")
	}

	logPath := filepath.Join(dir, "lanes", "lane-active", "run-active.log")
	for i := 0; i < 3; i++ {
		wantLine := fmt.Sprintf("tick %d", i)
		for {
			rawLog, _ := os.ReadFile(logPath)
			if strings.Contains(string(rawLog), wantLine) {
				break
			}
			select {
			case res := <-done:
				t.Fatalf("run ended prematurely before %q: %v", wantLine, res.err)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %q", wantLine)
			default:
				runtime.Gosched()
			}
		}
		// Fire the previous timer channel after output is present: if PausePoll hasn't
		// already reset the watchdog, waitForPause must observe progress and reset it
		// rather than timing out.
		select {
		case prevCh <- time.Now():
		default:
		}
		select {
		case prevCh = <-resetCh:
		case res := <-done:
			t.Fatalf("run ended prematurely waiting for watchdog reset %d: %v", i, res.err)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for watchdog reset %d", i)
		}
		if err := os.WriteFile(filepath.Join(stepDir, fmt.Sprintf("step-%d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	res := <-done
	if res.err != nil {
		t.Fatalf("Exec: %v", res.err)
	}
	var rec run.Record
	if err := json.Unmarshal(res.payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.State != run.StateExited {
		t.Fatalf("state = %q, want %q", rec.State, run.StateExited)
	}
	if rec.EndCause != run.EndNormalExit {
		t.Fatalf("end_cause = %q, want %q", rec.EndCause, run.EndNormalExit)
	}
	if rec.ExitCode == nil || *rec.ExitCode != 0 {
		t.Fatalf("exit_code = %v, want 0", rec.ExitCode)
	}
}

func TestSilenceWatchdogPreservesDRW1UnboundedWall(t *testing.T) {
	t.Run("timeout_ms=0 remains unbounded with NULL leased_until", func(t *testing.T) {
		dir := scratch(t)
		s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		readyFile := filepath.Join(dir, "ready")
		finishFile := filepath.Join(dir, "finish")
		t.Setenv("GO_WANT_SILENCE_HELPER", "1")
		t.Setenv("TILLR_SILENCE_MODE", "unbounded")
		t.Setenv("TILLR_SILENCE_READY", readyFile)
		t.Setenv("TILLR_SILENCE_FINISH", finishFile)

		resetCh := make(chan chan time.Time, 16)
		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		req := run.Request{
			RunID:      "run-drw1-unbounded",
			LaneID:     "lane-drw1",
			Backend:    "stub",
			Command:    []string{self, "-test.run=^TestHelperSilenceProcess$"},
			WorkingDir: ".",
			TimeoutMS:  0,
		}
		opts := run.ExecOptions{
			LaneRoot:       filepath.Join(dir, "lanes"),
			Now:            time.Now().UTC(),
			SilenceTimeout: 200 * time.Millisecond,
			PausePoll:      10 * time.Millisecond,
			SilenceAfter: func(time.Duration) <-chan time.Time {
				ch := make(chan time.Time, 1)
				resetCh <- ch
				return ch
			},
		}
		type result struct {
			payload []byte
			err     error
		}
		done := make(chan result, 1)
		go func() {
			env, err := run.Exec(ctx, s, req, opts)
			done <- result{payload: env.Payload, err: err}
		}()

		var prevCh chan time.Time
		select {
		case prevCh = <-resetCh:
		case res := <-done:
			t.Fatalf("run ended before initial silence timer: %v", res.err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for initial silence timer")
		}

		for {
			if _, err := os.Stat(readyFile); err == nil {
				break
			}
			select {
			case res := <-done:
				t.Fatalf("run ended prematurely: %v", res.err)
			case <-ctx.Done():
				t.Fatal("timed out waiting for readyFile")
			default:
				runtime.Gosched()
			}
		}

		// While running with TimeoutMS == 0, leased_until must be NULL (D-RW1).
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var leasedUntil *int64
			if err := r.QueryRow(`SELECT leased_until FROM lanes WHERE lane_id = ?`, "lane-drw1").Scan(&leasedUntil); err != nil {
				return err
			}
			if leasedUntil != nil {
				t.Fatalf("leased_until = %d, want NULL for unbounded TimeoutMS=0", *leasedUntil)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// Wait for heartbeat output, then fire the silence timer channel to prove
		// progress resets the watchdog rather than terminating the unbounded run.
		logPath := filepath.Join(dir, "lanes", "lane-drw1", "run-drw1-unbounded.log")
		for {
			rawLog, _ := os.ReadFile(logPath)
			if strings.Contains(string(rawLog), "heartbeat") {
				break
			}
			select {
			case res := <-done:
				t.Fatalf("run ended prematurely: %v", res.err)
			case <-ctx.Done():
				t.Fatal("timed out waiting for heartbeat")
			default:
				runtime.Gosched()
			}
		}
		select {
		case prevCh <- time.Now():
		default:
		}
		select {
		case <-resetCh:
		case res := <-done:
			t.Fatalf("run ended prematurely waiting for watchdog reset: %v", res.err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for watchdog reset")
		}
		if err := os.WriteFile(finishFile, nil, 0o644); err != nil {
			t.Fatal(err)
		}

		res := <-done
		if res.err != nil {
			t.Fatalf("Exec: %v", res.err)
		}
		var rec run.Record
		if err := json.Unmarshal(res.payload, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.State != run.StateExited || rec.EndCause != run.EndNormalExit {
			t.Fatalf("got state=%q end_cause=%q, want exited/normal-exit", rec.State, rec.EndCause)
		}
	})

	t.Run("explicit timeout_ms>0 still terminates process group with time-limit", func(t *testing.T) {
		dir := scratch(t)
		s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		pidFile := filepath.Join(dir, "wall-child.pid")
		adapter := filepath.Join(dir, "run-walled")
		script := "#!/bin/sh\n" +
			"setsid sleep 300 >/dev/null 2>&1 &\n" +
			"echo $! > \"" + pidFile + "\"\n" +
			"while true; do echo tick; sleep 0.02; done\n"
		if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		req := run.Request{
			RunID:      "run-drw1-walled",
			LaneID:     "lane-drw1-walled",
			Backend:    "stub",
			Command:    []string{adapter},
			WorkingDir: ".",
			TimeoutMS:  100,
		}
		opts := run.ExecOptions{
			LaneRoot:       filepath.Join(dir, "lanes"),
			Now:            time.Now().UTC(),
			SilenceTimeout: 10 * time.Second,
			PausePoll:      15 * time.Millisecond,
		}
		env, err := run.Exec(ctx, s, req, opts)
		if err != nil {
			t.Fatalf("Exec: %v", err)
		}
		var rec run.Record
		if err := json.Unmarshal(env.Payload, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.State != run.StateTimedOut || rec.EndCause != run.EndTimeLimit {
			t.Fatalf("got state=%q end_cause=%q, want timed-out/time-limit", rec.State, rec.EndCause)
		}
		if rec.ExitCode != nil {
			t.Fatalf("exit_code = %v, want nil", *rec.ExitCode)
		}
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil {
				t.Cleanup(func() { proctest.Kill(t, pid) })
				deadline := time.Now().Add(hangGuard)
				for time.Now().Before(deadline) {
					if !proctest.Alive(t, pid) {
						return
					}
					runtime.Gosched()
				}
				t.Fatalf("child %d survived explicit wall timeout", pid)
			}
		}
	})
}

func TestSilenceDialectBufferedEnvelopeLiveness(t *testing.T) {
	for _, tc := range []struct {
		backend string
		adapter string
		want    bool
	}{
		{"agy", "run-agy", true},
		{"agy-build", "/bin/custom", true},
		{"custom", "/path/to/run-agy", true},
		{"pi", "run-pi", false},
		{"claude", "run-claude", false},
		{"muse", "run-muse", false},
		{"command", "/bin/sh", false},
	} {
		if got := run.IsBufferedEnvelopeBackend(tc.backend, tc.adapter); got != tc.want {
			t.Errorf("IsBufferedEnvelopeBackend(%q, %q) = %v, want %v", tc.backend, tc.adapter, got, tc.want)
		}
	}

	// An active buffered-envelope backend that writes 0 bytes to stdout while
	// emitting progress events must survive past SilenceTimeout and complete
	// normally rather than being killed with stream-silence.
	dir := scratch(t)
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	adapter := filepath.Join(dir, "run-agy")
	script := "#!/bin/sh\n" +
		"i=0\n" +
		"while [ \"$i\" -lt 8 ]; do\n" +
		"  printf 'step-%d\\n' \"$i\" >> \"$TILLR_PROGRESS_FILE\"\n" +
		"  i=$((i + 1))\n" +
		"  sleep 0.05\n" +
		"done\n"
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	req := run.Request{
		RunID:      "run-buffered-active",
		LaneID:     "lane-buffered-active",
		Backend:    "agy",
		Command:    []string{adapter},
		WorkingDir: ".",
		TimeoutMS:  5000,
	}
	opts := run.ExecOptions{
		LaneRoot:       filepath.Join(dir, "lanes"),
		Now:            time.Now().UTC(),
		SilenceTimeout: 150 * time.Millisecond,
		PausePoll:      20 * time.Millisecond,
	}
	env, err := run.Exec(ctx, s, req, opts)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.State != run.StateExited || rec.EndCause == run.EndStreamSilence {
		t.Fatalf("buffered-envelope active run killed prematurely: state=%q end_cause=%q", rec.State, rec.EndCause)
	}
}

// A buffered-envelope adapter writes nothing to run.log while it works. Byte-stream
// silence must not end it; the wall timeout is what bounds it.
func TestSilenceBufferedEnvelopeSilentRunIsNotStreamSilence(t *testing.T) {
	dir := scratch(t)
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	adapter := filepath.Join(dir, "run-agy")
	if err := os.WriteFile(adapter, []byte("#!/bin/sh\nsleep 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	req := run.Request{
		RunID:      "run-buffered-silent",
		LaneID:     "lane-buffered-silent",
		Backend:    "agy",
		Command:    []string{adapter},
		WorkingDir: ".",
		TimeoutMS:  10000,
	}
	opts := run.ExecOptions{
		LaneRoot:       filepath.Join(dir, "lanes"),
		Now:            time.Now().UTC(),
		SilenceTimeout: 100 * time.Millisecond,
		PausePoll:      20 * time.Millisecond,
	}
	env, err := run.Exec(ctx, s, req, opts)
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.EndCause == run.EndStreamSilence {
		t.Fatalf("silent buffered-envelope run killed by stream-silence: state=%q", rec.State)
	}
}
