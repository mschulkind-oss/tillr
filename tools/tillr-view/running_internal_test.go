package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/presence"
	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// runningHarness is the smallest board the running face can be asked about: one lane
// working a run the store has no row for, one lane idle, one run that finished and landed,
// and the loop result that says why the loop stopped. The three blocks are three different
// sources on purpose — a view that read only the `runs` table would show one of them.
type runningHarness struct {
	t        *testing.T
	store    string
	loopDir  string
	laneRoot string
	// now is the viewer's clock the assertions read elapsed and lease-left against.
	now time.Time
}

func newRunningHarness(t *testing.T) *runningHarness {
	t.Helper()
	dir := t.TempDir()
	h := &runningHarness{
		t:        t,
		store:    filepath.Join(dir, "state.db"),
		loopDir:  filepath.Join(dir, "loop"),
		laneRoot: filepath.Join(dir, "lanes"),
		now:      time.Date(2026, 11, 13, 6, 1, 5, 0, time.UTC),
	}
	h.seed()
	return h
}

// seed writes the fixture's tables and the three rows the view's three blocks come from.
// The live run is a lane lease plus a `run.allocate` event and no `runs` row, exactly the
// shape `run.Exec` leaves while it is working.
func (h *runningHarness) seed() {
	h.t.Helper()
	s, err := store.Open(context.Background(), h.store, true)
	if err != nil {
		h.t.Fatalf("creating the store: %v", err)
	}
	if err := s.Close(); err != nil {
		h.t.Fatalf("closing the store: %v", err)
	}
	schema, err := os.ReadFile(filepath.Join("testdata", "serve-fixture.sql"))
	if err != nil {
		h.t.Fatalf("reading the fixture schema: %v", err)
	}
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		h.t.Fatalf("opening the store: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(string(schema)); err != nil {
		h.t.Fatalf("creating the fixture tables: %v", err)
	}
	started := time.Date(2026, 11, 13, 6, 0, 0, 0, time.UTC)
	allocation, err := json.Marshal(map[string]any{
		"run_id": "run-live", "item_id": "item-live", "backend": "pi", "lane_id": "lane-1",
		"started_at": started.Format(time.RFC3339),
	})
	if err != nil {
		h.t.Fatalf("encoding the allocation: %v", err)
	}
	verdict, err := json.Marshal(map[string]any{
		"run_id": "run-done", "verdict_id": "verdict-1", "result": "pass",
	})
	if err != nil {
		h.t.Fatalf("encoding the verdict: %v", err)
	}
	seedItems(h.t, db,
		item.SeedItem{ItemID: "item-live", Title: "live item", State: "in-queue", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-done", Title: "done item", State: "in-queue", UpdatedAt: 2000},
	)
	statements := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO lanes (lane_id, state, run_id, leased_until)
		  VALUES ('lane-1', 'leased', 'run-live', ?)`, []any{h.now.Add(115 * time.Second).UnixMilli()}},
		{`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES ('lane-2', 'idle', NULL, NULL)`, nil},
		{`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, usage_cost_usd)
		  VALUES ('run-done', 'item-done', 'lane-1', 'pi', 'exited', 0, 1000, 2000, 0.25)`, nil},
		{`INSERT INTO candidates (candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at)
		  VALUES ('cand-1', 'item-done', 'main', 'base', 'head', 'tree', 'landed', 1500)`, nil},
		{`INSERT INTO landing_attempts (attempt_id, candidate_id, verdict_id, result, trunk_before, trunk_after)
		  VALUES ('attempt-1', 'cand-1', 'verdict-1', 'landed', 'trunk-before', 'landed-sha')`, nil},
		{`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'run.allocate', 'run', 'run-live', ?)`,
			[]any{started.UnixMilli(), string(allocation)}},
		{`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'gate.verdict', 'run', 'run-done', ?)`,
			[]any{time.Date(2026, 11, 13, 6, 30, 0, 0, time.UTC).UnixMilli(), string(verdict)}},
	}
	for _, stmt := range statements {
		if _, err := db.Exec(stmt.sql, stmt.args...); err != nil {
			h.t.Fatalf("seeding the store with %q: %v", stmt.sql[:40], err)
		}
	}
	writeLoopResult(h.t, h.loopDir, "20261113T065219Z", "queue-drained", nil)
	if err := os.MkdirAll(filepath.Join(h.laneRoot, "lane-1"), 0o755); err != nil {
		h.t.Fatalf("creating the lane directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.laneRoot, "lane-1", "run-live.log"), []byte("{}\n"), 0o644); err != nil {
		h.t.Fatalf("writing the run's log: %v", err)
	}
}

// addEvent appends one event at ts and answers its sequence. It is how the stale case puts
// a newer record beside the loop result the harness wrote.
func (h *runningHarness) addEvent(ts time.Time, kind, objectID, payload string) int64 {
	h.t.Helper()
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		h.t.Fatalf("opening the store: %v", err)
	}
	defer db.Close()
	res, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload)
		VALUES (?, ?, 'run', ?, ?)`, ts.UnixMilli(), kind, objectID, payload)
	if err != nil {
		h.t.Fatalf("appending the event: %v", err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		h.t.Fatalf("reading the event's seq: %v", err)
	}
	return seq
}

// TestRunningJoinsTheThreeSources is the item's own test: one live lane, one finished run
// and one loop file, each in the block it belongs to and nowhere else. The live run is
// found from the lease and its allocation (the store has no `runs` row for it), the
// finished run from its `runs` row and its landing attempt, and the stop reason from the
// loop file.
func TestRunningJoinsTheThreeSources(t *testing.T) {
	h := newRunningHarness(t)
	payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatalf("reading the running view: %v", err)
	}

	if payload.Lanes.Total != 2 || payload.Lanes.Leased != 1 {
		t.Fatalf("lanes = %+v, want 1 leased of 2", payload.Lanes)
	}
	if len(payload.Lanes.Idle) != 1 || payload.Lanes.Idle[0] != "lane-2" {
		t.Fatalf("idle lanes = %v, want [lane-2]", payload.Lanes.Idle)
	}

	if len(payload.Active) != 1 {
		t.Fatalf("active runs = %d, want 1: %+v", len(payload.Active), payload.Active)
	}
	live := payload.Active[0]
	if live.RunID != "run-live" || live.ItemID != "item-live" || live.LaneID != "lane-1" {
		t.Fatalf("active run = %+v, want run-live on item-live in lane-1", live)
	}
	if live.Title != "live item" {
		t.Fatalf("active title = %q, want the item's title", live.Title)
	}
	if live.ElapsedMS == nil || *live.ElapsedMS != 65_000 {
		t.Fatalf("elapsed = %v, want 65000ms from the allocation's start", live.ElapsedMS)
	}
	if live.LeaseLeftMS == nil || *live.LeaseLeftMS != 115_000 {
		t.Fatalf("lease left = %v, want 115000ms", live.LeaseLeftMS)
	}
	if want := filepath.Join(h.laneRoot, "lane-1", "run-live.log"); live.LogPath != want {
		t.Fatalf("log path = %q, want %q", live.LogPath, want)
	}

	if len(payload.Finished) != 1 {
		t.Fatalf("finished runs = %d, want 1: %+v", len(payload.Finished), payload.Finished)
	}
	done := payload.Finished[0]
	if done.RunID != "run-done" || done.ItemID != "item-done" {
		t.Fatalf("finished run = %+v, want run-done on item-done", done)
	}
	if done.Outcome != "landed landed-sha" || done.LandedSHA != "landed-sha" {
		t.Fatalf("outcome = %q (sha %q), want landed landed-sha", done.Outcome, done.LandedSHA)
	}
	if done.DurationMS != 1000 {
		t.Fatalf("duration = %dms, want 1000", done.DurationMS)
	}
	if done.CostUSD == nil || *done.CostUSD != 0.25 {
		t.Fatalf("cost = %v, want 0.25", done.CostUSD)
	}

	if payload.Loop.StopReason != "queue-drained" {
		t.Fatalf("stop reason = %q, want queue-drained", payload.Loop.StopReason)
	}
	if payload.Loop.Stale {
		t.Fatalf("the loop record is stale beside no newer event: %+v", payload.Loop)
	}

	// The negative half: the three sources are three blocks, and a row that appeared in
	// the wrong one would mean the face had borrowed another source's answer.
	for _, run := range payload.Active {
		if run.RunID == done.RunID {
			t.Fatalf("the finished run %q also appears as active", done.RunID)
		}
	}
	for _, run := range payload.Finished {
		if run.RunID == live.RunID {
			t.Fatalf("the live run %q also appears as finished", live.RunID)
		}
	}
}

