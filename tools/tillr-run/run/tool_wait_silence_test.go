package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestSilenceWatchdogDuringLongToolWait covers TILLR-401: Pi writes nothing to its stream while a
// bash tool call waits on a remote job. The shell runs in its own session, as Pi starts it, so the
// worker's process group shows no CPU either. The run's wall bounds such a call, not the silence
// watchdog; every other kind of quiet still ends as stream-silence.
func TestSilenceWatchdogDuringLongToolWait(t *testing.T) {
	const (
		bashStart = `echo '{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"sleep 1500"}}'` + "\n"
		bashEnd   = `echo '{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash"}'` + "\n"
		stall     = `echo '{"type":"tool_call_stall"}'` + "\n"
	)
	// A race-instrumented wrapper sleeps for a second at exit by default, which is longer than
	// this test's threshold and is not the tool wait under test.
	t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	for _, tc := range []struct {
		name   string
		script string
		wall   time.Duration
		state  string
		cause  string
	}{
		{
			name:   "bash call in flight outlives the silence threshold",
			script: bashStart + stall + "setsid -w sleep 1.5\n" + bashEnd,
			wall:   time.Minute,
			state:  run.StateExited,
			cause:  run.EndNormalExit,
		},
		{
			name:   "the wall still ends a bash call that never returns",
			script: bashStart + "setsid -w sleep 300\n",
			wall:   1500 * time.Millisecond,
			state:  run.StateTimedOut,
			cause:  run.EndTimeLimit,
		},
		{
			name:   "silence after the bash call returned is a stall",
			script: bashStart + bashEnd + "sleep 300\n",
			wall:   time.Minute,
			state:  run.StateTimedOut,
			cause:  run.EndStreamSilence,
		},
		{
			name:   "a call left open by an ended turn is a stall",
			script: bashStart + `echo '{"type":"agent_end"}'` + "\nsleep 300\n",
			wall:   time.Minute,
			state:  run.StateTimedOut,
			cause:  run.EndStreamSilence,
		},
		{
			name:   "a quiet tool other than bash is a stall",
			script: `echo '{"type":"tool_execution_start","toolCallId":"c1","toolName":"subagent"}'` + "\nsleep 300\n",
			wall:   time.Minute,
			state:  run.StateTimedOut,
			cause:  run.EndStreamSilence,
		},
		{
			name:   "without a wall the watchdog stays the bound",
			script: bashStart + "sleep 300\n",
			state:  run.StateTimedOut,
			cause:  run.EndStreamSilence,
		},
		{
			name: "commands traced in proc-exec.jsonl count as progress without a wall",
			script: bashStart + "setsid -w sh -c 'for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do " +
				"echo {} >> \"$TILLR_TRACE_DIR/proc-exec.jsonl\"; sleep 0.1; done'\n" + bashEnd,
			state: run.StateExited,
			cause: run.EndNormalExit,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := scratch(t)
			s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			t.Setenv("TILLR_TRACE_DIR", dir)
			adapter := filepath.Join(dir, "run-stub")
			if err := os.WriteFile(adapter, []byte("#!/bin/sh\n"+tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()
			env, err := run.Exec(ctx, s, run.Request{
				RunID:      "run-tool-wait",
				LaneID:     "lane-tool-wait",
				Backend:    "stub",
				Command:    []string{adapter},
				WorkingDir: ".",
				TimeoutMS:  int(tc.wall / time.Millisecond),
			}, run.ExecOptions{
				LaneRoot:       filepath.Join(dir, "lanes"),
				Now:            time.Now().UTC(),
				SilenceTimeout: 500 * time.Millisecond,
				PausePoll:      20 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			var rec run.Record
			if err := json.Unmarshal(env.Payload, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.State != tc.state || rec.EndCause != tc.cause {
				t.Fatalf("state=%q end_cause=%q, want %q/%q", rec.State, rec.EndCause, tc.state, tc.cause)
			}
		})
	}
}
