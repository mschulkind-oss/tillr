package main_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	runner "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

// The journal pi-background-tasks keeps, reduced to the columns the watcher reads.
const fakeJournalSchema = `
CREATE TABLE instances (instance_id TEXT PRIMARY KEY, started_at INTEGER NOT NULL, process_id INTEGER NOT NULL, disabled_at INTEGER, pi_session_id TEXT);
CREATE TABLE tasks (task_key TEXT PRIMARY KEY, started_by_instance TEXT, completion_policy TEXT, status TEXT, ended_at INTEGER);
CREATE TABLE deliveries (delivery_key TEXT PRIMARY KEY, task_key TEXT NOT NULL, wake_requested INTEGER NOT NULL);
CREATE TABLE delivery_events (event_id INTEGER PRIMARY KEY, delivery_key TEXT NOT NULL, event TEXT NOT NULL, via TEXT);
`

// fakeSettledPi answers with a footer, settles, and then never exits on its own: the
// 2026-11-18 shape, where a wake task delivered by the background-task extension's
// fallback path leaked its session hold. Its journal says so. SIGTERM is honoured the
// way pi's print mode does (dispose, then exit 143), after IGNORE_TERMS of them.
const fakeSettledPi = `#!/usr/bin/env python3
import json, os, signal, sqlite3, sys, time
from pathlib import Path
sys.stdin.read()
with open(os.environ["FAKE_STREAM"], "rb") as f:
    stream = f.read()
session_id = "session"
for line in stream.splitlines():
    try:
        hdr = json.loads(line)
        if hdr.get("type") == "session" and hdr.get("id"):
            session_id = hdr["id"]
        break
    except Exception:
        break
db = sqlite3.connect(os.environ["PI_BACKGROUND_TASK_JOURNAL"])
db.executescript(os.environ["FAKE_JOURNAL_SCHEMA"])
now = int(time.time() * 1000)
db.execute("INSERT INTO instances VALUES ('inst', ?, ?, NULL, ?)", (now, os.getpid(), session_id))
db.execute("INSERT INTO tasks VALUES ('t1', 'inst', 'wake', 'completed', ?)", (now,))
db.execute("INSERT INTO deliveries VALUES ('d1', 't1', 1)")
db.execute("INSERT INTO delivery_events (delivery_key, event, via) VALUES ('d1', 'fallback-injected', NULL), ('d1', 'observed', 'fallback')")
db.commit(); db.close()
terms = [0]
def term(*_):
    terms[0] += 1
    if terms[0] > int(os.environ["IGNORE_TERMS"]):
        Path("disposed").write_text(str(terms[0]))
        os.write(1, b'{"type":"session_shutdown_flushed"}\n')
        os._exit(143)
signal.signal(signal.SIGTERM, term)
os.write(1, stream)
os.write(1, b'{"type":"agent_settled","aborted":false}\n')
os.write(1, b'{"type":"session_info_changed","name":"settled"}\n')
while True:
    signal.pause()
`

