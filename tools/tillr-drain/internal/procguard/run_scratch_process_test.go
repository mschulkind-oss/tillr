package procguard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type recordedScratchEvent struct {
	Kind       string
	ObjectType string
	ObjectID   string
	AtMS       int64
	Fact       RunScratchProcessFact
	Raw        map[string]any
}

func openScratchTestStore(t *testing.T, storePath string) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func insertScratchTestRun(t *testing.T, s *store.Store, runID, itemID, laneID, state string, finishedAt time.Time, refs []artifactRefEntry) {
	t.Helper()
	refsJSON := "[]"
	if len(refs) > 0 {
		b, err := json.Marshal(refs)
		if err != nil {
			t.Fatal(err)
		}
		refsJSON = string(b)
	}
	var finMS int64
	if !finishedAt.IsZero() {
		finMS = finishedAt.UnixMilli()
	}
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs)
			VALUES (?, ?, ?, 'pi', ?, ?, ?, ?)
			ON CONFLICT(run_id) DO UPDATE SET item_id = excluded.item_id, lane_id = excluded.lane_id, state = excluded.state, finished_at = excluded.finished_at, artifact_refs = excluded.artifact_refs`,
			runID, itemID, laneID, state, finMS-1000, finMS, refsJSON)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func writeFakeProcEntry(t *testing.T, procRoot string, pid int, state string, startTime uint64, cmdlineArgs []string, envVars map[string]string) {
	t.Helper()
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Fields after ") ": [0]=state [1]=ppid ... [11]=utime [12]=stime ... [19]=starttime
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = state
	fields[1] = "1"
	fields[11] = "10"
	fields[12] = "5"
	fields[19] = strconv.FormatUint(startTime, 10)
	stat := fmt.Sprintf("%d (worker) %s\n", pid, strings.Join(fields, " "))
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	if cmdlineArgs != nil {
		cmd := strings.Join(cmdlineArgs, "\x00") + "\x00"
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(cmd), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var envParts []string
	for k, v := range envVars {
		envParts = append(envParts, k+"="+v)
	}
	var envRaw []byte
	if len(envParts) > 0 {
		envRaw = []byte(strings.Join(envParts, "\x00") + "\x00")
	}
	if err := os.WriteFile(filepath.Join(dir, "environ"), envRaw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readScratchEvents(t *testing.T, storePath string) []recordedScratchEvent {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var out []recordedScratchEvent
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind, object_type, COALESCE(object_id, ''), ts, payload FROM events WHERE kind = ? ORDER BY seq`, RunScratchProcessKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev recordedScratchEvent
			var payload []byte
			if err := rows.Scan(&ev.Kind, &ev.ObjectType, &ev.ObjectID, &ev.AtMS, &payload); err != nil {
				return err
			}
			if err := json.Unmarshal(payload, &ev.Fact); err != nil {
				return err
			}
			dec := json.NewDecoder(strings.NewReader(string(payload)))
			dec.UseNumber()
			if err := dec.Decode(&ev.Raw); err != nil {
				return err
			}
			out = append(out, ev)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func totalEventCount(t *testing.T, storePath string) int {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var count int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestRunScratchProcessSyntheticScanAndStateChanges(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	procRoot := filepath.Join(dir, "proc")
	laneRoot := filepath.Join(dir, "lanes")
	selfPID := 9001

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := openScratchTestStore(t, storePath)

	// Self process for ProcessCPU baseline.
	writeFakeProcEntry(t, procRoot, selfPID, "S", 100, []string{"tillr-drain", "loop"}, nil)

	// Ended run beyond 5s grace.
	insertScratchTestRun(t, s, "run-ended-1", "item-1", "lane-1", "exited", now.Add(-10*time.Second), nil)
	// Ended run within 5s grace (must be ignored until 5s elapses).
	insertScratchTestRun(t, s, "run-grace-1", "item-2", "lane-2", "exited", now.Add(-2*time.Second), nil)

	durable1 := run.DurableDir(filepath.Join(laneRoot, "lane-1"), "run-ended-1")
	durableGrace := run.DurableDir(filepath.Join(laneRoot, "lane-2"), "run-grace-1")

	// Zombie process must be ignored.
	writeFakeProcEntry(t, procRoot, 101, "Z", 200, []string{"sleep", durable1}, nil)
	// Process for run-grace-1 (still within 5s grace).
	writeFakeProcEntry(t, procRoot, 102, "S", 201, []string{"sleep", durableGrace}, nil)

	var mu sync.Mutex
	var snap *ProcessCPUSnapshot
	params := CPUTrackerParams{
		Mu:          &mu,
		Last:        &snap,
		ProcRoot:    procRoot,
		LaneRoot:    laneRoot,
		SelfPID:     selfPID,
		Now:         func() time.Time { return now },
		StorePath:   storePath,
		SessionInfo: func() (string, bool) { return "sess-1", true },
	}

	// Scan 1: no live processes match ended runs outside grace -> zero store writes.
	beforeEvents := totalEventCount(t, storePath)
	RecordProcessCPUIfDue(context.Background(), params)
	if got := totalEventCount(t, storePath); got != beforeEvents {
		t.Fatalf("idle scan wrote %d events, want 0", got-beforeEvents)
	}

	// Add live process for run-ended-1 and advance 1 minute (now run-grace-1 is also past 5s grace).
	writeFakeProcEntry(t, procRoot, 200, "S", 300, []string{"sh", "-c", "tail -f " + filepath.Join(durable1, "out.log")}, nil)
	writeFakeProcEntry(t, procRoot, 150, "S", 250, []string{"cat", durable1}, nil)
	// Remove 102 so only run-ended-1 has live processes.
	_ = os.RemoveAll(filepath.Join(procRoot, "102"))

	now = now.Add(time.Minute)
	RecordProcessCPUIfDue(context.Background(), params)

	evs := readScratchEvents(t, storePath)
	if len(evs) != 1 {
		t.Fatalf("got %d scratch events, want 1", len(evs))
	}
	ev := evs[0]
	if ev.ObjectType != "run" || ev.ObjectID != "run-ended-1" {
		t.Fatalf("object = (%q, %q), want (run, run-ended-1)", ev.ObjectType, ev.ObjectID)
	}
	if ev.Fact.SessionID != "sess-1" || ev.Fact.RunID != "run-ended-1" || ev.Fact.ItemID != "item-1" || ev.Fact.LaneID != "lane-1" {
		t.Fatalf("unexpected identity fields: %+v", ev.Fact)
	}
	if ev.Fact.ScratchDir != durable1 {
		t.Fatalf("scratch_dir = %q, want %q", ev.Fact.ScratchDir, durable1)
	}
	if ev.Fact.LiveCount != 2 {
		t.Fatalf("live_count = %d, want 2", ev.Fact.LiveCount)
	}
	if ev.Fact.ProcessKeys != "150:250,200:300" {
		t.Fatalf("process_keys = %q, want 150:250,200:300", ev.Fact.ProcessKeys)
	}
	if len(ev.Fact.Processes) != 2 || ev.Fact.Processes[0].PID != 150 || ev.Fact.Processes[1].PID != 200 {
		t.Fatalf("processes = %+v, want sorted PIDs [150, 200]", ev.Fact.Processes)
	}
	if !strings.Contains(ev.Fact.ProcessSummary, "150 (cat "+durable1+")") {
		t.Fatalf("process_summary = %q, missing 150 entry", ev.Fact.ProcessSummary)
	}

	// Scan 3 (1m later, unchanged process_keys): zero new scratch events.
	now = now.Add(time.Minute)
	RecordProcessCPUIfDue(context.Background(), params)
	if got := len(readScratchEvents(t, storePath)); got != 1 {
		t.Fatalf("unchanged scan emitted %d total events, want 1", got)
	}

	// Scan 4 (PID 150 exits -> process_keys changes): emits updated live_count=1.
	_ = os.RemoveAll(filepath.Join(procRoot, "150"))
	now = now.Add(time.Minute)
	RecordProcessCPUIfDue(context.Background(), params)
	evs = readScratchEvents(t, storePath)
	if len(evs) != 2 {
		t.Fatalf("got %d scratch events after process_keys change, want 2", len(evs))
	}
	if evs[1].Fact.LiveCount != 1 || evs[1].Fact.ProcessKeys != "200:300" {
		t.Fatalf("unexpected updated fact: %+v", evs[1].Fact)
	}

	// Scan 5 (PID 200 exits -> clear): emits live_count=0 once with processes=[].
	_ = os.RemoveAll(filepath.Join(procRoot, "200"))
	now = now.Add(time.Minute)
	RecordProcessCPUIfDue(context.Background(), params)
	evs = readScratchEvents(t, storePath)
	if len(evs) != 3 {
		t.Fatalf("got %d scratch events after clear, want 3", len(evs))
	}
	cleared := evs[2]
	if cleared.Fact.LiveCount != 0 || cleared.Fact.ProcessKeys != "" || cleared.Fact.ProcessSummary != "" {
		t.Fatalf("unexpected cleared fact: %+v", cleared.Fact)
	}
	if rawProcs, ok := cleared.Raw["processes"].([]any); !ok || len(rawProcs) != 0 {
		t.Fatalf("cleared processes JSON = %#v, want empty array []", cleared.Raw["processes"])
	}

	// Scan 6 (still clear): zero new scratch events.
	now = now.Add(time.Minute)
	RecordProcessCPUIfDue(context.Background(), params)
	if got := len(readScratchEvents(t, storePath)); got != 3 {
		t.Fatalf("post-clear idle scan emitted %d total events, want 3", got)
	}
}

func TestRunScratchProcessBoundaryAndSymlinkMatching(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	procRoot := filepath.Join(dir, "proc")
	realLaneRoot := filepath.Join(dir, "real-lanes")
	symlinkLaneRoot := filepath.Join(dir, "sym-lanes")
	if err := os.MkdirAll(realLaneRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realLaneRoot, symlinkLaneRoot); err != nil {
		t.Fatal(err)
	}
	selfPID := 9002
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := openScratchTestStore(t, storePath)
	writeFakeProcEntry(t, procRoot, selfPID, "S", 100, []string{"tillr-drain", "loop"}, nil)

	// Create real directory so EvalSymlinks succeeds for run-1.
	realScratch1 := run.DurableDir(filepath.Join(realLaneRoot, "lane-a"), "run-1")
	if err := os.MkdirAll(realScratch1, 0o755); err != nil {
		t.Fatal(err)
	}
	symScratch1 := run.DurableDir(filepath.Join(symlinkLaneRoot, "lane-a"), "run-1")
	symScratch10 := run.DurableDir(filepath.Join(symlinkLaneRoot, "lane-a"), "run-10")

	insertScratchTestRun(t, s, "run-1", "item-1", "lane-a", "exited", now.Add(-30*time.Second), nil)

	// Process naming run-10 must NOT match run-1.
	writeFakeProcEntry(t, procRoot, 301, "S", 400, []string{"tail", "-f", filepath.Join(symScratch10, "log")}, nil)
	// Process naming realScratch1 (resolved symlink target) MUST match run-1.
	writeFakeProcEntry(t, procRoot, 302, "S", 401, []string{"sh", "-c", "cat " + filepath.Join(realScratch1, "out")}, nil)

	var mu sync.Mutex
	var snap *ProcessCPUSnapshot
	RecordProcessCPUIfDue(context.Background(), CPUTrackerParams{
		Mu:          &mu,
		Last:        &snap,
		ProcRoot:    procRoot,
		LaneRoot:    symlinkLaneRoot,
		SelfPID:     selfPID,
		Now:         func() time.Time { return now },
		StorePath:   storePath,
		SessionInfo: func() (string, bool) { return "sess-sym", true },
	})

	evs := readScratchEvents(t, storePath)
	if len(evs) != 1 {
		t.Fatalf("got %d events, want 1", len(evs))
	}
	if evs[0].Fact.ScratchDir != symScratch1 {
		t.Fatalf("scratch_dir = %q, want %q", evs[0].Fact.ScratchDir, symScratch1)
	}
	if evs[0].Fact.LiveCount != 1 || evs[0].Fact.Processes[0].PID != 302 {
		t.Fatalf("matched processes = %+v, want only PID 302 (not 301 for run-10)", evs[0].Fact.Processes)
	}
}

func TestRunScratchProcessLiveRunExclusion(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	procRoot := filepath.Join(dir, "proc")
	laneRoot := filepath.Join(dir, "lanes")
	selfPID := 9003
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := openScratchTestStore(t, storePath)
	writeFakeProcEntry(t, procRoot, selfPID, "S", 100, []string{"tillr-drain", "loop"}, nil)

	endedAt := now.Add(-30 * time.Second)
	// 1) Leased on lanes.
	insertScratchTestRun(t, s, "run-leased", "item-1", "lane-1", "exited", endedAt, nil)
	// 2) Active sibling in read_only_runs joined to leased lane.
	insertScratchTestRun(t, s, "run-ro", "item-2", "lane-2", "exited", endedAt, nil)
	// 3) In-flight in Loop memory.
	insertScratchTestRun(t, s, "run-inflight", "item-3", "lane-3", "exited", endedAt, nil)
	// 4) Ended run inspected by live run via TILLR_RUN_ID and TILLR_RUN_EXEC_ID.
	insertScratchTestRun(t, s, "run-ended-inspected", "item-4", "lane-4", "exited", endedAt, []artifactRefEntry{
		{Kind: "scratch", Ref: filepath.Join(dir, "extra-scratch", "run-ended-inspected")},
	})

	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, run_id) VALUES ('lane-1', ?, 'run-leased'), ('lane-2', ?, 'run-parent')`,
			run.LaneStateLeased, run.LaneStateLeased); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled) VALUES ('run-ro', 'g1', 'item-2', 'lane-2', 0)`); err != nil {
			return err
		}
		allocBody, _ := json.Marshal(allocatePayload{RunID: "run-inflight", LaneID: "lane-3", ExecID: "exec-live-99"})
		_, err := tx.Append(event.Event{
			Kind:       run.AllocateKind,
			ObjectType: "run",
			ObjectID:   ptrString("run-inflight"),
			Payload:    allocBody,
			At:         now,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	writeFakeProcEntry(t, procRoot, 401, "S", 500, []string{"worker", run.DurableDir(filepath.Join(laneRoot, "lane-1"), "run-leased")}, nil)
	writeFakeProcEntry(t, procRoot, 402, "S", 501, []string{"worker", run.DurableDir(filepath.Join(laneRoot, "lane-2"), "run-ro")}, nil)
	writeFakeProcEntry(t, procRoot, 403, "S", 502, []string{"worker", run.DurableDir(filepath.Join(laneRoot, "lane-3"), "run-inflight")}, nil)
	// Live run inspecting ended run's extra scratch ref (matched by TILLR_RUN_ID).
	writeFakeProcEntry(t, procRoot, 404, "S", 503, []string{"cat", filepath.Join(dir, "extra-scratch", "run-ended-inspected", "log")}, map[string]string{
		"TILLR_RUN_ID": "run-leased",
	})
	// Live run inspecting ended run's durable dir (matched by TILLR_RUN_EXEC_ID).
	writeFakeProcEntry(t, procRoot, 405, "S", 504, []string{"cat", run.DurableDir(filepath.Join(laneRoot, "lane-4"), "run-ended-inspected")}, map[string]string{
		"TILLR_RUN_EXEC_ID": "exec-live-99",
	})

	var mu sync.Mutex
	var snap *ProcessCPUSnapshot
	RecordProcessCPUIfDue(context.Background(), CPUTrackerParams{
		Mu:             &mu,
		Last:           &snap,
		ProcRoot:       procRoot,
		LaneRoot:       laneRoot,
		InFlightRunIDs: func() map[string]bool { return map[string]bool{"run-inflight": true} },
		SelfPID:        selfPID,
		Now:            func() time.Time { return now },
		StorePath:      storePath,
		SessionInfo:    func() (string, bool) { return "sess-live", true },
	})

	if evs := readScratchEvents(t, storePath); len(evs) != 0 {
		t.Fatalf("expected 0 scratch events when all matches belong to live runs, got %+v", evs)
	}
}

func TestRunScratchProcessStartupSeedingAndRestartClear(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	procRoot := filepath.Join(dir, "proc")
	laneRoot := filepath.Join(dir, "lanes")
	selfPID := 9004
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	s := openScratchTestStore(t, storePath)
	writeFakeProcEntry(t, procRoot, selfPID, "S", 100, []string{"tillr-drain", "loop"}, nil)

	endedAt := now.Add(-30 * time.Second)
	insertScratchTestRun(t, s, "run-still-live", "item-1", "lane-1", "exited", endedAt, nil)
	insertScratchTestRun(t, s, "run-exited-down", "item-2", "lane-2", "exited", endedAt, nil)
	insertScratchTestRun(t, s, "run-resumed", "item-3", "lane-3", "exited", endedAt, nil)

	durable1 := run.DurableDir(filepath.Join(laneRoot, "lane-1"), "run-still-live")
	durable2 := run.DurableDir(filepath.Join(laneRoot, "lane-2"), "run-exited-down")
	durable3 := run.DurableDir(filepath.Join(laneRoot, "lane-3"), "run-resumed")

	// Seed prior loop session events in store: all three had active leaked processes.
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		facts := []RunScratchProcessFact{
			{SessionID: "sess-old", RunID: "run-still-live", ItemID: "item-1", LaneID: "lane-1", ScratchDir: durable1, LiveCount: 1, ProcessKeys: "501:600", ProcessSummary: "501 (sleep)", Processes: []RunScratchProcessEntry{{PID: 501, StartTime: 600, ProcessKey: "501:600", Cmdline: "sleep"}}},
			{SessionID: "sess-old", RunID: "run-exited-down", ItemID: "item-2", LaneID: "lane-2", ScratchDir: durable2, LiveCount: 1, ProcessKeys: "502:601", ProcessSummary: "502 (sleep)", Processes: []RunScratchProcessEntry{{PID: 502, StartTime: 601, ProcessKey: "502:601", Cmdline: "sleep"}}},
			{SessionID: "sess-old", RunID: "run-resumed", ItemID: "item-3", LaneID: "lane-3", ScratchDir: durable3, LiveCount: 1, ProcessKeys: "503:602", ProcessSummary: "503 (sleep)", Processes: []RunScratchProcessEntry{{PID: 503, StartTime: 602, ProcessKey: "503:602", Cmdline: "sleep"}}},
		}
		for _, f := range facts {
			b, _ := json.Marshal(f)
			id := f.RunID
			if _, err := tx.Append(event.Event{Kind: RunScratchProcessKind, ObjectType: "run", ObjectID: &id, Payload: b, At: now.Add(-5 * time.Minute)}); err != nil {
				return err
			}
		}
		// run-resumed resumed into a leased lane.
		_, err := tx.Exec(`INSERT INTO lanes (lane_id, state, run_id) VALUES ('lane-3', ?, 'run-resumed')`, run.LaneStateLeased)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// On restart:
	// - 501 is still alive with the exact same process_keys (must NOT re-emit)
	// - 502 exited while loop was down (must emit live_count=0)
	// - 503 is still running in /proc, but run-resumed is now live (must emit live_count=0)
	writeFakeProcEntry(t, procRoot, 501, "S", 600, []string{"sleep", durable1}, nil)
	writeFakeProcEntry(t, procRoot, 503, "S", 602, []string{"sleep", durable3}, nil)

	var mu sync.Mutex
	var snap *ProcessCPUSnapshot
	RecordProcessCPUIfDue(context.Background(), CPUTrackerParams{
		Mu:          &mu,
		Last:        &snap,
		ProcRoot:    procRoot,
		LaneRoot:    laneRoot,
		SelfPID:     selfPID,
		Now:         func() time.Time { return now },
		StorePath:   storePath,
		SessionInfo: func() (string, bool) { return "sess-new", true },
	})

	evs := readScratchEvents(t, storePath)
	// 3 seeded + 2 cleared (run-exited-down, run-resumed).
	if len(evs) != 5 {
		t.Fatalf("got %d total events, want 5", len(evs))
	}
	clearedIDs := []string{evs[3].Fact.RunID, evs[4].Fact.RunID}
	slices.Sort(clearedIDs)
	if !slices.Equal(clearedIDs, []string{"run-exited-down", "run-resumed"}) {
		t.Fatalf("cleared run_ids = %v, want [run-exited-down run-resumed]", clearedIDs)
	}
	for _, ev := range evs[3:] {
		if ev.Fact.LiveCount != 0 || ev.Fact.SessionID != "sess-new" {
			t.Fatalf("unexpected cleared event: %+v", ev.Fact)
		}
	}
}

func ptrString(s string) *string { return &s }

func TestRecordProcessCPUIfDueSkipsIdleScratchDiscovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path, proc := filepath.Join(dir, "state.db"), filepath.Join(dir, "proc")
	s := openScratchTestStore(t, path)
	at := time.Now().UTC()
	const pid = 9001
	writeFakeProcEntry(t, proc, pid, "S", 100, []string{"tillr-drain", "loop"}, nil)
	var mu sync.Mutex
	var snap *ProcessCPUSnapshot
	p := CPUTrackerParams{Mu: &mu, Last: &snap, SelfPID: pid, ProcRoot: proc,
		StorePath: path, At: at, SessionInfo: func() (string, bool) { return "sess-1", true }}
	RecordProcessCPUIfDue(ctx, p)
	if !snap.lastRunScratchAt.Equal(at) {
		t.Fatal("initial scratch reconciliation did not run")
	}
	p.At = at.Add(processCPUInterval)
	RecordProcessCPUIfDue(ctx, p)
	if !snap.lastRunScratchAt.Equal(at) {
		t.Fatal("unchanged idle heartbeat repeated scratch reconciliation")
	}
	if !snap.at.Equal(p.At) {
		t.Fatal("idle heartbeat did not record self CPU")
	}
	insertScratchTestRun(t, s, "run-idle-new", "item", "lane", "exited", at, nil)
	p.InFlightRunIDs = func() map[string]bool { return map[string]bool{"active": true} }
	p.At = p.At.Add(processCPUInterval)
	RecordProcessCPUIfDue(ctx, p)
	if !snap.lastRunScratchAt.Equal(p.At) {
		t.Fatal("active heartbeat did not reconcile scratch runs")
	}
}