// TestRunningRefusesAStaleStopRecord is the take-6 shape: a loop file says the loop
// stopped, and a later event says something ran after it. The header must not present the
// old stop as current, and the seq it names is the newer record an operator can go read.
func TestRunningRefusesAStaleStopRecord(t *testing.T) {
	h := newRunningHarness(t)
	seq := h.addEvent(time.Date(2026, 11, 13, 7, 0, 0, 0, time.UTC), "run.allocate", "run-later",
		`{"run_id":"run-later","item_id":"item-late","backend":"pi","lane_id":"lane-1","started_at":"2026-11-13T07:00:00Z"}`)

	payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatalf("reading the running view: %v", err)
	}
	if !payload.Loop.Stale {
		t.Fatalf("a newer event did not make the stop record stale: %+v", payload.Loop)
	}
	if payload.Loop.StaleSeq != seq {
		t.Fatalf("stale_seq = %d, want the newer event's seq %d", payload.Loop.StaleSeq, seq)
	}
	want := "stale stop record — newer run exists at seq " + strconv.FormatInt(seq, 10)
	if payload.Loop.StaleNote != want {
		t.Fatalf("stale_note = %q, want %q", payload.Loop.StaleNote, want)
	}

	var out bytes.Buffer
	renderRunning(&out, payload)
	if !strings.Contains(out.String(), want) {
		t.Fatalf("the table does not say the stop record is stale:\n%s", out.String())
	}
}

func TestRunningLiveSessionSupersedesOldStop(t *testing.T) {
	h := newRunningHarness(t)
	h.now = time.Date(2026, 11, 13, 7, 1, 0, 0, time.UTC)
	h.addEvent(h.now, "run.allocate", "run-later", `{}`)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, ended_at) VALUES ('session-live', ?, ?, ?, NULL)`,
		h.now.Add(-30*time.Second).UnixMilli(), h.now.Add(-time.Second).UnixMilli(), h.now.Add(time.Second).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"live", "overdue", "ended"} {
		t.Run(state, func(t *testing.T) {
			if state == "overdue" {
				_, err = db.Exec(`UPDATE drain_sessions SET next_pass_at = ?`, h.now.Add(-6*time.Second).UnixMilli())
			}
			if state == "ended" {
				_, err = db.Exec(`UPDATE drain_sessions SET next_pass_at = ?, ended_at = ?`, h.now.Add(time.Second).UnixMilli(), h.now.UnixMilli())
			}
			if err != nil {
				t.Fatal(err)
			}
			p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			renderRunning(&out, p)
			text := out.String()
			if state == "live" {
				for _, want := range []string{"loop: live", "session-live", "2026-11-13T07:00:30Z", "2026-11-13T07:00:59Z"} {
					if !strings.Contains(text, want) {
						t.Errorf("missing %q:\n%s", want, text)
					}
				}
				if p.Loop.Stale || p.Loop.StopReason != "" || strings.Contains(text, "queue-drained") || strings.Contains(text, "stale stop record") {
					t.Errorf("live session shows old stop: %+v\n%s", p.Loop, text)
				}
			} else if !p.Loop.Stale || !strings.Contains(text, "stale stop record") {
				t.Errorf("no live session lost stale stop: %+v\n%s", p.Loop, text)
			}
		})
	}
}

func TestRunningLeaseWithoutExpiryIsStillRecorded(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE lanes SET leased_until = NULL WHERE lane_id = 'lane-1'`); err != nil {
		t.Fatal(err)
	}
	p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	renderRunning(&out, p)
	if strings.Contains(out.String(), "lease not recorded") || !strings.Contains(out.String(), "lease has no expiry") {
		t.Fatalf("unbounded lease is mislabeled:\n%s", out.String())
	}
}

// TestRunningTablePrintsThreeBlocks pins the table's shape: the header names the lane
// lease and the stop reason, the live block lists the run, and the finished block carries
// its outcome, duration and cost.
func TestRunningTablePrintsThreeBlocks(t *testing.T) {
	h := newRunningHarness(t)
	payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatalf("reading the running view: %v", err)
	}
	var out bytes.Buffer
	renderRunning(&out, payload)
	text := out.String()
	for _, want := range []string{
		"lanes leased: 1/2",
		"loop: queue-drained",
		"LIVE RUNS (1)",
		"lane-1",
		"item-live",
		"run-live",
		"1m05s",
		"1m55s left",
		"FINISHED (last 5)",
		"run-done",
		"landed landed-sha",
		"1s",
		"$0.25",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the table is missing %q:\n%s", want, text)
		}
	}
}

// TestRunningNamesTheIdleLanesWhenNothingIsLive is the stopped board's answer: no live
// runs is a sentence with the idle lanes in it, never an empty block.
func TestRunningNamesTheIdleLanesWhenNothingIsLive(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	if _, err := db.Exec(`UPDATE lanes SET state = 'idle', run_id = NULL, leased_until = NULL`); err != nil {
		db.Close()
		t.Fatalf("releasing the lanes: %v", err)
	}
	db.Close()

	payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatalf("reading the running view: %v", err)
	}
	if len(payload.Active) != 0 {
		t.Fatalf("active runs = %d, want none", len(payload.Active))
	}
	var out bytes.Buffer
	renderRunning(&out, payload)
	if !strings.Contains(out.String(), "0 live runs; lanes idle: lane-1, lane-2") {
		t.Fatalf("the stopped board does not name its idle lanes:\n%s", out.String())
	}
}