// A settled worker whose pi never exits must still end: its report settled, the run an
// ordinary answered exit, and the adapter's ending recorded as an exception. Nothing in
// this test waits on wall time; the settled-idle samples are withheld, so only the
// adapter's stated ending can end the run.
func TestPiSettledHarnessThatNeverExitsIsEndedByTheAdapter(t *testing.T) {
	ensureTillrRunBin(t)
	for _, ignore := range []string{"0"} {
		t.Run("honors-shutdown", func(t *testing.T) {
			dir := scratch(t, "pi-settled-exit")
			root := filepath.Join(dir, "lanes")
			lane := filepath.Join(root, "lane")
			worktree := filepath.Join(lane, "worktree")
			if err := os.MkdirAll(worktree, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lane, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(lane, "session-id"), []byte("12345678-1234-1234-1234-123456789abc\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			binDir := filepath.Join(dir, "bin")
			writeExecutable(t, filepath.Join(binDir, "pi"), fakeSettledPi)
			stream, err := filepath.Abs("backends/pi/testdata/complete.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("FAKE_STREAM", stream)
			t.Setenv("FAKE_JOURNAL_SCHEMA", fakeJournalSchema)
			t.Setenv("IGNORE_TERMS", ignore)
			t.Setenv("PI_BACKGROUND_TASK_JOURNAL", filepath.Join(dir, "journal.sqlite"))
			t.Setenv("TILLR_SETTLED_EXIT_GRACE_SECONDS", "0")
			t.Setenv("TILLR_RESUME_PROMPT_FILE", "")
			t.Setenv("TILLR_SESSION_MODE", "new")
			t.Setenv("TILLR_TRACE_DIR", filepath.Join(dir, "trace"))
			s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			adapter, err := filepath.Abs("backends/pi/run-pi")
			if err != nil {
				t.Fatal(err)
			}
			backends, err := filepath.Abs("backends")
			if err != nil {
				t.Fatal(err)
			}
			never := make(chan time.Time)
			req := runner.Request{RunID: "run", LaneID: "lane", Backend: "pi", WorkingDir: "worktree", Command: []string{adapter, "--backend", "pi", "--model", "fixture", "--effort", "low"}}
			opts := runner.ExecOptions{LaneRoot: root, BackendsDir: backends, Now: time.Now(), SettledAfter: func(time.Duration) <-chan time.Time { return never }}
			env, err := runner.Exec(context.Background(), s, req, opts)
			if err != nil {
				t.Fatal(err)
			}
			var rec runner.Record
			if err := json.Unmarshal(env.Payload, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.State != runner.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 || rec.EndCause != runner.EndNormalExit {
				t.Fatalf("record = %s/%v/%s, want an ordinary exit 0", rec.State, rec.ExitCode, rec.EndCause)
			}
			want := []string{"ended at agent_settled", "SIGTERM to pi", "harness exited 143"}
			if strings.Contains(rec.EndingException, "SIGKILL") {
				t.Fatalf("a harness that honours its shutdown was escalated: %q", rec.EndingException)
			}
			for _, w := range want {
				if !strings.Contains(rec.EndingException, w) {
					t.Fatalf("ending_exception %q lacks %q", rec.EndingException, w)
				}
			}
			if _, err := os.Stat(filepath.Join(worktree, "disposed")); err != nil {
				t.Fatal("pi was not given its documented shutdown")
			}
			var status runner.Record
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				got, found, err := runner.StatusRecord(r, "run")
				if err != nil || !found {
					t.Fatalf("status: found=%v err=%v", found, err)
				}
				var body struct {
					Run runner.Record `json:"run"`
				}
				if err := json.Unmarshal(got.Payload, &body); err != nil {
					return err
				}
				status = body.Run
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if status.EndingException != rec.EndingException {
				t.Fatalf("status ending_exception = %q, want %q", status.EndingException, rec.EndingException)
			}
			log, err := os.ReadFile(filepath.Join(lane, "run.log"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(log)), "\n")
			if !strings.Contains(lines[len(lines)-2], "session_shutdown_flushed") || !strings.HasPrefix(lines[len(lines)-1], `{"type": "tillr_harness_ended"`) && !strings.HasPrefix(lines[len(lines)-1], `{"type":"tillr_harness_ended"`) {
				t.Fatalf("stream does not end with the shutdown output and the adapter's ending: %q", lines[len(lines)-2:])
			}
			report, err := os.ReadFile(filepath.Join(lane, "scratch", "run", "report.md"))
			if err != nil || !strings.Contains(string(report), "RESULT: done") {
				t.Fatalf("report did not settle: %v %s", err, report)
			}
		})
	}
}

func TestPiAcceptedLandFinishesWithoutWaitingForBackgroundCommand(t *testing.T) {
	ensureTillrRunBin(t)
	dir := scratch(t, "pi-land-bg")
	root := filepath.Join(dir, "lanes")
	lane := filepath.Join(root, "lane")
	worktree := filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, "session-id"), []byte("12345678-1234-1234-1234-123456789abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bgPIDFile := filepath.Join(dir, "bg.pid")
	bgDoneFile := filepath.Join(dir, "bg.done")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(bgPIDFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				_ = proctest.SignalOwned(pid, syscall.SIGKILL)
			}
		}
	})
	fakePi := `#!/bin/sh
cat >/dev/null
(sleep 60; : > "$BG_DONE_FILE") &
echo $! > "$BG_PID_FILE"
printf '{"call_id":"call-1","commit":"%s","base":"%s","transcript":""}\n' "$(printf '1%.0s' $(seq 1 40))" "$(printf '0%.0s' $(seq 1 40))" > "$YOLO_DURABLE_DIR/landing-offer.json"
printf '{"type":"session","version":3,"id":"12345678-1234-1234-1234-123456789abc"}\n'
printf '{"type":"parked","toolCallIds":["call-1"]}\n'
printf '{"type":"agent_end","messages":[]}\n'
wait
`
	binDir := filepath.Join(dir, "bin")
	writeExecutable(t, filepath.Join(binDir, "pi"), fakePi)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BG_PID_FILE", bgPIDFile)
	t.Setenv("BG_DONE_FILE", bgDoneFile)
	t.Setenv("TILLR_RESUME_PROMPT_FILE", "")
	t.Setenv("TILLR_SESSION_MODE", "new")
	t.Setenv("TILLR_TRACE_DIR", filepath.Join(dir, "trace"))
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	backends, err := filepath.Abs("backends")
	if err != nil {
		t.Fatal(err)
	}
	never := make(chan time.Time)
	req := runner.Request{RunID: "run", LaneID: "lane", Backend: "pi", WorkingDir: "worktree", Command: []string{adapter, "--backend", "pi", "--model", "fixture", "--effort", "low"}}
	opts := runner.ExecOptions{LaneRoot: root, BackendsDir: backends, Now: time.Now(), SettledAfter: func(time.Duration) <-chan time.Time { return never }}
	env, err := runner.Exec(context.Background(), s, req, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bgDoneFile); !os.IsNotExist(err) {
		t.Fatalf("runner.Exec waited for background command to finish (done file err=%v)", err)
	}
	var rec runner.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.State != runner.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 || rec.EndCause != runner.EndNormalExit {
		t.Fatalf("record = %s/%v/%s, want exited/0/normal-exit", rec.State, rec.ExitCode, rec.EndCause)
	}
	if !strings.Contains(rec.EndingException, "ended at parked") {
		t.Fatalf("ending_exception = %q, want ended at parked", rec.EndingException)
	}
	if _, err := os.Stat(filepath.Join(lane, "scratch", "run", "landing-offer.json")); err != nil {
		t.Fatalf("landing-offer.json missing: %v", err)
	}
	rawPID, err := os.ReadFile(bgPIDFile)
	if err != nil {
		t.Fatalf("reading bg pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid bg pid %q: %v", rawPID, err)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		// A killed child whose parent exited can briefly remain a zombie until reaped.
		if stat, statErr := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); statErr == nil {
			if idx := strings.LastIndex(string(stat), ") "); idx >= 0 && len(stat) > idx+2 {
				state := stat[idx+2]
				if state != 'Z' && state != 'X' {
					t.Fatalf("background command %d is still alive (state=%c) after run finished", pid, state)
				}
			} else {
				t.Fatalf("background command %d is still alive after run finished", pid)
			}
		}
	}
}
