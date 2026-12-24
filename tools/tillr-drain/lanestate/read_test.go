package lanestate

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A gate verdict event is read under its historical name and the drain's own.
func TestReadReservationHistoryNeedsNoDrainSchema(t *testing.T) {
	for _, kind := range []string{"gate.verdict", "drain.gate-verdict"} {
		t.Run(kind, func(t *testing.T) { readReservationHistory(t, kind) })
	}
}

func readReservationHistory(t *testing.T, verdictKind string) {
	root := os.Getenv("YOLO_DURABLE_DIR")
	if root == "" {
		root = filepath.Join("..", "..", "..", ".yolo", "durable")
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "lane-state-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	appendEvent := func(kind string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1,?,'run','run-a',?)`, kind, string(raw))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	assert := func(status, reason string) {
		t.Helper()
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			states, err := Read(r)
			if err != nil {
				return err
			}
			if got := states["item-a"]; got.Status != status || got.Reason != reason {
				t.Errorf("state=%+v, want %s/%s", got, status, reason)
			}
			var drainTables int
			if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='trunk_history'`).Scan(&drainTables); err != nil {
				return err
			}
			if drainTables != 0 {
				t.Error("read projection registered drain schema")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent("drain.started", map[string]any{"decision": map[string]any{"item_id": "item-a"}})
	appendEvent("drain.red-cap", map[string]any{"candidate": map[string]any{}})
	assert("kept", "candidate awaits pin verification and lane release")
	appendEvent("drain.candidate", map[string]any{})
	appendEvent("boundary.check", map[string]any{"clean": false, "runs": []map[string]string{{"run_id": "run-a"}}})
	assert("kept", "boundary violation needs the original checkout for inspection")
	appendEvent("drain.item-fault-cleared", map[string]any{"run_id": "run-a", "reason": "host-boundary-violation"})
	assert("kept", "candidate awaits pin verification and lane release")
	appendEvent("drain.candidate-lane", map[string]any{"candidate": map[string]any{}, "released": true})
	assert("released", "")
	// The writer's payload omits a false lane_released (omitempty): the assignment
	// itself, not an explicit false, is what occupies the lane again.
	appendEvent("drain.candidate-assigned", map[string]any{"decision": map[string]any{"item_id": "item-a"}, "candidate": map[string]any{}, "needs_stage": true})
	assert("kept", "candidate awaits pin verification and lane release")
	appendEvent("drain.examined", map[string]any{})
	assert("", "")
	// A validated continuation reopens the same run after an examined segment.
	appendEvent("drain.started", map[string]any{"decision": map[string]any{"item_id": "item-a", "lane_id": "lane-1", "run_request": map[string]any{"run_id": "run-a", "backend": "fixture"}}})
	appendEvent("drain.examined", map[string]any{})
	segment := map[string]any{"run_id": "run-a", "item_id": "item-a", "lane_id": "lane-1", "backend": "fixture", "session_id": "33b5f2d2-0cd4-4a49-b293-c58f5635561f", "resumed_at": "2026-11-17T00:00:00Z"}
	appendEvent("run.resume", segment)
	appendEvent("drain.candidate-lane", map[string]any{"candidate": map[string]any{}, "released": true})
	assert("released", "")
	appendEvent("drain.examined", map[string]any{})
	appendEvent("run.resume", segment) // replay is not another continuation
	assert("", "")
	segment["resumed_at"] = "2026-11-17T00:01:00Z"
	segment["backend"] = "wrong-backend"
	appendEvent("run.resume", segment)
	assert("", "")
	segment["backend"] = "fixture"
	segment["session_id"] = "invalid-session"
	appendEvent("run.resume", segment)
	assert("", "")
	segment["session_id"] = "33b5f2d2-0cd4-4a49-b293-c58f5635561f"
	appendEvent(verdictKind, map[string]any{"result": "pass"})
	appendEvent("run.resume", segment)
	assert("", "")
}

func TestHeldByLaneMatchesUnfinishedUnreleasedReservations(t *testing.T) {
	root := os.Getenv("YOLO_DURABLE_DIR")
	if root == "" {
		root = filepath.Join("..", "..", "..", ".yolo", "durable")
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "lane-held-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	appendRunEvent := func(runID, kind string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1,?,'run',?,?)`, kind, runID, string(raw))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendRunEvent("run-2", "drain.started", map[string]any{
		"decision": map[string]any{
			"item_id":     "item-2",
			"lane_id":     "lane-2",
			"run_request": map[string]any{"run_id": "run-2", "backend": "pi"},
		},
	})
	appendRunEvent("run-3", "drain.graph-changed", map[string]any{
		"decision": map[string]any{
			"item_id":     "item-3",
			"lane_id":     "lane-3",
			"run_request": map[string]any{"run_id": "run-3", "backend": "pi"},
			"parallel": []map[string]any{
				{"run_request": map[string]any{"run_id": "run-3-sib", "backend": "pi"}},
			},
		},
	})
	appendRunEvent("run-4", "drain.started", map[string]any{
		"decision": map[string]any{
			"item_id":     "item-4",
			"lane_id":     "lane-4",
			"run_request": map[string]any{"run_id": "run-4", "backend": "pi"},
		},
	})
	appendRunEvent("run-4", "drain.candidate-lane", map[string]any{"candidate": map[string]any{}, "released": true})
	appendRunEvent("run-5", "drain.started", map[string]any{
		"decision": map[string]any{
			"item_id":     "item-5",
			"lane_id":     "lane-5",
			"run_request": map[string]any{"run_id": "run-5", "backend": "pi"},
		},
	})
	appendRunEvent("run-5", "drain.examined", map[string]any{})

	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		held, err := HeldByLane(r)
		if err != nil {
			return err
		}
		if len(held) != 2 {
			t.Fatalf("held = %+v, want 2 lanes (lane-2 and lane-3)", held)
		}
		if got := held["lane-2"]; got.ItemID != "item-2" || got.RunID != "run-2" {
			t.Fatalf("lane-2 = %+v", got)
		}
		if got := held["lane-3"]; got.ItemID != "item-3" || got.RunID != "run-3" {
			t.Fatalf("lane-3 = %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Completing via sibling run ID in parallel marks the reservation done.
	appendRunEvent("run-3-sib", "drain.examined", map[string]any{})
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		held, err := HeldByLane(r)
		if err != nil {
			return err
		}
		if len(held) != 1 || held["lane-2"].ItemID != "item-2" {
			t.Fatalf("after sibling examined, held = %+v", held)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A lane whose run ended with no candidate, or whose item is terminal, is not held; a run
// that exited with a candidate awaiting examination still holds its lane.
func TestHeldByLaneReleasesEndedWorkWithoutCandidate(t *testing.T) {
	root := os.Getenv("YOLO_DURABLE_DIR")
	if root == "" {
		root = filepath.Join("..", "..", "..", ".yolo", "durable")
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "lane-ended-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, seat TEXT, state TEXT NOT NULL)`); err != nil {
			return err
		}
		for _, row := range []struct{ item, state, run, runState string }{
			{"item-stale", "in-progress", "run-stale", "exited"},
			{"item-live", "in-progress", "run-live", "running"},
			{"item-closed", "closed", "run-closed", "running"},
			{"item-candidate", "in-progress", "run-candidate", "exited"},
			{"item-released", "in-progress", "run-released", "exited"},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id, state) VALUES(?, ?)`, row.item, row.state); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, state) VALUES(?, ?, ?, ?)`, row.run, row.item, "lane-"+row.item, row.runState); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	appendRunEvent := func(runID, kind string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1,?,'run',?,?)`, kind, runID, string(raw))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"stale", "live", "closed", "candidate", "released"} {
		appendRunEvent("run-"+id, "drain.started", map[string]any{
			"decision": map[string]any{
				"item_id":     "item-" + id,
				"lane_id":     "lane-item-" + id,
				"run_request": map[string]any{"run_id": "run-" + id, "backend": "pi"},
			},
		})
	}
	appendRunEvent("run-candidate", "drain.red-cap", map[string]any{"candidate": map[string]any{}})
	appendRunEvent("run-released", "run.finish", map[string]any{
		"run_id": "run-released", "item_id": "item-released", "state": "exited", "exit_code": 0, "finished_at": "2026-12-17T12:00:00Z",
	})
	appendRunEvent("run-released", "drain.candidate-lane", map[string]any{"candidate": map[string]any{}, "released": true})

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		held, err := HeldByLane(r)
		if err != nil {
			return err
		}
		if _, ok := held["lane-item-stale"]; ok {
			t.Errorf("exited run without candidate holds its lane: %+v", held["lane-item-stale"])
		}
		if _, ok := held["lane-item-released"]; ok {
			t.Errorf("explicitly released work holds its lane: %+v", held["lane-item-released"])
		}
		if _, ok := held["lane-item-closed"]; ok {
			t.Errorf("terminal item holds its lane: %+v", held["lane-item-closed"])
		}
		if got := held["lane-item-live"]; got.ItemID != "item-live" {
			t.Errorf("live run lost its lane: %+v", got)
		}
		if got := held["lane-item-candidate"]; got.ItemID != "item-candidate" {
			t.Errorf("exited run with candidate lost its lane: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// AbandonedPendingWork releases a lane whose run ended in a failure, gate refusal, or
// stale-base refusal, and keeps a lane whose run is live or still needs its checkout for
// examination.
func TestAbandonedPendingWorkReleasesRefusedAndEndedRuns(t *testing.T) {
	dir := t.TempDir()
	s, err := store.InitFixture(context.Background(), filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	cases := []struct {
		name             string
		runState         string
		hasCandidate     bool
		staleBase        bool
		faultReason      string
		dispatchHold     string
		conditionWaiting bool
		itemState        string
		seat             string
		newerRun         bool
		settledKind      string
		finishState      string
		wantAbandon      bool
	}{
		{name: "gate-failed", runState: "gate-failed", hasCandidate: true, wantAbandon: true},
		{name: "failed-to-start", runState: "failed-to-start", hasCandidate: true, wantAbandon: true},
		{name: "exited build candidate awaiting land", runState: "exited", hasCandidate: true, seat: "build", wantAbandon: false},
		{name: "exited review candidate", runState: "exited", hasCandidate: true, seat: "review", wantAbandon: true},
		{name: "exited plan candidate", runState: "exited", hasCandidate: true, seat: "plan", wantAbandon: true},
		{name: "exited design candidate", runState: "exited", hasCandidate: true, seat: "design", wantAbandon: true},
		{name: "exited scout candidate", runState: "exited", hasCandidate: true, seat: "scout", wantAbandon: true},
		{name: "exited triage candidate", runState: "exited", hasCandidate: true, seat: "triage", wantAbandon: true},
		{name: "exited docs candidate", runState: "exited", hasCandidate: true, seat: "docs", wantAbandon: true},
		{name: "superseded by newer run", runState: "exited", hasCandidate: true, seat: "build", newerRun: true, wantAbandon: true},
		{name: "exited candidate already refused", runState: "exited", hasCandidate: true, seat: "build", settledKind: "drain.refusal", wantAbandon: true},
		{name: "exited candidate already settled", runState: "exited", hasCandidate: true, seat: "build", settledKind: "drain.settled", wantAbandon: true},
		{name: "running build superseded stays held", runState: "running", hasCandidate: true, seat: "build", newerRun: true, wantAbandon: false},
		{name: "timed-out with candidate", runState: "timed-out", hasCandidate: true, wantAbandon: true},
		{name: "stale-base refused exited candidate", runState: "exited", hasCandidate: true, staleBase: true, wantAbandon: true},
		{name: "exited without candidate", runState: "exited", wantAbandon: true},
		{name: "exited finish awaiting examination", runState: "exited", finishState: "exited", seat: "build"},
		{name: "mismatched finish state", runState: "exited", finishState: "timed-out", wantAbandon: true},
		{name: "exited finish already examined", runState: "exited", finishState: "exited", settledKind: "drain.examined", wantAbandon: true},
		{name: "exited finish already refused", runState: "exited", finishState: "exited", settledKind: "drain.refusal", wantAbandon: true},
		{name: "exited finish already settled", runState: "exited", finishState: "exited", settledKind: "drain.settled", wantAbandon: true},
		{name: "superseded exited finish", runState: "exited", finishState: "exited", newerRun: true, wantAbandon: true},
		{name: "terminal item with exited finish", runState: "exited", finishState: "exited", itemState: "landed", wantAbandon: true},
		{name: "fault-held exited finish", runState: "exited", finishState: "exited", faultReason: "settle-failed", wantAbandon: true},
		{name: "non-landing seat with exited finish", runState: "exited", finishState: "exited", seat: "docs", wantAbandon: true},
		{name: "exited with candidate awaiting examination", runState: "exited", hasCandidate: true, wantAbandon: false},
		{name: "running stays held", runState: "running", hasCandidate: true, wantAbandon: false},
		{name: "running stale-base stays held", runState: "running", staleBase: true, wantAbandon: false},
		{name: "owner-blocked exited candidate", runState: "exited", hasCandidate: true, seat: "build", itemState: "blocked", wantAbandon: true},
		{name: "owner-blocked running stays held", runState: "running", hasCandidate: true, seat: "build", itemState: "blocked", wantAbandon: false},
		{name: "candidate-record-mismatch exited candidate", runState: "exited", hasCandidate: true, seat: "build", faultReason: "candidate-record-mismatch", wantAbandon: true},
		{name: "settle-failed exited candidate", runState: "exited", hasCandidate: true, seat: "build", faultReason: "settle-failed", wantAbandon: true},
		{name: "settle-failed running stays held", runState: "running", hasCandidate: true, seat: "build", faultReason: "settle-failed", wantAbandon: false},
		{name: "backend-window exited candidate", runState: "exited", hasCandidate: true, seat: "build", dispatchHold: "backend-window", wantAbandon: true},
		{name: "backend-window running stays held", runState: "running", hasCandidate: true, seat: "build", dispatchHold: "backend-window", wantAbandon: false},
		{name: "intake-source-paused exited candidate", runState: "exited", hasCandidate: true, seat: "build", dispatchHold: "intake-source-paused: generated", wantAbandon: true},
		{name: "intake-source-paused running stays held", runState: "running", hasCandidate: true, seat: "build", dispatchHold: "intake-source-paused: generated", wantAbandon: false},
		{name: "condition-wait row exited candidate", runState: "exited", hasCandidate: true, seat: "build", conditionWaiting: true, wantAbandon: true},
		{name: "condition-wait row running stays held", runState: "running", hasCandidate: true, seat: "build", conditionWaiting: true, wantAbandon: false},
		{name: "condition-wait hold exited candidate", runState: "exited", hasCandidate: true, seat: "build", dispatchHold: "condition-wait: dependency ready", wantAbandon: true},
		{name: "conflict-design exited candidate", runState: "exited", hasCandidate: true, seat: "build", dispatchHold: "conflict-design", wantAbandon: true},
		{name: "split-call-design exited candidate", runState: "exited", hasCandidate: true, seat: "build", dispatchHold: "split-call-design", wantAbandon: true},
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, seat TEXT, state TEXT NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE dispatches (decision_id TEXT PRIMARY KEY, item_id TEXT, action TEXT, reason TEXT, dispatched_at INTEGER)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE item_condition_waits (item_id TEXT NOT NULL)`); err != nil {
			return err
		}
		for _, c := range cases {
			item := "item-" + strings.ReplaceAll(c.name, " ", "-")
			if _, err := tx.Exec(`INSERT INTO items(item_id, state) VALUES(?, ?)`, item, cmp.Or(c.itemState, "in-progress")); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, seat, state) VALUES(?, ?, 'lane', ?, ?)`, "run-"+item, item, c.seat, c.runState); err != nil {
				return err
			}
			if c.newerRun {
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, seat, state) VALUES(?, ?, 'lane', 'build', 'staged')`, "newer-"+item, item); err != nil {
					return err
				}
			}
			if c.finishState != "" {
				if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload)
					VALUES(1, 'run.finish', 'run', ?, json_object('run_id', ?, 'item_id', ?, 'state', ?, 'exit_code', 0, 'finished_at', '2026-12-17T12:00:00Z'))`,
					"run-"+item, "run-"+item, item, c.finishState); err != nil {
					return err
				}
			}
			if c.settledKind != "" {
				if _, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES(1, ?, 'run', ?, '{}')`, c.settledKind, "run-"+item); err != nil {
					return err
				}
			}
			if c.dispatchHold != "" {
				if _, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES(?,?,?,?,1)`, "hold-"+item, item, "hold", c.dispatchHold); err != nil {
					return err
				}
			}
			if c.conditionWaiting {
				if _, err := tx.Exec(`INSERT INTO item_condition_waits(item_id) VALUES(?)`, item); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, c := range cases {
			item := "item-" + strings.ReplaceAll(c.name, " ", "-")
			got, err := AbandonedPendingWork(r, item, "run-"+item, c.hasCandidate, cmp.Or(c.faultReason, map[bool]string{true: "stale-base"}[c.staleBase]))
			if err != nil {
				return err
			}
			if got != c.wantAbandon {
				t.Errorf("%s: AbandonedPendingWork = %v, want %v", c.name, got, c.wantAbandon)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadForItems(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	appendRunEvent := func(runID, kind string, payload any) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1,?,'run',?,?)`, kind, runID, string(raw))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	appendRunEvent("run-a", "drain.started", map[string]any{"decision": map[string]any{"item_id": "item-a"}})
	appendRunEvent("run-a", "drain.red-cap", map[string]any{"candidate": map[string]any{}})
	appendRunEvent("run-b", "drain.started", map[string]any{"decision": map[string]any{"item_id": "item-b"}})
	appendRunEvent("run-b", "drain.red-cap", map[string]any{"candidate": map[string]any{}})

	ro, err := store.OpenRead(ctx, s.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		qBefore := store.SQLQueriesIssued()
		empty, err := ReadForItems(r, nil)
		if err != nil {
			return err
		}
		if len(empty) != 0 {
			t.Fatalf("empty ReadForItems = %+v, want empty", empty)
		}
		if got := store.SQLQueriesIssued() - qBefore; got != 0 {
			t.Fatalf("empty ReadForItems issued %d queries, want 0", got)
		}

		all, err := Read(r)
		if err != nil {
			return err
		}
		scoped, err := ReadForItems(r, []string{"item-a"})
		if err != nil {
			return err
		}
		if len(scoped) != 1 {
			t.Fatalf("ReadForItems returned %d items, want 1: %+v", len(scoped), scoped)
		}
		if scoped["item-a"] != all["item-a"] {
			t.Fatalf("scoped[item-a] = %+v, want %+v", scoped["item-a"], all["item-a"])
		}
		if _, ok := scoped["item-b"]; ok {
			t.Fatalf("unexpected out-of-scope item-b: %+v", scoped)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
