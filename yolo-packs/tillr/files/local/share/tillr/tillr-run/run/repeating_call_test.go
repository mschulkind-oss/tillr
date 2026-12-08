package run_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// The fixtures are cut from the two pi runs of 2026-11-19 that repeated one read hundreds
// of times: nine consecutive calls each, from just before the loop began, followed by the
// `loop_detected` event pi now emits when it ends such a session (synthetic: those runs
// predate it) and the run's end.
func repeatingFixture(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "backends", "pi", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func statusRun(t *testing.T, s *store.Store, runID string) run.Record {
	t.Helper()
	var rec run.Record
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		status, found, err := run.StatusRecord(r, runID)
		if err != nil || !found {
			return fmt.Errorf("status of %s: found=%v err=%v", runID, found, err)
		}
		var body struct {
			Run run.Record `json:"run"`
		}
		if err := json.Unmarshal(status.Payload, &body); err != nil {
			return err
		}
		rec = body.Run
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestALoopDetectedStreamEndsAsRepeatingCall(t *testing.T) {
	for _, tc := range []struct{ fixture, args string }{
		{"repeating-call-request-b13084fe3e.jsonl", `{"limit":80,"offset":300,"path":"tools/tillr-drain/drain/pass.go"}`},
		{"repeating-call-landing-call-delivery-tests.jsonl", `{"limit":80,"offset":300,"path":"tools/tillr-drain/drain/landing_call_test.go"}`},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			s, root := leaseFixture(t)
			env, err := run.Exec(context.Background(), s, run.Request{RunID: "run-loop", LaneID: "lane-loop", Backend: "fixture", Command: []string{"/bin/cat", repeatingFixture(t, tc.fixture)}, WorkingDir: "."}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			var rec run.Record
			if err := json.Unmarshal(env.Payload, &rec); err != nil {
				t.Fatal(err)
			}
			want := run.RepeatingCall{Tool: "read", Args: tc.args, ArgsDigest: fmt.Sprintf("%x", sha256.Sum256([]byte(tc.args))), Streak: 6}
			for name, got := range map[string]run.Record{"record": rec, "status": statusRun(t, s, "run-loop")} {
				if got.EndCause != run.EndRepeatingCall || got.State != run.StateExited || got.ExitCode == nil || *got.ExitCode != 0 {
					t.Errorf("%s: cause %q state %q exit %v, want repeating-call, exited 0", name, got.EndCause, got.State, got.ExitCode)
				}
				if got.RepeatingCall == nil || *got.RepeatingCall != want {
					t.Errorf("%s: repeating call %+v, want %+v", name, got.RepeatingCall, want)
				}
			}
		})
	}
}

func TestAStreamWithoutLoopDetectedIsAnOrdinaryExit(t *testing.T) {
	s, root := leaseFixture(t)
	dir := t.TempDir()
	stream := filepath.Join(dir, "healthy.jsonl")
	// The same real calls, without the event: repeated reads alone are not this cause.
	body, err := os.ReadFile(repeatingFixture(t, "repeating-call-request-b13084fe3e.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var kept []byte
	for _, line := range splitLines(body) {
		var e struct{ Type string }
		if json.Unmarshal(line, &e) == nil && e.Type == run.LoopDetectedEvent {
			continue
		}
		kept = append(append(kept, line...), '\n')
	}
	if err := os.WriteFile(stream, kept, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Exec(context.Background(), s, run.Request{RunID: "run-plain", LaneID: "lane-plain", Backend: "fixture", Command: []string{"/bin/cat", stream}, WorkingDir: "."}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	got := statusRun(t, s, "run-plain")
	if got.EndCause != run.EndNormalExit || got.RepeatingCall != nil {
		t.Errorf("cause %q repeating %+v, want normal-exit and none", got.EndCause, got.RepeatingCall)
	}
}

func splitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, c := range b {
		if c == '\n' {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

func TestARepeatingCallRecordMustNameItsCall(t *testing.T) {
	zero := 0
	base := run.Record{RunID: "run-x", LaneID: "lane-x", Backend: "fixture", State: run.StateExited, ExitCode: &zero,
		StartedAt: "2026-11-19T00:00:00Z", FinishedAt: "2026-11-19T00:01:00Z"}
	for name, tc := range map[string]struct {
		mutate func(*run.Record)
		ok     bool
	}{
		"named": {func(r *run.Record) {
			r.EndCause = run.EndRepeatingCall
			r.RepeatingCall = &run.RepeatingCall{Tool: "read", Streak: 6}
		}, true},
		"unnamed": {func(r *run.Record) { r.EndCause = run.EndRepeatingCall }, false},
		"call-wrong-cause": {func(r *run.Record) {
			r.EndCause = run.EndNormalExit
			r.RepeatingCall = &run.RepeatingCall{Tool: "read"}
		}, false},
		"no-tool-shape": {func(r *run.Record) {
			r.EndCause = run.EndRepeatingCall
			r.RepeatingCall = &run.RepeatingCall{Shape: "no-tool", Action: "ended", Streak: 4}
		}, true},
		"recovery-zero-count": {func(r *run.Record) {
			r.EndCause = run.EndNormalExit
			r.LoopRecovery = &run.LoopRecovery{Count: 0, Shape: "identical"}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := leaseFixture(t)
			rec := base
			tc.mutate(&rec)
			body, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			env := record.Envelope{RecordVersion: record.SupportedVersion, Kind: run.RecordKind, ID: "rec-x", Producer: record.Producer{System: record.System, Utility: run.Utility, Version: "test"}, CreatedAt: time.Now().UTC(), Payload: body}
			err = s.WriteTx(context.Background(), func(tx *store.Tx) error { _, err := run.Apply(context.Background(), tx, env); return err })
			if (err == nil) != tc.ok {
				t.Errorf("apply error %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestLoopDetectedRecoveredRecordsRecoveryWithoutEnding(t *testing.T) {
	s, root := leaseFixture(t)
	dir := t.TempDir()
	stream := filepath.Join(dir, "recovered.jsonl")
	lines := []string{
		`{"type":"loop_detected","action":"recovered","shape":"identical","toolName":"read","args":{"path":"a.go"},"streak":6,"tokensBefore":120000,"tokensAfter":45000}`,
		`{"type":"agent_end","messages":[{"role":"assistant","content":[{"type":"text","text":"RESULT: done"}]}]}`,
	}
	if err := os.WriteFile(stream, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := run.Exec(context.Background(), s, run.Request{RunID: "run-rec", LaneID: "lane-rec", Backend: "fixture", Command: []string{"/bin/cat", stream}, WorkingDir: "."}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	wantRecovery := run.LoopRecovery{Count: 1, Shape: "identical", TokensBefore: 120000, TokensAfter: 45000}
	for name, got := range map[string]run.Record{"record": rec, "status": statusRun(t, s, "run-rec")} {
		if got.EndCause != run.EndNormalExit || got.RepeatingCall != nil {
			t.Errorf("%s: cause %q repeating %+v, want normal-exit and none", name, got.EndCause, got.RepeatingCall)
		}
		if got.LoopRecovery == nil || *got.LoopRecovery != wantRecovery {
			t.Errorf("%s: loop recovery %+v, want %+v", name, got.LoopRecovery, wantRecovery)
		}
	}
}

func TestLoopDetectedRecoveredThenEndedRecordsBoth(t *testing.T) {
	s, root := leaseFixture(t)
	dir := t.TempDir()
	stream := filepath.Join(dir, "recovered-then-ended.jsonl")
	lines := []string{
		`{"type":"loop_detected","action":"recovered","shape":"identical","toolName":"read","args":{"path":"a.go"},"streak":6,"tokensBefore":120000,"tokensAfter":45000}`,
		`{"type":"loop_detected","action":"ended","shape":"no-tool","toolName":"","args":null,"streak":5}`,
	}
	if err := os.WriteFile(stream, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := run.Exec(context.Background(), s, run.Request{RunID: "run-both", LaneID: "lane-both", Backend: "fixture", Command: []string{"/bin/cat", stream}, WorkingDir: "."}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	wantRecovery := run.LoopRecovery{Count: 1, Shape: "identical", TokensBefore: 120000, TokensAfter: 45000}
	wantCall := run.RepeatingCall{Tool: "", Args: "null", ArgsDigest: fmt.Sprintf("%x", sha256.Sum256([]byte("null"))), Streak: 5, Action: "ended", Shape: "no-tool"}
	for name, got := range map[string]run.Record{"record": rec, "status": statusRun(t, s, "run-both")} {
		if got.EndCause != run.EndRepeatingCall || got.State != run.StateExited {
			t.Errorf("%s: cause %q state %q, want repeating-call exited", name, got.EndCause, got.State)
		}
		if got.LoopRecovery == nil || *got.LoopRecovery != wantRecovery {
			t.Errorf("%s: loop recovery %+v, want %+v", name, got.LoopRecovery, wantRecovery)
		}
		if got.RepeatingCall == nil || *got.RepeatingCall != wantCall {
			t.Errorf("%s: repeating call %+v, want %+v", name, got.RepeatingCall, wantCall)
		}
	}
}

func TestLoopDetectedEndedTerminatesLiveHarness(t *testing.T) {
	s, root := leaseFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	script := `printf '{"type":"loop_detected","action":"ended","shape":"no-tool","toolName":"","args":null,"streak":5}\n'; sleep 60`
	env, err := run.Exec(ctx, s, run.Request{
		RunID:      "run-live-loop",
		LaneID:     "lane-live-loop",
		Backend:    "fixture",
		Command:    []string{"/bin/sh", "-c", script},
		WorkingDir: ".",
	}, run.ExecOptions{
		LaneRoot:  filepath.Join(root, "lanes"),
		Now:       time.Now().UTC(),
		PausePoll: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	wantCall := run.RepeatingCall{Tool: "", Args: "null", ArgsDigest: fmt.Sprintf("%x", sha256.Sum256([]byte("null"))), Streak: 5, Action: "ended", Shape: "no-tool"}
	for name, got := range map[string]run.Record{"record": rec, "status": statusRun(t, s, "run-live-loop")} {
		if got.EndCause != run.EndRepeatingCall || got.State != run.StateExited {
			t.Errorf("%s: cause %q state %q, want repeating-call exited", name, got.EndCause, got.State)
		}
		if got.RepeatingCall == nil || *got.RepeatingCall != wantCall {
			t.Errorf("%s: repeating call %+v, want %+v", name, got.RepeatingCall, wantCall)
		}
	}
}

func TestLoopDetectedEndedPreservesCleanExitWhenHarnessExitsShortlyAfter(t *testing.T) {
	s, root := leaseFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Emit loop_detected, then take longer than PausePoll to finish tearing down and exit 0.
	// A poll tick that observes loop_detected before exit must not SIGKILL a process that is
	// already exiting cleanly.
	script := `printf '{"type":"loop_detected","action":"ended","shape":"no-tool","toolName":"","args":null,"streak":5}\n'; sleep 0.15; printf '{"type":"agent_end","messages":[]}\n'`
	env, err := run.Exec(ctx, s, run.Request{
		RunID:      "run-live-loop-clean-exit",
		LaneID:     "lane-live-loop",
		Backend:    "fixture",
		Command:    []string{"/bin/sh", "-c", script},
		WorkingDir: ".",
	}, run.ExecOptions{
		LaneRoot:  filepath.Join(root, "lanes"),
		Now:       time.Now().UTC(),
		PausePoll: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]run.Record{"record": rec, "status": statusRun(t, s, "run-live-loop-clean-exit")} {
		exitStr := "<nil>"
		if got.ExitCode != nil {
			exitStr = fmt.Sprintf("%d", *got.ExitCode)
		}
		if got.EndCause != run.EndRepeatingCall || got.State != run.StateExited || got.ExitCode == nil || *got.ExitCode != 0 {
			t.Errorf("%s: cause %q state %q exit %s, want repeating-call, exited 0", name, got.EndCause, got.State, exitStr)
		}
	}
}