// TestRunningReadsAClassifiedOutcome pins the four outcomes the planner acts on. The
// negative control is in the same table: a run with a gate-fail verdict is not landed,
// and one whose item landed elsewhere is not credited with that landing.
func TestRunningReadsAClassifiedOutcome(t *testing.T) {
	exitZero := 0
	cases := []struct {
		name     string
		run      storeRun
		verdicts map[string]gateVerdict
		landed   map[string]storeAttempt
		want     string
	}{
		{
			name: "landed",
			run:  storeRun{RunID: "r1", State: "exited", ExitCode: &exitZero},
			verdicts: map[string]gateVerdict{
				"r1": {RunID: "r1", VerdictID: "v1", Result: "pass"},
			},
			landed: map[string]storeAttempt{
				"v1": {AttemptID: "a1", CandidateID: "c1", VerdictID: "v1", Result: "landed", TrunkAfter: "landed-sha"},
			},
			want: "landed landed-sha",
		},
		{
			name: "gate-failed",
			run:  storeRun{RunID: "r2", State: "exited", ExitCode: &exitZero},
			verdicts: map[string]gateVerdict{
				"r2": {RunID: "r2", VerdictID: "v2", Result: "fail"},
			},
			want: "gate-failed",
		},
		{
			name: "exited",
			run:  storeRun{RunID: "r3", State: "exited", ExitCode: &exitZero},
			want: "exited 0",
		},
		{
			name: "timed-out",
			run:  storeRun{RunID: "r4", State: "timed-out"},
			want: "timed-out",
		},
		{
			name: "a run whose item landed later is not credited with that landing",
			run:  storeRun{RunID: "r5", State: "exited", ExitCode: &exitZero},
			verdicts: map[string]gateVerdict{
				"r5": {RunID: "r5", VerdictID: "v5", Result: "pass"},
				"r6": {RunID: "r6", VerdictID: "v6", Result: "pass"},
			},
			landed: map[string]storeAttempt{
				"v6": {AttemptID: "a6", CandidateID: "c6", VerdictID: "v6", Result: "landed", TrunkAfter: "someone-else"},
			},
			want: "exited 0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := runOutcome(tc.run, tc.verdicts, tc.landed, nil)
			if got != tc.want {
				t.Fatalf("outcome = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRunningWatchRendersUntilTheRenderStops is the watch loop without a clock: the render
// function answers, and the second answer stops the loop. A test that waited a real second
// would be measuring the machine, not the loop.
func TestRunningWatchRendersUntilTheRenderStops(t *testing.T) {
	renders := 0
	code := watchRunning(time.Millisecond, func() int {
		renders++
		if renders == 2 {
			return record.ExitUsage
		}
		return record.ExitOK
	})
	if code != record.ExitUsage {
		t.Fatalf("watch answered %d, want the render's %d", code, record.ExitUsage)
	}
	if renders != 2 {
		t.Fatalf("watch rendered %d times, want 2", renders)
	}
}

// TestRunningJSONEmitsTheRecordEnvelope pins the `--json` half of the face: the envelope is
// a view.running record whose payload is the same block the table draws.
func TestRunningJSONEmitsTheRecordEnvelope(t *testing.T) {
	h := newRunningHarness(t)
	env, code := runningFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("running --json exited %d, want 0", code)
	}
	if env.Kind != "view.running" {
		t.Fatalf("running --json emitted kind %q, want view.running", env.Kind)
	}
	var payload runningPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("the envelope payload is not the running view: %v", err)
	}
	if len(payload.Active) != 1 || payload.Active[0].RunID != "run-live" {
		t.Fatalf("the envelope's active block = %+v, want run-live", payload.Active)
	}
	if len(payload.Finished) != 1 || payload.Finished[0].RunID != "run-done" {
		t.Fatalf("the envelope's finished block = %+v, want run-done", payload.Finished)
	}
}

// TestRunningAcceptsRootFlag verifies that `tillr view running` accepts `--root`
// consistently with `tillr view status` and still requires `--store`.
func TestRunningAcceptsRootFlag(t *testing.T) {
	h := newRunningHarness(t)
	env, code := runningFace([]string{
		"--store", h.store,
		"--root", t.TempDir(),
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("running --root --json exited %d, want 0", code)
	}
	if env.Kind != "view.running" {
		t.Fatalf("running --root --json emitted kind %q, want view.running", env.Kind)
	}
	outside := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(outside))
	if _, code := runningFace([]string{"--root", outside}); code != record.ExitUsage {
		t.Fatalf("running --root without --store exited %d, want %d", code, record.ExitUsage)
	}
}

// TestRunningShowsAContinuedPausedRunAsLive: a paused run the loop continues as the same
// attempt keeps its paused `runs` row until the continuation finishes, and the run.resume
// event its continuation claims the lane with is newer than that row. The lease is the
// continuation's, so the run is live, and it must not be listed as a paused finished run.
// A lease held over a terminal row with no newer resume is a settling run, not a live one.
func TestRunningShowsAContinuedPausedRunAsLive(t *testing.T) {
	for _, resumed := range []bool{true, false} {
		t.Run(strconv.FormatBool(resumed), func(t *testing.T) {
			h := newRunningHarness(t)
			finish := h.addEvent(h.now.Add(-time.Minute), "run.finish", "run-live", `{}`)
			db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, event_seq)
				VALUES ('run-live', 'item-live', 'lane-1', 'pi', 'paused', NULL, 1000, 3000, ?)`, finish); err != nil {
				t.Fatal(err)
			}
			if resumed {
				h.addEvent(h.now.Add(-30*time.Second), "run.resume", "run-live", `{"run_id":"run-live","lane_id":"lane-1"}`)
			}
			p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
			if err != nil {
				t.Fatal(err)
			}
			active := false
			for _, r := range p.Active {
				active = active || r.RunID == "run-live"
			}
			finished := false
			for _, r := range p.Finished {
				finished = finished || r.RunID == "run-live"
			}
			if active != resumed || finished == resumed {
				t.Fatalf("resumed=%v: active=%v finished=%v", resumed, active, finished)
			}
		})
	}
}

func TestBuildRunningPayloadCanonicalRunStates(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	exit0 := 0
	exit1 := 1
	d := &storeDomain{
		items: []storeItem{
			{ItemID: "item-1", Title: "one", State: "in-queue"},
		},
		lanes: []storeLane{
			{LaneID: "lane-staged", State: laneStateLeased, RunID: "run-staged"},
			{LaneID: "lane-stopping", State: laneStateLeased, RunID: "run-stopping"},
		},
		runs: []storeRun{
			{RunID: "run-staged", ItemID: "item-1", LaneID: "lane-staged", State: "staged", StartedAtMS: 1000},
			{RunID: "run-stopping", ItemID: "item-1", LaneID: "lane-stopping", State: "stopping", StartedAtMS: 2000},
			{RunID: "run-ok", ItemID: "item-1", LaneID: "lane-1", State: "succeeded", ExitCode: &exit0, StartedAtMS: 100, FinishedAtMS: 500},
			{RunID: "run-fail", ItemID: "item-1", LaneID: "lane-1", State: "failed", ExitCode: &exit1, StartedAtMS: 100, FinishedAtMS: 400},
			{RunID: "run-fts", ItemID: "item-1", LaneID: "lane-1", State: "failed", EndCause: "failed-to-start", StartedAtMS: 100, FinishedAtMS: 300},
			{RunID: "run-to", ItemID: "item-1", LaneID: "lane-1", State: "interrupted", EndCause: "time-limit", StartedAtMS: 100, FinishedAtMS: 200},
			{RunID: "run-cancel", ItemID: "item-1", LaneID: "lane-1", State: "cancelled", StartedAtMS: 100, FinishedAtMS: 150},
		},
	}
	p := buildRunningPayload(now, snapshot{SchemaVersion: 1, Source: sourceStore}, d, map[string]gateVerdict{}, loopResult{}, 0, t.TempDir())
	if len(p.Active) != 2 {
		t.Fatalf("Active = %d, want 2 (staged + stopping): %+v", len(p.Active), p.Active)
	}
	wantOutcomes := map[string]string{
		"run-ok":     "exited 0",
		"run-fail":   "exited 1",
		"run-fts":    "failed-to-start",
		"run-to":     "timed-out",
		"run-cancel": "cancelled",
	}
	if len(p.Finished) != len(wantOutcomes) {
		t.Fatalf("Finished = %d, want %d: %+v", len(p.Finished), len(wantOutcomes), p.Finished)
	}
	for _, f := range p.Finished {
		if want, ok := wantOutcomes[f.RunID]; !ok || f.Outcome != want {
			t.Fatalf("Finished[%s].Outcome = %q, want %q", f.RunID, f.Outcome, want)
		}
	}
}

// TestRunningShortIDAndExpress pins TILLR-53: every active run carries a concise,
// deterministic, unique 6-12 char short_id and an explicit express boolean.
func TestRunningShortIDAndExpress(t *testing.T) {
	partA := "item-part-abcdef1111111111111111111111111111111111111111111111111111111111"
	partB := "item-part-abcdef2222222222222222222222222222222222222222222222222222222222"
	deepA := "item-part-aaaaaaaaaaaaaaaa111111111111111111111111111111111111111111111111"
	deepB := "item-part-aaaaaaaaaaaaaaaa222222222222222222222222222222222222222222222222"
	reqID := "item-request-9f8e7d6c5b"
	cmtID := "item-comments-design-doc-123"
	shortExisting := "item-live"

	ids := []string{partA, partB, deepA, deepB, reqID, cmtID, shortExisting}
	got1 := shortItemIDs(ids)
	// Reverse order must produce identical results (deterministic and order-independent).
	rev := make([]string, len(ids))
	for i := range ids {
		rev[i] = ids[len(ids)-1-i]
	}
	got2 := shortItemIDs(rev)

	seen := map[string]string{}
	for _, id := range ids {
		s := got1[id]
		if s != got2[id] {
			t.Fatalf("shortItemIDs not order-independent for %q: %q vs %q", id, s, got2[id])
		}
		if len(s) < 6 || len(s) > 12 {
			t.Fatalf("short_id for %q = %q (len %d), want 6..12 chars", id, s, len(s))
		}
		if prev, dup := seen[s]; dup {
			t.Fatalf("short_id collision %q between %q and %q", s, prev, id)
		}
		seen[s] = id
	}
	if got1[reqID] != "req-9f8e7d" {
		t.Fatalf("req short_id = %q, want req-9f8e7d", got1[reqID])
	}
	if got1[shortExisting] != "item-live" {
		t.Fatalf("short existing id = %q, want item-live", got1[shortExisting])
	}
	if got1[partA] != "part-abcdef1" || got1[partB] != "part-abcdef2" {
		t.Fatalf("colliding part short_ids = %q, %q; want part-abcdef1, part-abcdef2", got1[partA], got1[partB])
	}

	// End-to-end JSON check via runningFace --json for ordinary vs express runs.
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedItems(t, db,
		item.SeedItem{ItemID: partA, Title: "ordinary part", State: "in-queue", UpdatedAt: 3000},
		item.SeedItem{ItemID: reqID, Title: "express flag item", State: "in-queue", UpdatedAt: 4000, Express: true},
		item.SeedItem{ItemID: "item-exp-lane", Title: "express lane item", State: "in-queue", UpdatedAt: 5000},
		item.SeedItem{ItemID: cmtID, Title: "comment desk item", State: "in-queue", UpdatedAt: 6000},
	)
	started := h.now.Add(-30 * time.Second)
	if _, err := db.Exec(`DELETE FROM lanes;
		INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES
			('lane-1', 'leased', 'run-ord', NULL),
			('lane-2', 'leased', 'run-exp-flag', NULL),
			('express-1', 'leased', 'run-exp-lane', NULL),
			('desk-1', 'leased', 'run-cmt', NULL)`); err != nil {
		t.Fatal(err)
	}
	allocs := []map[string]any{
		{"run_id": "run-ord", "item_id": partA, "backend": "pi", "lane_id": "lane-1", "started_at": started.Format(time.RFC3339)},
		{"run_id": "run-exp-flag", "item_id": reqID, "backend": "pi", "lane_id": "lane-2", "started_at": started.Format(time.RFC3339)},
		{"run_id": "run-exp-lane", "item_id": "item-exp-lane", "backend": "pi", "lane_id": "express-1", "started_at": started.Format(time.RFC3339)},
		{"run_id": "run-cmt", "item_id": cmtID, "backend": "pi", "lane_id": "desk-1", "started_at": started.Format(time.RFC3339)},
	}
	for _, a := range allocs {
		raw, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		h.addEvent(started, "run.allocate", a["run_id"].(string), string(raw))
	}

	env, code := runningFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("running --json exited %d, want 0", code)
	}
	var payload runningPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if len(payload.Active) != 4 {
		t.Fatalf("active len = %d, want 4: %+v", len(payload.Active), payload.Active)
	}
	byRun := map[string]runningRun{}
	for _, r := range payload.Active {
		byRun[r.RunID] = r
		if len(r.ShortID) < 6 || len(r.ShortID) > 12 {
			t.Fatalf("run %s short_id = %q, want 6..12 chars", r.RunID, r.ShortID)
		}
	}
	if byRun["run-ord"].Express {
		t.Fatalf("ordinary run reported express=true: %+v", byRun["run-ord"])
	}
	if !byRun["run-exp-flag"].Express {
		t.Fatalf("express=1 item reported express=false: %+v", byRun["run-exp-flag"])
	}
	if !byRun["run-exp-lane"].Express {
		t.Fatalf("express-1 lane run reported express=false: %+v", byRun["run-exp-lane"])
	}
	if !byRun["run-cmt"].Express {
		t.Fatalf("comment item reported express=false: %+v", byRun["run-cmt"])
	}
	if byRun["run-ord"].ShortID != "part-abcdef" {
		t.Fatalf("run-ord short_id = %q, want part-abcdef", byRun["run-ord"].ShortID)
	}
	if byRun["run-exp-flag"].ShortID != "req-9f8e7d" {
		t.Fatalf("run-exp-flag short_id = %q, want req-9f8e7d", byRun["run-exp-flag"].ShortID)
	}
}

// TestRunningSessionStatesAndNotes pins TILLR-55: loop.session_state emits the closed
// 5-value enum ("active", "owner_dead", "stopped", "fault", "none") and owner_dead uses
// a human-readable session_note naming the exited PID.
func TestRunningSessionStatesAndNotes(t *testing.T) {
	h := newRunningHarness(t)
	// 1. No drain_sessions table -> "none"
	p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Loop.SessionState != sessionStateNone {
		t.Fatalf("no session: session_state = %q, want %q", p.Loop.SessionState, sessionStateNone)
	}

	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 2. Active session -> "active"
	nowMS := h.now.UnixMilli()
	if _, err := db.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at) VALUES ('s1', ?, ?, ?)`,
		nowMS-5000, nowMS, nowMS+5000); err != nil {
		t.Fatal(err)
	}
	p, err = readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Loop.Active || p.Loop.SessionState != sessionStateActive {
		t.Fatalf("live session: active=%v session_state=%q, want true / %q", p.Loop.Active, p.Loop.SessionState, sessionStateActive)
	}

	// 3. Cleanly ended session -> "stopped"
	if _, err := db.Exec(`UPDATE drain_sessions SET ended_at = ? WHERE session_id = 's1'`, nowMS); err != nil {
		t.Fatal(err)
	}
	p, err = readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Loop.Active || p.Loop.SessionState != sessionStateStopped {
		t.Fatalf("ended session: active=%v session_state=%q, want false / %q", p.Loop.Active, p.Loop.SessionState, sessionStateStopped)
	}

	// 4. Overdue/missed-deadline session -> "fault"
	if _, err := db.Exec(`UPDATE drain_sessions SET ended_at = NULL, refreshed_at = ?, next_pass_at = ? WHERE session_id = 's1'`,
		nowMS-60_000, nowMS-30_000); err != nil {
		t.Fatal(err)
	}
	p, err = readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Loop.Active || p.Loop.SessionState != sessionStateFault {
		t.Fatalf("overdue session: active=%v session_state=%q, want false / %q", p.Loop.Active, p.Loop.SessionState, sessionStateFault)
	}

	// 5. Exited owner PID -> "owner_dead" with readable PID note
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	deadOwner := presence.Owner{
		PID:    cmd.Process.Pid,
		Start:  "1",
		Domain: here.Domain,
		UID:    here.UID,
	}
	rawOwner, err := json.Marshal(deadOwner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE drain_sessions SET ended_at = NULL, refreshed_at = ?, next_pass_at = ?, loop_owner = ? WHERE session_id = 's1'`,
		nowMS, nowMS+60_000, string(rawOwner)); err != nil {
		t.Fatal(err)
	}
	p, err = readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Loop.Active || p.Loop.SessionState != sessionStateOwnerDead {
		t.Fatalf("dead owner: active=%v session_state=%q, want false / %q", p.Loop.Active, p.Loop.SessionState, sessionStateOwnerDead)
	}
	wantNote := fmt.Sprintf("keeper dead (pid %d)", deadOwner.PID)
	if p.Loop.SessionNote != wantNote {
		t.Fatalf("dead owner session_note = %q, want %q", p.Loop.SessionNote, wantNote)
	}

	// 6. Cleanly ended session with non-stale fault stop record -> "fault"
	if _, err := db.Exec(`UPDATE drain_sessions SET ended_at = ?, loop_owner = NULL WHERE session_id = 's1'`, nowMS); err != nil {
		t.Fatal(err)
	}
	writeLoopResult(t, h.loopDir, "20261113T070000Z", "fault", nil)
	p, err = readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Loop.SessionState != sessionStateFault {
		t.Fatalf("fault stop: session_state = %q, want %q", p.Loop.SessionState, sessionStateFault)
	}
}

// TestRunningSeparatesOrphanedDBWorkersFromActive pins TILLR-55 and TILLR-56: when the
// loop session is owner_dead/stopped/fault and worker processes are not running, stale
// DB worker rows are separated out of active into orphaned with null ticking fields, and
// lanes.leased is reconciled with the returned active list.
func TestRunningSeparatesOrphanedDBWorkersFromActive(t *testing.T) {
	t.Run("owner_dead separates leased and running DB rows with null timers", func(t *testing.T) {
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
		cmd := exec.Command("true")
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		deadOwner := presence.Owner{PID: cmd.Process.Pid, Start: "1", Domain: here.Domain, UID: here.UID}
		rawOwner, _ := json.Marshal(deadOwner)

		nowMS := h.now.UnixMilli()
		if _, err := db.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at) VALUES ('s-dead', ?, ?, ?, ?, NULL);
			INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at)
			VALUES ('run-ghost-row', 'item-live', 'lane-2', 'pi', 'running', ?, 0)`,
			nowMS-10_000, nowMS, nowMS+60_000, string(rawOwner), nowMS-50_000); err != nil {
			t.Fatal(err)
		}

		env, code := runningFace([]string{
			"--store", h.store,
			"--loop-dir", h.loopDir,
			"--lane-root", h.laneRoot,
			"--now", h.now.Format(time.RFC3339),
			"--json",
		})
		if code != record.ExitOK {
			t.Fatalf("running --json exited %d, want 0", code)
		}
		var p runningPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if p.Loop.SessionState != sessionStateOwnerDead {
			t.Fatalf("session_state = %q, want %q", p.Loop.SessionState, sessionStateOwnerDead)
		}
		if len(p.Active) != 0 {
			t.Fatalf("expected 0 active runs when loop owner is dead, got %+v", p.Active)
		}
		if p.Lanes.Leased != 0 {
			t.Fatalf("lanes.leased = %d, want 0 reconciled with active=[]", p.Lanes.Leased)
		}
		if len(p.Lanes.Idle) != 2 {
			t.Fatalf("lanes.idle = %v, want both lanes idle", p.Lanes.Idle)
		}
		if len(p.Orphaned) != 2 {
			t.Fatalf("orphaned = %d (%+v), want 2 (run-live + run-ghost-row)", len(p.Orphaned), p.Orphaned)
		}
		for _, o := range p.Orphaned {
			if o.ElapsedMS != nil || o.LeaseLeftMS != nil || o.LeasedUntilMS != nil || o.LeaseNoExpiry {
				t.Fatalf("orphaned run %s still has ticking/lease fields: %+v", o.RunID, o)
			}
			if o.ShortID == "" {
				t.Fatalf("orphaned run %s missing short_id: %+v", o.RunID, o)
			}
		}
	})

	t.Run("stopped loop keeps live worker active and separates dead worker into orphaned", func(t *testing.T) {
		h := newRunningHarness(t)
		db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		nowMS := h.now.UnixMilli()
		started := h.now.Add(-45 * time.Second)
		alloc2, _ := json.Marshal(map[string]any{
			"run_id": "run-dead-worker", "item_id": "item-done", "backend": "pi", "lane_id": "lane-2",
			"started_at": started.Format(time.RFC3339),
		})
		h.addEvent(started, "run.allocate", "run-dead-worker", string(alloc2))
		if _, err := db.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at) VALUES ('s-stop', ?, ?, ?, NULL, ?);
			UPDATE lanes SET state = 'leased', run_id = 'run-dead-worker', leased_until = ? WHERE lane_id = 'lane-2'`,
			nowMS-20_000, nowMS-5_000, nowMS+60_000, nowMS-1_000, nowMS+60_000); err != nil {
			t.Fatal(err)
		}

		orig := liveRunProcessesOf
		liveRunProcessesOf = func(string) (map[string]int, error) {
			return map[string]int{"run-live": 4242}, nil
		}
		t.Cleanup(func() { liveRunProcessesOf = orig })

		p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
		if err != nil {
			t.Fatal(err)
		}
		if p.Loop.SessionState != sessionStateStopped {
			t.Fatalf("session_state = %q, want %q", p.Loop.SessionState, sessionStateStopped)
		}
		if len(p.Active) != 1 || p.Active[0].RunID != "run-live" {
			t.Fatalf("active = %+v, want only run-live", p.Active)
		}
		if p.Active[0].ElapsedMS == nil {
			t.Fatalf("live worker elapsed_ms = nil, want ticking clock")
		}
		if len(p.Orphaned) != 1 || p.Orphaned[0].RunID != "run-dead-worker" {
			t.Fatalf("orphaned = %+v, want only run-dead-worker", p.Orphaned)
		}
		if p.Orphaned[0].ElapsedMS != nil || p.Orphaned[0].LeaseLeftMS != nil {
			t.Fatalf("orphaned worker still has ticking clocks: %+v", p.Orphaned[0])
		}
		if p.Lanes.Leased != 1 || len(p.Lanes.Idle) != 1 || p.Lanes.Idle[0] != "lane-2" {
			t.Fatalf("lanes = %+v, want leased=1 idle=[lane-2]", p.Lanes)
		}
	})
}

func TestRunningFallbackProfileAndResetRecovery(t *testing.T) {
	h := newRunningHarness(t)
	writePolicyState := func(state map[string]any) {
		t.Helper()
		if err := os.MkdirAll(h.loopDir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.loopDir, "backend-policy.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	resetAt := time.Date(2026, 11, 13, 8, 30, 0, 0, time.UTC)
	switchedAt := time.Date(2026, 11, 13, 6, 0, 0, 0, time.UTC)
	writePolicyState(map[string]any{
		"profile":       "copilot-gemini",
		"profiles":      []string{"claude-sub", "copilot-gemini"},
		"profile_index": 1,
		"source":        "toml",
		"switched_from": "claude-sub",
		"switched_at":   switchedAt.Format(time.RFC3339),
		"skipped_profiles": []map[string]any{
			{
				"profile":  "claude-sub",
				"backend":  "claude-sonnet",
				"reserve":  0.2,
				"reset_at": resetAt.Format(time.RFC3339),
			},
		},
	})

	env, code := runningFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("runningFace --json exited %d, want 0", code)
	}
	var payload runningPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal runningPayload: %v", err)
	}
	if payload.Profile == nil || payload.Profile.Profile != "copilot-gemini" || payload.Profile.ProfileIndex != 1 ||
		payload.Profile.SwitchedFrom != "claude-sub" || len(payload.Profile.SkippedProfiles) != 1 ||
		payload.Profile.SkippedProfiles[0].ResetAt == nil || !payload.Profile.SkippedProfiles[0].ResetAt.Equal(resetAt) {
		t.Fatalf("runningPayload.Profile = %+v", payload.Profile)
	}

	var textBuf bytes.Buffer
	renderRunning(&textBuf, payload)
	text := textBuf.String()
	for _, want := range []string{
		"profile: copilot-gemini (2/2 of [claude-sub, copilot-gemini]) fallback from claude-sub resets 2026-11-13T08:30:00Z source=toml",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("fallback renderRunning missing %q:\n%s", want, text)
		}
	}

	// Primary profile restored after reset.
	writePolicyState(map[string]any{
		"profile":       "claude-sub",
		"profiles":      []string{"claude-sub", "copilot-gemini"},
		"profile_index": 0,
		"source":        "toml",
		"switched_from": "copilot-gemini",
		"switched_at":   resetAt.Add(time.Minute).Format(time.RFC3339),
	})

	env, code = runningFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", resetAt.Add(2 * time.Minute).Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("restored runningFace --json exited %d, want 0", code)
	}
	var restored runningPayload
	if err := json.Unmarshal(env.Payload, &restored); err != nil {
		t.Fatalf("unmarshal restored runningPayload: %v", err)
	}
	if restored.Profile == nil || restored.Profile.Profile != "claude-sub" || restored.Profile.ProfileIndex != 0 ||
		len(restored.Profile.SkippedProfiles) != 0 {
		t.Fatalf("restored runningPayload.Profile = %+v", restored.Profile)
	}

	textBuf.Reset()
	renderRunning(&textBuf, restored)
	restoredText := textBuf.String()
	if !strings.Contains(restoredText, "profile: claude-sub (1/2 of [claude-sub, copilot-gemini]) source=toml") {
		t.Errorf("restored renderRunning missing primary profile line:\n%s", restoredText)
	}
	if strings.Contains(restoredText, "fallback") || strings.Contains(restoredText, "resets ") {
		t.Errorf("restored renderRunning should not show fallback or resets:\n%s", restoredText)
	}
}

func TestRunningHeaderShowsActiveVsConfiguredLanes(t *testing.T) {
	t.Run("configured ordinary_lanes overrides historical lane row count", func(t *testing.T) {
		h := newRunningHarness(t)
		db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		// Seed 2 additional leased lanes (3 leased total) and 20 historical idle lane rows
		// so total lane rows = 24 while configured ordinary_lanes = 10.
		for _, id := range []string{"item-a", "item-b"} {
			runID := "run-" + id
			if _, err := db.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', 1000)`, id, id); err != nil {
				t.Fatal(err)
			}
			alloc, _ := json.Marshal(map[string]any{
				"run_id": runID, "item_id": id, "backend": "pi", "lane_id": id,
				"started_at": h.now.Add(-30 * time.Second).Format(time.RFC3339),
			})
			h.addEvent(h.now.Add(-30*time.Second), "run.allocate", runID, string(alloc))
			if _, err := db.Exec(`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES (?, 'leased', ?, ?)`,
				id, runID, h.now.Add(60*time.Second).UnixMilli()); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < 20; i++ {
			if _, err := db.Exec(`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES (?, 'idle', NULL, NULL)`,
				fmt.Sprintf("item-hist-%02d", i)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at INTEGER NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT OR REPLACE INTO drain_runtime_config (key, value_json, source, updated_at, updated_by) VALUES ('ordinary_lanes', '10', 'operator', ?, 'owner')`, h.now.UnixMilli()); err != nil {
			t.Fatal(err)
		}

		payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
		if err != nil {
			t.Fatalf("readRunning: %v", err)
		}
		if payload.Lanes.Leased != 3 {
			t.Fatalf("lanes.leased = %d, want 3", payload.Lanes.Leased)
		}
		if payload.Lanes.Total != 24 {
			t.Fatalf("lanes.total = %d, want 24", payload.Lanes.Total)
		}
		if payload.Lanes.Configured == nil || *payload.Lanes.Configured != 10 {
			t.Fatalf("lanes.configured = %v, want 10", payload.Lanes.Configured)
		}

		var out bytes.Buffer
		renderRunning(&out, payload)
		text := out.String()
		if !strings.Contains(text, "lanes leased: 3/10 ·") {
			t.Fatalf("running header did not show active vs configured lanes (3/10):\n%s", text)
		}
		if strings.Contains(text, "lanes leased: 3/24") {
			t.Fatalf("running header leaked historical lane row count (3/24):\n%s", text)
		}
	})

	t.Run("session configured lanes used when runtime config is absent", func(t *testing.T) {
		h := newRunningHarness(t)
		db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()

		for i := 0; i < 8; i++ {
			if _, err := db.Exec(`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES (?, 'idle', NULL, NULL)`,
				fmt.Sprintf("item-hist-%02d", i)); err != nil {
				t.Fatal(err)
			}
		}
		nowMS := h.now.UnixMilli()
		if _, err := db.Exec(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, lanes, ended_at) VALUES ('sess-1', ?, ?, ?, '["lane-1","lane-2","lane-3","express-1"]', NULL)`,
			nowMS-10_000, nowMS-500, nowMS+10_000); err != nil {
			t.Fatal(err)
		}

		payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
		if err != nil {
			t.Fatalf("readRunning: %v", err)
		}
		if payload.Lanes.Configured == nil || *payload.Lanes.Configured != 3 {
			t.Fatalf("lanes.configured = %v, want 3", payload.Lanes.Configured)
		}

		var out bytes.Buffer
		renderRunning(&out, payload)
		if !strings.Contains(out.String(), "lanes leased: 1/3 ·") {
			t.Fatalf("running header did not show session configured lanes (1/3):\n%s", out.String())
		}
	})

	t.Run("falls back to store lane total when neither runtime config nor session exists", func(t *testing.T) {
		h := newRunningHarness(t)
		payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
		if err != nil {
			t.Fatalf("readRunning: %v", err)
		}
		if payload.Lanes.Configured != nil {
			t.Fatalf("lanes.configured = %v, want nil", payload.Lanes.Configured)
		}

		var out bytes.Buffer
		renderRunning(&out, payload)
		if !strings.Contains(out.String(), "lanes leased: 1/2 ·") {
			t.Fatalf("running header did not fall back to store lane total (1/2):\n%s", out.String())
		}
	})
}

func TestRunningWorkerPIDLivenessAndStageWedge(t *testing.T) {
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
	selfPID := os.Getpid()
	selfStart, err := presence.ProcessStart(selfPID)
	if err != nil || selfStart == "" {
		t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
	}

	nowMS := h.now.UnixMilli()
	// Keep the loop session active so the open runs remain in Active (the wedged-drain case).
	if _, err := db.Exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner, ended_at)
		VALUES ('sess-live', ?, ?, ?, ?, NULL)`,
		nowMS-30_000, nowMS-500, nowMS+60_000, string(rawOwner)); err != nil {
		t.Fatal(err)
	}
	// Seed a second leased run with a live worker PID and a third with a dead/recycled PID.
	if _, err := db.Exec(`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES
		('lane-3', 'leased', 'run-live-pid', ?),
		('lane-4', 'leased', 'run-dead-pid', ?)`,
		nowMS+120_000, nowMS+120_000); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, runner_pid, runner_start) VALUES
		('run-live-pid', 'item-live', 'lane-3', 'pi', 'running', ?, 0, ?, ?),
		('run-dead-pid', 'item-done', 'lane-4', 'pi', 'running', ?, 0, ?, '999999999-recycled')`,
		nowMS-20_000, selfPID, selfStart,
		nowMS-40_000, selfPID); err != nil {
		t.Fatal(err)
	}
	// Mark run-live (which has no runs row / no live PID) as stuck in step=stage in pipeline.jsonl.
	stageDir := filepath.Join(h.loopDir, "run-live")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "pipeline.jsonl"),
		[]byte(fmt.Sprintf(`{"step":"stage","started_at_ms":%d,"finished_at_ms":null}`+"\n", nowMS-65_000)), 0o644); err != nil {
		t.Fatal(err)
	}
	// Mark run-live-pid as having finished stage (not stuck in step=stage).
	liveDir := filepath.Join(h.loopDir, "run-live-pid")
	if err := os.MkdirAll(liveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "pipeline.jsonl"),
		[]byte(fmt.Sprintf(`{"step":"stage","started_at_ms":%d,"finished_at_ms":%d}`+"\n", nowMS-20_000, nowMS-19_000)), 0o644); err != nil {
		t.Fatal(err)
	}

	env, code := runningFace([]string{
		"--store", h.store,
		"--loop-dir", h.loopDir,
		"--lane-root", h.laneRoot,
		"--now", h.now.Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("running --json exited %d, want 0", code)
	}
	var payload runningPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal runningPayload: %v", err)
	}
	byID := map[string]runningRun{}
	for _, r := range payload.Active {
		byID[r.RunID] = r
	}
	unspawned, ok := byID["run-live"]
	if !ok {
		t.Fatalf("run-live missing from Active: %+v", payload.Active)
	}
	if unspawned.WorkerPID != nil || unspawned.WorkerLive {
		t.Fatalf("run-live worker = (pid=%v, live=%v), want (nil, false)", unspawned.WorkerPID, unspawned.WorkerLive)
	}
	if unspawned.Step != "stage" {
		t.Fatalf("run-live step = %q, want stage", unspawned.Step)
	}

	liveRun, ok := byID["run-live-pid"]
	if !ok {
		t.Fatalf("run-live-pid missing from Active: %+v", payload.Active)
	}
	if liveRun.WorkerPID == nil || *liveRun.WorkerPID != selfPID || !liveRun.WorkerLive {
		t.Fatalf("run-live-pid worker = (pid=%v, live=%v), want (%d, true)", liveRun.WorkerPID, liveRun.WorkerLive, selfPID)
	}
	if liveRun.Step != "" {
		t.Fatalf("run-live-pid step = %q, want empty after stage finished", liveRun.Step)
	}

	orphanedByID := map[string]runningRun{}
	for _, r := range payload.Orphaned {
		orphanedByID[r.RunID] = r
	}
	deadRun, ok := orphanedByID["run-dead-pid"]
	if !ok {
		t.Fatalf("run-dead-pid missing from Orphaned: %+v", payload.Orphaned)
	}
	if deadRun.WorkerPID == nil || *deadRun.WorkerPID != selfPID || deadRun.WorkerLive {
		t.Fatalf("run-dead-pid worker = (pid=%v, live=%v), want (%d, false)", deadRun.WorkerPID, deadRun.WorkerLive, selfPID)
	}

	var out bytes.Buffer
	renderRunning(&out, payload)
	text := out.String()
	for _, want := range []string{
		"WORKER",
		"STEP",
		"pid=- unspawned",
		"step=stage",
		fmt.Sprintf("pid=%d live", selfPID),
		fmt.Sprintf("pid=%d dead", selfPID),
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("rendered running output missing %q:\n%s", want, text)
		}
	}
}

