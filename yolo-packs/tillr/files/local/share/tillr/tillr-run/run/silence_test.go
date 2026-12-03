package run_test

import (
	"context"
	"encoding/json"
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
		SilenceTimeout: 120 * time.Millisecond,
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

func TestSilenceWatchdogDoesNotTriggerWhileOutputContinues(t *testing.T) {
	dir := scratch(t)
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	adapter := filepath.Join(dir, "run-active")
	// Script writes 8 lines spaced 35ms apart (~280ms total), exceeding the 100ms
	// silence threshold in total duration while never staying silent for 100ms.
	script := "#!/bin/sh\n" +
		"i=0\n" +
		"while [ $i -lt 8 ]; do\n" +
		"  echo \"tick $i\"\n" +
		"  i=$((i + 1))\n" +
		"  sleep 0.035\n" +
		"done\n" +
		"exit 0\n"
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	req := run.Request{
		RunID:      "run-active",
		LaneID:     "lane-active",
		Backend:    "stub",
		Command:    []string{adapter},
		WorkingDir: ".",
		TimeoutMS:  0,
	}
	opts := run.ExecOptions{
		LaneRoot:       filepath.Join(dir, "lanes"),
		Now:            time.Now().UTC(),
		SilenceTimeout: 120 * time.Millisecond,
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

		adapter := filepath.Join(dir, "run-unbounded")
		readyFile := filepath.Join(dir, "ready")
		finishFile := filepath.Join(dir, "finish")
		// Script emits output every 30ms until the test creates finishFile.
		script := "#!/bin/sh\n" +
			"echo started\n" +
			"touch \"" + readyFile + "\"\n" +
			"while [ ! -f \"" + finishFile + "\" ]; do\n" +
			"  echo heartbeat\n" +
			"  sleep 0.03\n" +
			"done\n" +
			"exit 0\n"
		if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		req := run.Request{
			RunID:      "run-drw1-unbounded",
			LaneID:     "lane-drw1",
			Backend:    "stub",
			Command:    []string{adapter},
			WorkingDir: ".",
			TimeoutMS:  0,
		}
		opts := run.ExecOptions{
			LaneRoot:       filepath.Join(dir, "lanes"),
			Now:            time.Now().UTC(),
			SilenceTimeout: 200 * time.Millisecond,
			PausePoll:      15 * time.Millisecond,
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

		// Let it run past SilenceTimeout while keeping output alive (8+ heartbeats at 30ms each > 200ms).
		logPath := filepath.Join(dir, "lanes", "lane-drw1", "run-drw1-unbounded.log")
		for {
			rawLog, _ := os.ReadFile(logPath)
			if strings.Count(string(rawLog), "heartbeat") >= 8 {
				break
			}
			select {
			case res := <-done:
				t.Fatalf("run ended prematurely: %v", res.err)
			case <-ctx.Done():
				t.Fatal("timed out waiting for heartbeats")
			default:
				runtime.Gosched()
			}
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
