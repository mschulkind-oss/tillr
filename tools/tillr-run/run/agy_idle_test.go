package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestAgyMaxIdleTimeout(t *testing.T) {
	for _, tc := range []struct {
		name         string
		maxIdle      time.Duration
		heartbeat    bool
		outputReset  bool
		disable      bool
		wantTimedOut bool
	}{
		{name: "idle stream stalls", maxIdle: time.Minute, wantTimedOut: true},
		{name: "active output resets idle clock", maxIdle: time.Minute, outputReset: true},
		{name: "proc-exec heartbeat resets idle clock with derived trace dir", maxIdle: time.Minute, heartbeat: true},
		{name: "zero disables idle watchdog", disable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			t.Setenv("TILLR_TRACE_DIR", "")
			t.Setenv("TILLR_REPO_ROOT", dir)
			ready, finish := filepath.Join(dir, "ready"), filepath.Join(dir, "finish")
			outputGate := filepath.Join(dir, "output")
			adapter := filepath.Join(dir, "run-agy")
			script := "#!/bin/sh\nprintf ready > \"$READY_FILE\"\n"
			if tc.outputReset {
				script += "while [ ! -e \"$OUTPUT_GATE\" ]; do :; done\nprintf output\n"
			}
			script += "while [ ! -e \"$FINISH_FILE\" ]; do :; done\n"
			if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			resetCh := make(chan chan time.Time, 8)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()
			req := run.Request{RunID: "agy-idle", LaneID: "lane-idle", Backend: "agy", Command: []string{adapter}, WorkingDir: "."}
			laneRoot := filepath.Join(dir, "lanes")
			t.Setenv("READY_FILE", ready)
			t.Setenv("FINISH_FILE", finish)
			t.Setenv("OUTPUT_GATE", outputGate)
			done := make(chan struct {
				payload []byte
				err     error
			}, 1)
			go func() {
				env, err := run.Exec(ctx, s, req, run.ExecOptions{
					LaneRoot: laneRoot, Now: time.Now().UTC(), MaxIdleTimeout: tc.maxIdle,
					SilenceTimeout: -1, PausePoll: 10 * time.Millisecond,
					SilenceAfter: func(time.Duration) <-chan time.Time {
						ch := make(chan time.Time, 1)
						resetCh <- ch
						return ch
					},
				})
				done <- struct {
					payload []byte
					err     error
				}{env.Payload, err}
			}()

			var timer chan time.Time
			if !tc.disable {
				select {
				case timer = <-resetCh:
				case <-ctx.Done():
					t.Fatal("timed out waiting for initial idle timer")
				}
			}
			for {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				select {
				case result := <-done:
					t.Fatalf("run ended before adapter was ready: %v", result.err)
				case <-ctx.Done():
					t.Fatal("timed out waiting for adapter readiness")
				default:
				}
			}

			if tc.outputReset {
				if err := os.WriteFile(outputGate, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				logPath := filepath.Join(laneRoot, req.LaneID, req.RunID+".log")
				for {
					log, _ := os.ReadFile(logPath)
					if strings.Contains(string(log), "output") {
						break
					}
					select {
					case result := <-done:
						t.Fatalf("run ended before output was observed: %v", result.err)
					case <-ctx.Done():
						t.Fatal("timed out waiting for output")
					default:
						runtime.Gosched()
					}
				}
				timer <- time.Now()
				select {
				case timer = <-resetCh:
				case result := <-done:
					t.Fatalf("output did not reset the idle watchdog: %v", result.err)
				case <-ctx.Done():
					t.Fatal("timed out waiting for output timer reset")
				}
			} else if tc.heartbeat {
				logPath := filepath.Join(laneRoot, req.LaneID, req.RunID+".log")
				if info, err := os.Stat(logPath); err != nil || info.Size() != 0 {
					t.Fatalf("run.log is not empty during heartbeat progress: info=%v err=%v", info, err)
				}
				traceDir := filepath.Join(dir, ".tillr", "loop", req.RunID)
				if err := os.MkdirAll(traceDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(traceDir, "proc-exec.jsonl"), []byte("heartbeat\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				timer <- time.Now()
				select {
				case timer = <-resetCh:
				case result := <-done:
					t.Fatalf("heartbeat did not reset the idle watchdog: %v", result.err)
				case <-ctx.Done():
					t.Fatal("timed out waiting for heartbeat timer reset")
				}
			} else if tc.wantTimedOut {
				timer <- time.Now()
			} else {
				if len(resetCh) != 0 {
					t.Fatal("disabled idle watchdog unexpectedly armed a timer")
				}
			}
			if !tc.wantTimedOut {
				if err := os.WriteFile(finish, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			result := <-done
			if result.err != nil {
				t.Fatal(result.err)
			}
			var rec run.Record
			if err := json.Unmarshal(result.payload, &rec); err != nil {
				t.Fatal(err)
			}
			if got := rec.EndCause == run.EndStreamSilence; got != tc.wantTimedOut {
				t.Fatalf("state=%q end_cause=%q, timed out=%v; want timed out=%v", rec.State, rec.EndCause, got, tc.wantTimedOut)
			}
		})
	}
}