func TestReadLoopSessionClocksOwnerLiveness(t *testing.T) {
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}

	live := *here
	dead := *here
	dead.PID = cmd.Process.Pid
	reused := *here
	reused.Start = here.Start + "-reused"
	zeroPID := *here
	zeroPID.PID = 0
	emptyStart := *here
	emptyStart.Start = ""
	boot, ns, _ := strings.Cut(here.Domain, ":")
	foreignSameBoot := *here
	foreignSameBoot.Domain = boot + ":" + ns + "-other"
	foreignDiffBoot := *here
	foreignDiffBoot.Domain = "other-boot:" + ns

	cases := []struct {
		name       string
		owner      presence.Owner
		wantActive bool
		wantState  string
		wantNote   string
	}{
		{"live PID", live, true, sessionStateActive, "the loop session heartbeat is current"},
		{"dead PID", dead, false, sessionStateOwnerDead, fmt.Sprintf("keeper dead (pid %d)", dead.PID)},
		{"reused PID", reused, false, sessionStateOwnerDead, fmt.Sprintf("keeper dead (pid %d)", reused.PID)},
		{"zero PID", zeroPID, true, sessionStateActive, "the loop session heartbeat is current"},
		{"empty Start", emptyStart, true, sessionStateActive, "the loop session heartbeat is current"},
		{"foreign same boot", foreignSameBoot, true, sessionStateActive, "the loop session heartbeat is current"},
		{"foreign different boot", foreignDiffBoot, false, sessionStateOwnerDead, fmt.Sprintf("keeper dead (pid %d)", foreignDiffBoot.PID)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRunningHarness(t)
			db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			nowMS := h.now.UnixMilli()
			rawOwner, err := json.Marshal(tc.owner)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, ended_at, loop_owner) VALUES ('s1', ?, ?, ?, NULL, ?)`,
				nowMS-5000, nowMS, nowMS+60_000, string(rawOwner)); err != nil {
				t.Fatal(err)
			}
			p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
			if err != nil {
				t.Fatal(err)
			}
			if p.Loop.Active != tc.wantActive || p.Loop.SessionState != tc.wantState {
				t.Fatalf("got active=%v state=%q, want active=%v state=%q", p.Loop.Active, p.Loop.SessionState, tc.wantActive, tc.wantState)
			}
			if p.Loop.SessionNote != tc.wantNote {
				t.Fatalf("got note=%q, want %q", p.Loop.SessionNote, tc.wantNote)
			}
		})
	}
}

func TestRunningExcludesClosedItemOrphansAndWipedGroupLeases(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	nowMS := h.now.UnixMilli()
	// Seed a closed item with a dead run (pid=99999999) holding a read_only_runs group lease
	// on lane-1, and an open item with a live run on lane-2.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS read_only_runs(run_id TEXT PRIMARY KEY, group_id TEXT, item_id TEXT, lane_id TEXT, settled INTEGER NOT NULL DEFAULT 0);
		INSERT INTO items(item_id, kind, title, body_ref, state, updated_at) VALUES
			('item-closed-1', 'idea', 'Closed item', 'items/closed.md', 'in-queue', ?),
			('item-open-1', 'idea', 'Open item', 'items/open.md', 'in-queue', ?);
		UPDATE items SET state = 'closed' WHERE item_id = 'item-closed-1';
		INSERT OR REPLACE INTO lanes(lane_id, state, run_id, leased_until) VALUES
			('lane-1', 'leased', 'group-closed-1', NULL),
			('lane-2', 'leased', 'run-live-1', NULL);
		INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq, runner_pid, runner_start) VALUES
			('run-closed-dead', 'item-closed-1', 'lane-1', 'pi', 'running', ?, 0, '[]', 1, 99999999, '100'),
			('run-live-1', 'item-open-1', 'lane-2', 'pi', 'running', ?, 0, '[]', 2, ?, ?);
		INSERT INTO read_only_runs(run_id, group_id, item_id, lane_id, settled) VALUES
			('run-closed-dead', 'group-closed-1', 'item-closed-1', 'lane-1', 0);
	`, nowMS, nowMS, nowMS-10_000, nowMS-5_000, os.Getpid(), ""); err != nil {
		t.Fatal(err)
	}

	// Override deadRunsOf so run-closed-dead is dead and run-live-1 is live, while group-closed-1
	// is NOT itself in dead[].
	origDeadRunsOf := deadRunsOf
	deadRunsOf = func(*store.Reader, string, string) (map[string]bool, error) {
		return map[string]bool{"run-closed-dead": true}, nil
	}
	defer func() { deadRunsOf = origDeadRunsOf }()

	p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Orphaned) != 0 {
		t.Fatalf("Orphaned = %+v, want 0 (closed-item dead run must be excluded)", p.Orphaned)
	}
	if p.Lanes.Leased != 1 {
		t.Fatalf("Lanes.Leased = %d, want 1 (only lane-2); Idle=%v", p.Lanes.Leased, p.Lanes.Idle)
	}
	if len(p.Lanes.Idle) != 1 || p.Lanes.Idle[0] != "lane-1" {
		t.Fatalf("Lanes.Idle = %v, want [lane-1]", p.Lanes.Idle)
	}

	// Direct buildRunningPayload + reconcileRunningOrphans check for DeadRunID on a terminal item
	// and a leased lane whose ActiveNodes are all dead.
	d := &storeDomain{
		items: []storeItem{
			{ItemID: "item-closed-direct", State: "closed", Title: "Closed"},
			{ItemID: "item-open-direct", State: "in-queue", Title: "Open"},
		},
		lanes: []storeLane{
			{LaneID: "lane-dead-direct", State: "idle", DeadRunID: "run-closed-direct"},
			{LaneID: "lane-group-all-dead", State: "leased", RunID: "group-all-dead", ActiveNodes: []string{"run-member-1"}},
			{LaneID: "lane-live", State: "leased", RunID: "run-open-live"},
		},
		runs: []storeRun{
			{RunID: "run-closed-direct", ItemID: "item-closed-direct", LaneID: "lane-dead-direct", State: "running"},
			{RunID: "run-member-1", ItemID: "item-closed-direct", LaneID: "lane-group-all-dead", State: "running"},
			{RunID: "run-open-live", ItemID: "item-open-direct", LaneID: "lane-live", State: "running"},
		},
		deadRuns: func() (map[string]bool, error) {
			return map[string]bool{"run-closed-direct": true, "run-member-1": true}, nil
		},
	}
	built := buildRunningPayload(h.now, snapshot{SchemaVersion: 1, Source: sourceStore}, d, map[string]gateVerdict{}, loopResult{}, 0, t.TempDir())
	if len(built.Orphaned) != 0 {
		t.Fatalf("built.Orphaned = %+v, want 0", built.Orphaned)
	}
	if err := reconcileRunningOrphans(&built, d, h.store); err != nil {
		t.Fatalf("reconcileRunningOrphans: %v", err)
	}
	if len(built.Orphaned) != 0 {
		t.Fatalf("reconciled.Orphaned = %+v, want 0", built.Orphaned)
	}
	if built.Lanes.Leased != 1 {
		t.Fatalf("reconciled.Lanes.Leased = %d, want 1; Idle=%v", built.Lanes.Leased, built.Lanes.Idle)
	}
}

