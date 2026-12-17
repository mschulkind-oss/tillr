package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/presence"
)

func TestWorkerTextLabelsUnspawnedApartFromDead(t *testing.T) {
	pid := 4242
	zero := 0
	cases := []struct {
		name      string
		pid       *int
		live      bool
		unspawned bool
		want      string
	}{
		{"unspawned stage run has no pid", nil, false, true, "pid=- unspawned"},
		{"nil pid not unspawned is dead", nil, false, false, "pid=- dead"},
		{"zero pid is no pid", &zero, false, true, "pid=- unspawned"},
		{"recorded live pid", &pid, true, false, "pid=4242 live"},
		{"recorded dead pid", &pid, false, false, "pid=4242 dead"},
	}
	for _, c := range cases {
		if got := workerText(c.pid, c.live, c.unspawned); got != c.want {
			t.Errorf("%s: workerText = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestRunningStagingRunsAreNotDeadAndProcVisibleWorkersShowTheirPID seeds two active runs
// with no runner_pid: one still in step=stage, one whose worker is visible in /proc before
// the runs row records it. The stage run must read unspawned; the /proc run must show its PID.
func TestRunningStagingRunsAreNotDeadAndProcVisibleWorkersShowTheirPID(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	rawOwner, _ := json.Marshal(here)
	nowMS := h.now.UnixMilli()
	if _, err := db.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at)
		VALUES ('sess-staging', ?, ?, ?, ?, NULL)`,
		nowMS-30_000, nowMS-500, nowMS+60_000, string(rawOwner)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES
		('lane-s1', 'leased', 'run-staging', ?),
		('lane-s2', 'leased', 'run-proc', ?)`,
		nowMS+120_000, nowMS+120_000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start) VALUES
		('run-staging', 'item-s1', 'lane-s1', 'pi', 'running', ?, 0, NULL, NULL),
		('run-proc', 'item-s2', 'lane-s2', 'pi', 'running', ?, 0, NULL, NULL)`,
		nowMS-18_000, nowMS-18_000); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run-staging", "run-proc"} {
		dir := filepath.Join(h.loopDir, id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pipeline.jsonl"),
			[]byte(fmt.Sprintf(`{"step":"stage","started_at_ms":%d,"finished_at_ms":null}`+"\n", nowMS-18_000)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orig := liveRunProcessesOf
	liveRunProcessesOf = func(string) (map[string]int, error) {
		return map[string]int{"run-proc": 5151}, nil
	}
	t.Cleanup(func() { liveRunProcessesOf = orig })

	p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]runningRun{}
	for _, r := range p.Active {
		byID[r.RunID] = r
	}
	staging, ok := byID["run-staging"]
	if !ok {
		t.Fatalf("run-staging missing from Active: %+v", p.Active)
	}
	if !staging.WorkerUnspawned || staging.WorkerPID != nil {
		t.Fatalf("run-staging = (unspawned=%v, pid=%v), want (true, nil)", staging.WorkerUnspawned, staging.WorkerPID)
	}
	procRun, ok := byID["run-proc"]
	if !ok {
		t.Fatalf("run-proc missing from Active: %+v", p.Active)
	}
	if procRun.WorkerPID == nil || *procRun.WorkerPID != 5151 || !procRun.WorkerLive || procRun.WorkerUnspawned {
		t.Fatalf("run-proc = (pid=%v, live=%v, unspawned=%v), want (5151, true, false)",
			procRun.WorkerPID, procRun.WorkerLive, procRun.WorkerUnspawned)
	}

	var out bytes.Buffer
	renderRunning(&out, p)
	text := out.String()
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "item-s1") && (strings.Contains(line, "dead") || !strings.Contains(line, "unspawned")) {
			t.Fatalf("staging run row = %q, want pid=- unspawned and not dead", line)
		}
	}
	for _, want := range []string{"pid=- unspawned", "pid=5151 live"} {
		if !strings.Contains(text, want) {
			t.Fatalf("rendered running output missing %q:\n%s", want, text)
		}
	}
}

// TestRunningPreSpawnWithoutOpenStageIsUnspawnedAndRecordedDeadPIDIsDead seeds an active
// run with no runner_pid whose stage is already finished (no open step), and an active run
// whose runs row records a positive PID that no process holds. The first is unspawned,
// the second is dead with its recorded PID.
func TestRunningPreSpawnWithoutOpenStageIsUnspawnedAndRecordedDeadPIDIsDead(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	rawOwner, _ := json.Marshal(here)
	nowMS := h.now.UnixMilli()
	if _, err := db.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at)
		VALUES ('sess-nostage', ?, ?, ?, ?, NULL)`,
		nowMS-30_000, nowMS-500, nowMS+60_000, string(rawOwner)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES
		('lane-n1', 'leased', 'run-nostage', ?),
		('lane-n2', 'leased', 'run-deadpid', ?)`,
		nowMS+120_000, nowMS+120_000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start) VALUES
		('run-nostage', 'item-n1', 'lane-n1', 'pi', 'running', ?, 0, NULL, NULL),
		('run-deadpid', 'item-n2', 'lane-n2', 'pi', 'running', ?, 0, 4242, NULL)`,
		nowMS-18_000, nowMS-18_000); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.loopDir, "run-nostage")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pipeline.jsonl"),
		[]byte(fmt.Sprintf(`{"step":"stage","started_at_ms":%d,"finished_at_ms":%d}`+"\n", nowMS-18_000, nowMS-10_000)), 0o644); err != nil {
		t.Fatal(err)
	}

	orig := liveRunProcessesOf
	liveRunProcessesOf = func(string) (map[string]int, error) {
		return map[string]int{}, nil
	}
	t.Cleanup(func() { liveRunProcessesOf = orig })

	p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]runningRun{}
	for _, r := range p.Active {
		byID[r.RunID] = r
	}
	pre, ok := byID["run-nostage"]
	if !ok {
		t.Fatalf("run-nostage missing from Active: %+v", p.Active)
	}
	if !pre.WorkerUnspawned || pre.WorkerPID != nil || pre.WorkerLive {
		t.Fatalf("run-nostage = (unspawned=%v, pid=%v, live=%v), want (true, nil, false)",
			pre.WorkerUnspawned, pre.WorkerPID, pre.WorkerLive)
	}
	dead, ok := byID["run-deadpid"]
	if !ok {
		t.Fatalf("run-deadpid missing from Active: %+v", p.Active)
	}
	if dead.WorkerUnspawned || dead.WorkerPID == nil || *dead.WorkerPID != 4242 || dead.WorkerLive {
		t.Fatalf("run-deadpid = (unspawned=%v, pid=%v, live=%v), want (false, 4242, false)",
			dead.WorkerUnspawned, dead.WorkerPID, dead.WorkerLive)
	}

	var out bytes.Buffer
	renderRunning(&out, p)
	text := out.String()
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "item-n1") && (strings.Contains(line, "dead") || !strings.Contains(line, "unspawned")) {
			t.Fatalf("pre-spawn run row = %q, want pid=- unspawned and not dead", line)
		}
		if strings.Contains(line, "item-n2") && !strings.Contains(line, "pid=4242 dead") {
			t.Fatalf("recorded dead PID row = %q, want pid=4242 dead", line)
		}
	}
}
