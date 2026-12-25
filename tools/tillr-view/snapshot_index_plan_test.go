package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSnapshotHotEventQueriesUseCoveringAndPartialIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	cases := []struct {
		name      string
		query     string
		args      []any
		wantIndex string
	}{
		{
			name:      "readAllocationsFor run lookup",
			query:     `SELECT payload FROM events WHERE kind = 'run.allocate' AND json_valid(payload) AND json_extract(payload, '$.run_id') = ? ORDER BY seq`,
			args:      []any{"run-1"},
			wantIndex: "USING INDEX events_run_allocate_run",
		},
		{
			name:      "readStartedNodeKindsFor active runs",
			query:     `SELECT seq, object_id, payload FROM events WHERE object_id IN (?, ?) AND kind = 'drain.started' AND object_type = 'run'`,
			args:      []any{"run-1", "run-2"},
			wantIndex: "USING INDEX idx_events_object_kind_seq",
		},
		{
			name:      "readHeldByLane drain.started lookup",
			query:     `SELECT seq, payload FROM events WHERE kind = 'drain.started' AND json_valid(payload) AND json_extract(payload, '$.decision.item_id') = ?`,
			args:      []any{"item-1"},
			wantIndex: "USING INDEX events_drain_started_item",
		},
		{
			name:      "readHeldByLane drain.node-advanced lookup",
			query:     `SELECT seq, payload FROM events WHERE kind = 'drain.node-advanced' AND json_valid(payload) AND json_extract(payload, '$.decision.item_id') = ?`,
			args:      []any{"item-1"},
			wantIndex: "USING INDEX events_node_advanced_item",
		},
		{
			name:      "readHeldByLane drain.graph-changed lookup",
			query:     `SELECT seq, payload FROM events WHERE kind = 'drain.graph-changed' AND json_valid(payload) AND json_extract(payload, '$.decision.item_id') = ?`,
			args:      []any{"item-1"},
			wantIndex: "USING INDEX events_graph_changed_item",
		},
		{
			name:      "readLandingCalls indexed by kind",
			query:     `SELECT object_id, kind, ts, payload FROM events WHERE kind IN ('call.offered', 'call.landed', 'call.answered', 'call.delivered', 'call.closed') AND object_type = 'call' ORDER BY seq`,
			args:      nil,
			wantIndex: "SEARCH events USING INDEX",
		},
		{
			name:      "readGateVerdictsFor scoped to run IDs",
			query:     `SELECT seq, COALESCE(object_id, ''), payload FROM events WHERE object_id IN (?, ?) AND kind IN (?, ?) AND object_type = 'run'`,
			args:      []any{"run-1", "run-2", "gate.verdict", "drain.gate-verdict"},
			wantIndex: "USING INDEX idx_events_object_kind_seq",
		},
		{
			name:      "readSpendNotApplicableFor scoped by object_id",
			query:     `SELECT DISTINCT object_id FROM events WHERE object_id IN (?, ?) AND kind='run.finish' AND object_type='run' AND json_extract(payload, '$.spend_status') = 'not-applicable'`,
			args:      []any{"run-1", "run-2"},
			wantIndex: "USING INDEX idx_events_object_kind_seq",
		},
		{
			name:      "readRecentGateStretch indexed by kind and ts",
			query:     `SELECT payload FROM events WHERE kind = 'drain.fast-gate-timing' AND ts >= ? ORDER BY ts DESC LIMIT ?`,
			args:      []any{int64(1000), 200},
			wantIndex: "USING INDEX idx_events_kind_ts",
		},
		{
			name:      "readRecentCacheTelemetry indexed by kind and ts",
			query:     `SELECT payload FROM events WHERE kind = 'run.finish' AND ts >= ? ORDER BY ts DESC LIMIT ?`,
			args:      []any{int64(1000), 200},
			wantIndex: "USING INDEX idx_events_kind_ts",
		},
		{
			name:      "presence.DeadRuns scoped by object_id and kind",
			query:     `SELECT seq, ts, kind, COALESCE(object_type, ''), object_id, payload FROM events WHERE object_id IN (?, ?) AND kind IN ('drain.started', 'drain.node-advanced', 'drain.graph-changed')`,
			args:      []any{"run-1", "run-2"},
			wantIndex: "USING INDEX idx_events_object_kind_seq",
		},
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range cases {
			rows, err := r.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			if err != nil {
				return err
			}
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					rows.Close()
					return err
				}
				plan = append(plan, detail)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			joined := strings.Join(plan, "; ")
			if strings.Contains(joined, "SCAN events") {
				t.Errorf("%s: scanned events: %q", tc.name, joined)
			}
			if !strings.Contains(joined, tc.wantIndex) {
				t.Errorf("%s: plan = %q, want %q", tc.name, joined, tc.wantIndex)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestQueryPlanRunningAndSnapshotStayFastWith50kEvents(t *testing.T) {
	ctx := context.Background()
	h := newServeHarness(t)
	storePath := h.store
	dir := filepath.Dir(storePath)
	loopDir := h.loopDir
	laneRoot := filepath.Join(dir, "items")

	// Apply drain's partial expression indexes via store.OpenMigrated (since tillr-drain/schema is registered).
	ms, err := store.OpenMigrated(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.Close(); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()
	oldMS := now.Add(-48 * time.Hour).UnixMilli()

	// Seed 50,000+ historical events + 10 active leased lanes + recent finished runs
	// directly in one SQLite transaction so fixture creation stays fast.
	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// Clear fixture sample rows so counts are exact.
	for _, stmt := range []string{
		`DELETE FROM landing_attempts`,
		`DELETE FROM candidates`,
		`DELETE FROM runs`,
		`DELETE FROM lanes`,
		`DROP TRIGGER IF EXISTS items_sm_delete`,
		`DELETE FROM items`,
		`DELETE FROM drain_sessions`,
		`DELETE FROM events`,
	} {
		_, _ = tx.Exec(stmt)
	}
	// Active loop session so both running and snapshot see a live drain.
	if _, err := tx.Exec(
		`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, lanes) VALUES (?, ?, ?, ?, ?)`,
		"sess-1", nowMS-60000, nowMS-1000, nowMS+5000, `["lane-01","lane-02","lane-03","lane-04","lane-05","lane-06","lane-07","lane-08","lane-09","lane-10"]`,
	); err != nil {
		t.Fatal(err)
	}

	// 50,000 historical events spanning run.finish, gate.verdict, drain.started,
	// run.allocate, and land.landing to simulate a large production WAL store.
	evStmt, err := tx.Prepare(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	const totalHistEvents = 50_000
	histKinds := []struct {
		kind    string
		objType string
		payload string
	}{
		{"run.finish", "run", `{"run_id":"hist","usage":{"details":{"models":[{"input":500,"cache_read":4000,"cache_write":100}]}}}`},
		{"gate.verdict", "run", `{"run_id":"hist","verdict_id":"v-hist","result":"pass"}`},
		{"drain.started", "run", `{"decision":{"item_id":"item-hist","lane_id":"lane-01","run_request":{"run_id":"hist","item_id":"item-hist","lane_id":"lane-01","backend":"codex"}}}`},
		{"run.allocate", "run", `{"run_id":"hist","item_id":"item-hist","lane_id":"lane-01","backend":"codex","seat":"codex","started_at_ms":1}`},
		{"land.landing", "item", `{"item_id":"item-hist","run_id":"hist","result":"landed"}`},
	}
	for i := 0; i < totalHistEvents; i++ {
		hk := histKinds[i%len(histKinds)]
		objID := fmt.Sprintf("hist-%d", i)
		if _, err := evStmt.Exec(oldMS+int64(i), hk.kind, hk.objType, objID, hk.payload); err != nil {
			t.Fatal(err)
		}
	}

	// 10 active leased lanes + open items + run.allocate + drain.started.
	for i := 1; i <= 10; i++ {
		laneID := fmt.Sprintf("lane-%02d", i)
		itemID := fmt.Sprintf("item-active-%02d", i)
		runID := fmt.Sprintf("run-active-%02d", i)
		if _, err := tx.Exec(
			`INSERT INTO items (item_id, title, body_ref, state, rank, updated_at) VALUES (?, ?, ?, 'in-queue', ?, ?)`,
			itemID, fmt.Sprintf("Active item %d", i), "docs/plan.md", fmt.Sprintf("r%02d", i), nowMS,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(
			`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES (?, 'leased', ?, ?)`,
			laneID, runID, nowMS+600_000,
		); err != nil {
			t.Fatal(err)
		}
		allocPayload := fmt.Sprintf(`{"run_id":%q,"item_id":%q,"lane_id":%q,"backend":"codex","seat":"codex","started_at_ms":%d}`, runID, itemID, laneID, nowMS-30_000)
		if _, err := evStmt.Exec(nowMS-30_000, "run.allocate", "run", runID, allocPayload); err != nil {
			t.Fatal(err)
		}
		startedPayload := fmt.Sprintf(`{"decision":{"item_id":%q,"lane_id":%q,"run_request":{"run_id":%q,"item_id":%q,"lane_id":%q,"backend":"codex"}}}`, itemID, laneID, runID, itemID, laneID)
		if _, err := evStmt.Exec(nowMS-29_000, "drain.started", "run", runID, startedPayload); err != nil {
			t.Fatal(err)
		}
	}

	// 5 recent finished runs (within trailing 2h) with gate verdicts + landed attempts.
	for i := 1; i <= 5; i++ {
		itemID := fmt.Sprintf("item-fin-%02d", i)
		runID := fmt.Sprintf("run-fin-%02d", i)
		candID := fmt.Sprintf("cand-fin-%02d", i)
		verdictID := fmt.Sprintf("verdict-fin-%02d", i)
		sha := fmt.Sprintf("deadbeef%02d", i)
		finMS := nowMS - int64(i)*60_000
		startMS := finMS - 30_000
		if _, err := tx.Exec(
			`INSERT INTO items (item_id, title, body_ref, state, updated_at) VALUES (?, ?, ?, 'in-queue', ?)`,
			itemID, fmt.Sprintf("Finished item %d", i), "docs/plan.md", finMS,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, itemID); err != nil {
			t.Fatal(err)
		}
		finishPayload := `{"usage":{"details":{"models":[{"input":100,"cache_read":900,"cache_write":0}]}}}`
		res, err := evStmt.Exec(finMS, "run.finish", "run", runID, finishPayload)
		if err != nil {
			t.Fatal(err)
		}
		finSeq, _ := res.LastInsertId()
		if _, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, exit_code, started_at, finished_at, event_seq) VALUES (?, ?, 'lane-01', 'codex', 'codex', 'exited', 0, ?, ?, ?)`,
			runID, itemID, startMS, finMS, finSeq,
		); err != nil {
			t.Fatal(err)
		}
		verdictPayload := fmt.Sprintf(`{"run_id":%q,"verdict_id":%q,"result":"pass"}`, runID, verdictID)
		if _, err := evStmt.Exec(finMS+10, "gate.verdict", "run", runID, verdictPayload); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(
			`INSERT INTO candidates (candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at, event_seq) VALUES (?, ?, 'main', 'base0', ?, 'tree0', 'landed', ?, ?)`,
			candID, itemID, sha, finMS+20, finSeq,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(
			`INSERT INTO landing_attempts (attempt_id, candidate_id, verdict_id, result, trunk_before, trunk_after, event_seq) VALUES (?, ?, ?, 'landed', 'base0', ?, ?)`,
			fmt.Sprintf("att-fin-%02d", i), candID, verdictID, sha, finSeq,
		); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := evStmt.Exec(nowMS-10_000, "drain.fast-gate-timing", "run", "run-fin-01", `{"wall_ms":1000,"total_cpu_ms":800,"queue_wait_ms":500}`); err != nil {
		t.Fatal(err)
	}
	evStmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Verify read-only store handle sets PRAGMA query_only = 1.
	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var queryOnly int
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`PRAGMA query_only`).Scan(&queryOnly)
	}); err != nil {
		t.Fatal(err)
	}
	if queryOnly != 1 {
		t.Fatalf("PRAGMA query_only = %d, want 1", queryOnly)
	}

	// 1. readRunning must read O(active + recent) rows, never scanning the 50k historical events.
	q0 := store.SQLQueriesIssued()
	r0 := store.SQLRowsRead()
	ev0 := store.EventRowsRead()
	t0 := time.Now()
	payload, err := readRunningFromStore(ctx, ro, storePath, loopDir, laneRoot, now)
	runningDur := time.Since(t0)
	runningQueries := store.SQLQueriesIssued() - q0
	runningRows := store.SQLRowsRead() - r0
	runningEvents := store.EventRowsRead() - ev0
	if err != nil {
		t.Fatalf("readRunningFromStore: %v", err)
	}
	t.Logf("readRunningFromStore with 50k events + 10 active lanes took %s (queries=%d sqlRows=%d eventRows=%d)", runningDur, runningQueries, runningRows, runningEvents)
	if len(payload.Active) != 10 {
		t.Fatalf("Active = %d, want 10", len(payload.Active))
	}
	if len(payload.Finished) != 5 {
		t.Fatalf("Finished = %d, want 5", len(payload.Finished))
	}
	if payload.Throughput == nil || payload.Throughput.TimeGoodputPct < 99.9 {
		t.Fatalf("Throughput = %+v, want ~100%% time goodput", payload.Throughput)
	}
	const (
		maxBoundedSQLRows   = 1000
		maxBoundedEventRows = 100
	)
	if runningEvents > maxBoundedEventRows {
		t.Fatalf("readRunningFromStore read %d event rows (>%d bound) on 50k historical events", runningEvents, maxBoundedEventRows)
	}
	if runningRows > maxBoundedSQLRows {
		t.Fatalf("readRunningFromStore read %d SQL rows (>%d bound) on 50k historical events", runningRows, maxBoundedSQLRows)
	}

	// 2. /api/v1/snapshot cold build must read O(active + recent) rows on the same 50k-event store.
	srv := newServer(ctx, storePath, loopDir, laneRoot, "", dir, "", nil)
	defer srv.close()
	handler := srv.routes()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot?now="+now.Format(time.RFC3339), nil)
	rec := httptest.NewRecorder()
	q1 := store.SQLQueriesIssued()
	r1 := store.SQLRowsRead()
	ev1 := store.EventRowsRead()
	t1 := time.Now()
	handler.ServeHTTP(rec, req)
	snapDur := time.Since(t1)
	snapQueries := store.SQLQueriesIssued() - q1
	snapRows := store.SQLRowsRead() - r1
	snapEvents := store.EventRowsRead() - ev1
	t.Logf("cold GET /api/v1/snapshot with 50k events + 10 active lanes took %s (queries=%d sqlRows=%d eventRows=%d)", snapDur, snapQueries, snapRows, snapEvents)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/snapshot status = %d: %s", rec.Code, rec.Body.String())
	}
	if snapEvents > maxBoundedEventRows {
		t.Fatalf("GET /api/v1/snapshot read %d event rows (>%d bound) on 50k historical events", snapEvents, maxBoundedEventRows)
	}
	if snapRows > maxBoundedSQLRows {
		t.Fatalf("GET /api/v1/snapshot read %d SQL rows (>%d bound) on 50k historical events", snapRows, maxBoundedSQLRows)
	}
}

func TestSnapshotActiveQueriesUsePartialAndCoveringIndexesAfterAnalyze(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newServeHarness(t)
	storePath := h.store

	ms, err := store.OpenMigrated(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Ensure run/land indexes exist and seed enough terminal vs active rows so
	// ANALYZE statistics reflect a mature store.
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS runs_item_started ON runs (item_id, started_at)`,
		`CREATE INDEX IF NOT EXISTS runs_live ON runs (state, run_id, item_id, lane_id) WHERE state IN ('staged', 'running', 'stopping')`,
		`CREATE INDEX IF NOT EXISTS candidates_item ON candidates (item_id)`,
		`CREATE INDEX IF NOT EXISTS landing_attempts_candidate ON landing_attempts (candidate_id)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', 1000)`, fmt.Sprintf("hist-item-%d", i), "Hist"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES (?, ?, 'lane-1', 'codex', 'finished', ?, ?)`, fmt.Sprintf("hist-run-%d", i), fmt.Sprintf("hist-item-%d", i), 1000+i, 2000+i); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO dispatches (decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES (?, ?, 'lane-1', ?, 'dispatch', 'ready', ?)`, fmt.Sprintf("hist-disp-%d", i), fmt.Sprintf("hist-item-%d", i), fmt.Sprintf("hist-run-%d", i), 1000+i); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO candidates (candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at) VALUES (?, ?, 'main', 'b0', 'h0', 't0', 'landed', ?)`, fmt.Sprintf("hist-cand-%d", i), fmt.Sprintf("hist-item-%d", i), 1000+i); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO landing_attempts (attempt_id, candidate_id, verdict_id, result, trunk_before, trunk_after) VALUES (?, ?, 'v0', 'landed', 'b0', 'b1')`, fmt.Sprintf("hist-att-%d", i), fmt.Sprintf("hist-cand-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id GLOB 'hist-item-*'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO items (item_id, title, state, updated_at) VALUES ('act-1', 'Active', 'in-queue', 2000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('act-run-1', 'act-1', 'lane-1', 'codex', 'running', 3000, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ANALYZE`); err != nil {
		t.Fatal(err)
	}

	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()

	cases := []struct {
		name      string
		query     string
		args      []any
		wantIndex string
		forbidTbl string
	}{
		{
			name:      "readActiveItems uses items_active partial index",
			query:     `SELECT item_id, title, COALESCE(body_ref, ''), state, COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, ''), COALESCE(rank, '') FROM items WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere') ORDER BY item_id`,
			wantIndex: "USING INDEX items_active",
			forbidTbl: "items",
		},
		{
			name:      "readItemStateCounts uses items_state covering index",
			query:     `SELECT state, COUNT(*) FROM items GROUP BY state`,
			wantIndex: "USING COVERING INDEX items_state",
			forbidTbl: "items",
		},
		{
			name:      "readLiveRuns uses runs_live partial index",
			query:     `SELECT run_id, COALESCE(item_id, ''), lane_id, backend, state, started_at, finished_at FROM runs WHERE state IN ('staged', 'running', 'stopping') ORDER BY started_at, run_id`,
			wantIndex: "USING INDEX runs_live",
			forbidTbl: "runs",
		},
		{
			name:      "readRunsForItems uses runs_item_started",
			query:     `SELECT run_id, COALESCE(item_id, ''), lane_id, backend, state, started_at, finished_at FROM runs WHERE item_id IN (?, ?) ORDER BY started_at, run_id`,
			args:      []any{"act-1", "act-2"},
			wantIndex: "USING INDEX runs_item_started",
			forbidTbl: "runs",
		},
		{
			name:      "readDispatchesForItems uses dispatches_item",
			query:     `SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''), action, reason, dispatched_at, COALESCE(pass_id, '') FROM dispatches WHERE item_id IN (?, ?) ORDER BY dispatched_at, rowid`,
			args:      []any{"act-1", "act-2"},
			wantIndex: "USING INDEX dispatches_item",
			forbidTbl: "dispatches",
		},
		{
			name:      "readCandidatesForItems uses candidates_item",
			query:     `SELECT candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at FROM candidates WHERE item_id IN (?, ?) ORDER BY enqueued_at, candidate_id`,
			args:      []any{"act-1", "act-2"},
			wantIndex: "USING INDEX candidates_item",
			forbidTbl: "candidates",
		},
		{
			name:      "readAttemptsForCandidates uses landing_attempts_candidate",
			query:     `SELECT attempt_id, candidate_id, verdict_id, result, COALESCE(reason, ''), trunk_before, trunk_after FROM landing_attempts WHERE candidate_id IN (?, ?) ORDER BY event_seq, attempt_id`,
			args:      []any{"c-1", "c-2"},
			wantIndex: "USING INDEX landing_attempts_candidate",
			forbidTbl: "landing_attempts",
		},
	}

	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range cases {
			rows, err := r.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			if err != nil {
				return fmt.Errorf("%s: %w", tc.name, err)
			}
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					rows.Close()
					return err
				}
				plan = append(plan, detail)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			joined := strings.Join(plan, "; ")
			for _, step := range plan {
				if strings.HasPrefix(step, "SCAN "+tc.forbidTbl) && !strings.Contains(step, "USING INDEX") && !strings.Contains(step, "USING COVERING INDEX") {
					t.Errorf("%s: bare table scan %q in plan %q", tc.name, step, joined)
				}
			}
			if !strings.Contains(joined, tc.wantIndex) {
				t.Errorf("%s: plan = %q, want %q", tc.name, joined, tc.wantIndex)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotScalesOActiveItemsWith10kTerminalItems(t *testing.T) {
	ctx := context.Background()
	h := newServeHarness(t)
	storePath := h.store
	dir := filepath.Dir(storePath)
	loopDir := h.loopDir
	laneRoot := filepath.Join(dir, "items")

	ms, err := store.OpenMigrated(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS runs_item_started ON runs (item_id, started_at)`,
		`CREATE INDEX IF NOT EXISTS runs_live ON runs (state, run_id, item_id, lane_id) WHERE state IN ('staged', 'running', 'stopping')`,
		`CREATE INDEX IF NOT EXISTS candidates_item ON candidates (item_id)`,
		`CREATE INDEX IF NOT EXISTS landing_attempts_candidate ON landing_attempts (candidate_id)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	nowMS := now.UnixMilli()

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DELETE FROM landing_attempts`,
		`DELETE FROM candidates`,
		`DELETE FROM item_edges`,
		`DELETE FROM dispatches`,
		`DELETE FROM runs`,
		`DELETE FROM lanes`,
		`DROP TRIGGER IF EXISTS items_sm_delete`,
		`DELETE FROM items`,
		`DELETE FROM drain_sessions`,
		`DELETE FROM events`,
	} {
		_, _ = tx.Exec(stmt)
	}

	itemStmt, err := tx.Prepare(`INSERT INTO items (item_id, title, body_ref, state, rank, updated_at) VALUES (?, ?, 'docs/plan.md', 'in-queue', '', ?)`)
	if err != nil {
		t.Fatal(err)
	}
	runStmt, err := tx.Prepare(`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, exit_code, started_at, finished_at, usage_tokens, usage_cost_usd, event_seq) VALUES (?, ?, 'lane-01', 'codex', 'codex', 'exited', 0, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	dispStmt, err := tx.Prepare(`INSERT INTO dispatches (decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES (?, ?, 'lane-01', ?, 'dispatch', 'ready', ?)`)
	if err != nil {
		t.Fatal(err)
	}

	// Seed 10,000 terminal items: 9,500 landed, 300 closed, 200 resolved-elsewhere,
	// with 10,000 terminal runs carrying known spend.
	const totalTerminal = 10_000
	for i := 0; i < totalTerminal; i++ {
		itemID := fmt.Sprintf("term-%05d", i)
		state := "landed"
		if i >= 9500 && i < 9800 {
			state = "closed"
		} else if i >= 9800 {
			state = "resolved-elsewhere"
		}
		if _, err := itemStmt.Exec(itemID, "Terminal item", nowMS-100_000); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, itemID); err != nil {
			t.Fatal(err)
		}
		runID := fmt.Sprintf("run-term-%05d", i)
		var cost any = 0.01
		var tokens any = 100
		if i == 0 {
			// 1 run with nil cost & nil tokens -> unreported=1, cost_unreported=1.
			cost = nil
			tokens = nil
		}
		if _, err := runStmt.Exec(runID, itemID, nowMS-200_000+int64(i), nowMS-150_000+int64(i), tokens, cost, int64(i+1)); err != nil {
			t.Fatal(err)
		}
		if _, err := dispStmt.Exec(fmt.Sprintf("disp-term-%05d", i), itemID, runID, nowMS-200_000+int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	itemStmt.Close()
	runStmt.Close()
	dispStmt.Close()

	// Seed 5 active items, including one blocked on a closed terminal item and one
	// with an after edge to a landed terminal item.
	for i := 1; i <= 5; i++ {
		itemID := fmt.Sprintf("active-%02d", i)
		if _, err := tx.Exec(
			`INSERT INTO items (item_id, title, body_ref, state, rank, updated_at) VALUES (?, ?, 'docs/plan.md', 'in-queue', ?, ?)`,
			itemID, fmt.Sprintf("Active %d", i), fmt.Sprintf("r%02d", i), nowMS,
		); err != nil {
			t.Fatal(err)
		}
	}
	// active-01 is blocked by closed item term-09500 -> must project as blocked!
	if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('active-01', 'term-09500', 'blocked_by')`); err != nil {
		t.Fatal(err)
	}
	// active-02 has an 'after' edge on landed item term-00001 -> must project as in_queue!
	if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('active-02', 'term-00001', 'after')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ANALYZE`); err != nil {
		t.Fatal(err)
	}

	srv := newServer(ctx, storePath, loopDir, laneRoot, "", dir, "", nil)
	defer srv.close()
	handler := srv.routes()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot?now="+now.Format(time.RFC3339), nil)
	rec := httptest.NewRecorder()
	q0 := store.SQLQueriesIssued()
	r0 := store.SQLRowsRead()
	ev0 := store.EventRowsRead()
	t0 := time.Now()
	handler.ServeHTTP(rec, req)
	dur := time.Since(t0)
	snapQueries := store.SQLQueriesIssued() - q0
	snapRows := store.SQLRowsRead() - r0
	snapEvents := store.EventRowsRead() - ev0
	t.Logf("cold GET /api/v1/snapshot with 10,000 terminal items + 5 active items took %s (queries=%d sqlRows=%d eventRows=%d)", dur, snapQueries, snapRows, snapEvents)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/snapshot status = %d: %s", rec.Code, rec.Body.String())
	}
	const (
		maxBoundedSQLRows   = 1000
		maxBoundedEventRows = 100
	)
	if snapRows > maxBoundedSQLRows {
		t.Fatalf("GET /api/v1/snapshot read %d SQL rows (>%d bound) on 10k terminal items", snapRows, maxBoundedSQLRows)
	}
	if snapEvents > maxBoundedEventRows {
		t.Fatalf("GET /api/v1/snapshot read %d event rows (>%d bound) on 10k terminal items", snapEvents, maxBoundedEventRows)
	}

	var env struct {
		Data struct {
			FinishedByState map[string]int `json:"finished_by_state"`
			Counts          boardCounts    `json:"counts"`
			DrainSummary    drainSummary   `json:"drain_summary"`
			Items           []itemView     `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}

	// Verify finished_by_state accuracy.
	if env.Data.FinishedByState["landed"] != 9500 || env.Data.FinishedByState["closed"] != 300 || env.Data.FinishedByState["resolved-elsewhere"] != 200 {
		t.Fatalf("finished_by_state = %+v, want landed=9500 closed=300 resolved-elsewhere=200", env.Data.FinishedByState)
	}
	// Verify counts accuracy (active + terminal).
	if env.Data.Counts.ByState["landed"] != 9500 || env.Data.Counts.ByState["closed"] != 300 || env.Data.Counts.ByState["resolved_elsewhere"] != 200 {
		t.Fatalf("counts.by_state terminal = %+v, want landed=9500 closed=300 resolved_elsewhere=200", env.Data.Counts.ByState)
	}
	if env.Data.Counts.Blocked != 1 || env.Data.Counts.ByState["blocked"] != 1 || env.Data.Counts.ByState["in_queue"] != 4 {
		t.Fatalf("counts active = %+v, want blocked=1 in_queue=4", env.Data.Counts)
	}
	// Verify items list is bounded to active items only.
	if len(env.Data.Items) != 5 {
		t.Fatalf("len(items) = %d, want 5 active items", len(env.Data.Items))
	}
	// Verify blocker projection against terminal items.
	byID := map[string]itemView{}
	for _, it := range env.Data.Items {
		byID[it.ItemID] = it
	}
	if byID["active-01"].Projected.State != "blocked" {
		t.Fatalf("active-01 projected = %+v, want blocked (closed blocker term-09500)", byID["active-01"].Projected)
	}
	if byID["active-02"].Projected.State != "in_queue" {
		t.Fatalf("active-02 projected = %+v, want in_queue (landed after-edge term-00001)", byID["active-02"].Projected)
	}
	// Verify spend accuracy (unreported_runs=1 on wire; total_cost_usd/cost_unreported_runs
	// are stripped by marshalClean on the HTTP surface, so verify readGlobalSpendSummary directly).
	if env.Data.DrainSummary.UnreportedRuns != 1 {
		t.Fatalf("unreported_runs = %d, want 1", env.Data.DrainSummary.UnreportedRuns)
	}
	if env.Data.DrainSummary.Dispatched != totalTerminal {
		t.Fatalf("dispatched = %d, want %d", env.Data.DrainSummary.Dispatched, totalTerminal)
	}
	ro, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		totalCost, costSeen, unreported, costUnreported, err := readGlobalSpendSummary(r)
		if err != nil {
			return err
		}
		if !costSeen || math.Abs(totalCost-99.99) > 1e-6 {
			t.Fatalf("readGlobalSpendSummary totalCost=%v costSeen=%v, want 99.99, true", totalCost, costSeen)
		}
		if unreported != 1 || costUnreported != 1 {
			t.Fatalf("readGlobalSpendSummary unreported=(%d,%d), want (1,1)", unreported, costUnreported)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
