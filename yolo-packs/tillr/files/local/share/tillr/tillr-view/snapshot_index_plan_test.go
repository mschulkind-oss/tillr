package main

import (
	"context"
	"database/sql"
	"fmt"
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
			`INSERT INTO items (item_id, title, body_ref, state, rank, updated_at) VALUES (?, ?, ?, 'queued', ?, ?)`,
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
			`INSERT INTO items (item_id, title, body_ref, state, updated_at) VALUES (?, ?, ?, 'landed', ?)`,
			itemID, fmt.Sprintf("Finished item %d", i), "docs/plan.md", finMS,
		); err != nil {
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

	// 1. readRunning must stay < 200ms with 50k historical events and 10 active lanes.
	t0 := time.Now()
	payload, err := readRunningFromStore(ctx, ro, storePath, loopDir, laneRoot, now)
	runningDur := time.Since(t0)
	if err != nil {
		t.Fatalf("readRunningFromStore: %v", err)
	}
	t.Logf("readRunningFromStore with 50k events + 10 active lanes took %s", runningDur)
	if len(payload.Active) != 10 {
		t.Fatalf("Active = %d, want 10", len(payload.Active))
	}
	if len(payload.Finished) != 5 {
		t.Fatalf("Finished = %d, want 5", len(payload.Finished))
	}
	if payload.Throughput == nil || payload.Throughput.TimeGoodputPct < 99.9 {
		t.Fatalf("Throughput = %+v, want ~100%% time goodput", payload.Throughput)
	}
	if runningDur > 200*time.Millisecond {
		t.Fatalf("readRunningFromStore took %s (>200ms budget) on 50k events", runningDur)
	}

	// 2. /api/v1/snapshot cold build must stay < 200ms on the same 50k-event store.
	srv := newServer(ctx, storePath, loopDir, laneRoot, "", dir, "", nil)
	defer srv.close()
	handler := srv.routes()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot?now="+now.Format(time.RFC3339), nil)
	rec := httptest.NewRecorder()
	t1 := time.Now()
	handler.ServeHTTP(rec, req)
	snapDur := time.Since(t1)
	t.Logf("cold GET /api/v1/snapshot with 50k events + 10 active lanes took %s", snapDur)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/snapshot status = %d: %s", rec.Code, rec.Body.String())
	}
	if snapDur > 200*time.Millisecond {
		t.Fatalf("GET /api/v1/snapshot took %s (>200ms budget) on 50k events", snapDur)
	}
}