func TestRunningHandlesZeroByteLoopResult(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loopDir := filepath.Join(dir, "loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	zeroPath := filepath.Join(loopDir, "drain-0-0.json")
	if err := os.WriteFile(zeroPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	obs := &observations{loopDir: loopDir}
	res := obs.newestLoopResult()
	if strings.Contains(res.Note, "is not a decodable record") || strings.Contains(res.Note, "unexpected end of JSON input") {
		t.Fatalf("zero-byte loop result returned raw JSON decode error: %q", res.Note)
	}
	if !strings.Contains(res.Note, "empty") {
		t.Fatalf("zero-byte loop result note = %q, want mention of empty loop result", res.Note)
	}
}

func TestRunningResolvesLoopRunLogPath(t *testing.T) {
	t.Parallel()
	h := newRunningHarness(t)
	if err := os.Remove(filepath.Join(h.laneRoot, "lane-1", "run-live.log")); err != nil {
		t.Fatal(err)
	}

	// Simulate tillr-run writing logs under <loopDir>/<runID>/proc-exec.jsonl while
	// <laneRoot>/<laneID>/<runID>.log does not exist.
	runLoopDir := filepath.Join(h.loopDir, "run-live")
	if err := os.MkdirAll(runLoopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	procExec := filepath.Join(runLoopDir, "proc-exec.jsonl")
	if err := os.WriteFile(procExec, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	payload, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatalf("readRunning: %v", err)
	}
	if len(payload.Active) != 1 {
		t.Fatalf("active = %d, want 1", len(payload.Active))
	}
	if payload.Active[0].LogPath != procExec {
		t.Fatalf("LogPath = %q, want %q", payload.Active[0].LogPath, procExec)
	}
}

func TestRunningLoopLineShowsPendingRestartDrain(t *testing.T) {
	h := newRunningHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (1000,'drain.restart-request','restart','restart-drain-1','{"id":"restart-drain-1","role":"drain","at":"2026-11-13T07:00:00Z"}')`); err != nil {
		t.Fatal(err)
	}
	p, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, h.now)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	renderRunning(&out, p)
	if !strings.Contains(out.String(), "loop: restarting (draining 1 active runs)") {
		t.Fatalf("running output missing pending restart-drain status:\n%s", out.String())
	}
}
