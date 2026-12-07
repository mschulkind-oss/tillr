package main_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

type observatoryFixture struct {
	dir        string
	storePath  string
	loopDir    string
	laneRoot   string
	rootDir    string
	perfDir    string
	planner    string
	vantageCmd string
}

func seedRealisticObservatoryStore(tb testing.TB, now time.Time) observatoryFixture {
	tb.Helper()
	dir := tb.TempDir()
	f := observatoryFixture{
		dir:        dir,
		storePath:  filepath.Join(dir, "state.db"),
		loopDir:    filepath.Join(dir, "loop"),
		laneRoot:   filepath.Join(dir, "lanes"),
		rootDir:    filepath.Join(dir, "repo"),
		perfDir:    filepath.Join(dir, "perf"),
		planner:    filepath.Join(dir, "stub-drain.sh"),
		vantageCmd: filepath.Join(dir, "stub-vantage.sh"),
	}
	for _, d := range []string{f.loopDir, f.laneRoot, f.rootDir, f.perfDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			tb.Fatalf("creating %s: %v", d, err)
		}
	}
	if out, err := exec.Command("git", "init", f.rootDir).CombinedOutput(); err != nil {
		tb.Fatalf("git init %s: %v\n%s", f.rootDir, err, out)
	}
	if err := os.WriteFile(f.planner, []byte("#!/bin/sh\nprintf '%s' '{\"event_head_seq\":1,\"rows\":[],\"summary\":{\"held\":{}}}'\n"), 0o755); err != nil {
		tb.Fatalf("writing stub planner: %v", err)
	}
	if err := os.WriteFile(f.vantageCmd, []byte("#!/bin/sh\nprintf '%s' '{\"index\":{\"documents\":[]}}'\n"), 0o755); err != nil {
		tb.Fatalf("writing stub vantage: %v", err)
	}

	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		tb.Fatalf("creating store: %v", err)
	}
	if err := s.Close(); err != nil {
		tb.Fatalf("closing store: %v", err)
	}

	schema, err := os.ReadFile(filepath.Join("testdata", "serve-fixture.sql"))
	if err != nil {
		tb.Fatalf("reading fixture schema: %v", err)
	}

	db, err := sql.Open("sqlite", "file:"+f.storePath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		tb.Fatalf("opening store to seed: %v", err)
	}
	defer db.Close()

	tx, err := db.Begin()
	if err != nil {
		tb.Fatalf("beginning seed tx: %v", err)
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.Exec(string(schema)); err != nil {
		tb.Fatalf("applying fixture schema: %v", err)
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (
		session_id TEXT PRIMARY KEY,
		started_at INTEGER NOT NULL,
		refreshed_at INTEGER NOT NULL,
		next_pass_at INTEGER NOT NULL,
		ended_at INTEGER
	)`); err != nil {
		tb.Fatalf("creating drain_sessions: %v", err)
	}

	// Seed 200 items: 15 ready in-queue, 10 blocked, 175 landed.
	var items []item.SeedItem
	for i := 0; i < 15; i++ {
		items = append(items, item.SeedItem{
			ItemID: fmt.Sprintf("item-q-%03d", i),
			Title:  fmt.Sprintf("Queued item %d", i),
			State:  "in-queue",
			Rank:   fmt.Sprintf("a%03d", i),
		})
	}
	for i := 0; i < 10; i++ {
		items = append(items, item.SeedItem{
			ItemID: fmt.Sprintf("item-blk-%03d", i),
			Title:  fmt.Sprintf("Blocked item %d", i),
			State:  "blocked",
			Rank:   fmt.Sprintf("b%03d", i),
		})
	}
	for i := 0; i < 175; i++ {
		items = append(items, item.SeedItem{
			ItemID: fmt.Sprintf("item-land-%03d", i),
			Title:  fmt.Sprintf("Landed item %d", i),
			State:  "landed",
			Rank:   fmt.Sprintf("z%03d", i),
		})
	}
	if err := item.SeedItems(tx, items...); err != nil {
		tb.Fatalf("seeding items: %v", err)
	}

	nowMS := now.UnixMilli()

	// Seed 2000 runs across the items.
	runStmt, err := tx.Prepare(`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, machine_state, exit_code, end_cause, started_at, finished_at, usage_tokens, usage_cost_usd)
		VALUES (?, ?, ?, 'pi-build', 'build', 'ended', 'ended', 0, 'landed', ?, ?, 1500, 0.02)`)
	if err != nil {
		tb.Fatalf("preparing runs insert: %v", err)
	}
	defer runStmt.Close()
	for i := 0; i < 2000; i++ {
		itemID := items[i%len(items)].ItemID
		laneID := fmt.Sprintf("lane-%02d", i%4)
		started := now.Add(-time.Duration(2000-i) * time.Minute).UnixMilli()
		finished := started + 30000
		if _, err := runStmt.Exec(fmt.Sprintf("run-seed-%04d", i), itemID, laneID, started, finished); err != nil {
			tb.Fatalf("inserting run %d: %v", i, err)
		}
	}

	// Seed 3000+ events: item.add / item.update across 1h/24h/48h/7d windows + run events.
	evStmt, err := tx.Prepare(`INSERT INTO events (ts, kind, object_id, payload) VALUES (?, ?, ?, ?)`)
	if err != nil {
		tb.Fatalf("preparing events insert: %v", err)
	}
	defer evStmt.Close()

	// Item lifecycle events for throughput windows (7d, 48h, 24h, 1h).
	t72h := now.Add(-72 * time.Hour).UnixMilli()
	t36h := now.Add(-36 * time.Hour).UnixMilli()
	t12h := now.Add(-12 * time.Hour).UnixMilli()
	t30m := now.Add(-30 * time.Minute).UnixMilli()
	t15m := now.Add(-15 * time.Minute).UnixMilli()
	lifecycleEvents := []struct {
		ts      int64
		kind    string
		objID   string
		payload string
	}{
		{t72h, "item.add", "item-q-000", `{"item_id":"item-q-000","state":"in-queue"}`},
		{t36h, "item.add", "item-q-001", `{"item_id":"item-q-001","state":"in-queue"}`},
		{t12h, "item.add", "item-q-002", `{"item_id":"item-q-002","state":"in-queue"}`},
		{t30m, "item.add", "item-q-003", `{"item_id":"item-q-003","state":"in-queue"}`},
		{t15m, "item.add", "item-q-004", `{"item_id":"item-q-004","state":"in-queue"}`},
		{t15m, "item.update", "item-blk-000", `{"item_id":"item-blk-000","state":"blocked"}`},
	}
	for _, ev := range lifecycleEvents {
		if _, err := evStmt.Exec(ev.ts, ev.kind, ev.objID, ev.payload); err != nil {
			tb.Fatalf("inserting lifecycle event: %v", err)
		}
	}
	for i := 0; i < 3000; i++ {
		ts := now.Add(-time.Duration(3000-i) * time.Minute).UnixMilli()
		kind := "run.start"
		if i%2 == 1 {
			kind = "run.end"
		}
		objID := fmt.Sprintf("run-seed-%04d", i%2000)
		if _, err := evStmt.Exec(ts, kind, objID, `{}`); err != nil {
			tb.Fatalf("inserting event %d: %v", i, err)
		}
	}

	// Seed alert_episodes: 3 live unsettled, 25 open+settled, 25 resolved.
	alertStmt, err := tx.Prepare(`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, settlement_state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, observation_count, bundle_json)
		VALUES (?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, 1, '{}')`)
	if err != nil {
		tb.Fatalf("preparing alert_episodes insert: %v", err)
	}
	defer alertStmt.Close()
	for i := 0; i < 3; i++ {
		state, settle := "open", "uninvestigated"
		if i == 1 {
			state, settle = "acknowledged", "investigating"
		}
		if _, err := alertStmt.Exec(fmt.Sprintf("alert-live-%d", i), "rule.live", fmt.Sprintf("sub-live-%d", i),
			state, settle, "critical", fmt.Sprintf("fp-live-%d", i), i+1, nowMS-60000, i+1, nowMS-60000); err != nil {
			tb.Fatalf("inserting live alert %d: %v", i, err)
		}
	}
	for i := 0; i < 25; i++ {
		if _, err := alertStmt.Exec(fmt.Sprintf("alert-settled-%d", i), "rule.settled", fmt.Sprintf("sub-settled-%d", i),
			"open", "settled", "warning", fmt.Sprintf("fp-settled-%d", i), 10+i, nowMS-50000, 10+i, nowMS-50000); err != nil {
			tb.Fatalf("inserting settled alert %d: %v", i, err)
		}
	}
	for i := 0; i < 25; i++ {
		if _, err := alertStmt.Exec(fmt.Sprintf("alert-resolved-%d", i), "rule.resolved", fmt.Sprintf("sub-resolved-%d", i),
			"resolved", "settled", "warning", fmt.Sprintf("fp-resolved-%d", i), 50+i, nowMS-40000, 50+i, nowMS-40000); err != nil {
			tb.Fatalf("inserting resolved alert %d: %v", i, err)
		}
	}

	// Seed dispatches so /api/v1/passes has pass clocks and reads loopDir.
	dispStmt, err := tx.Prepare(`INSERT INTO dispatches (decision_id, item_id, lane_id, run_id, action, reason, dispatched_at)
		VALUES (?, ?, ?, ?, 'dispatch', 'ready', ?)`)
	if err != nil {
		tb.Fatalf("preparing dispatches insert: %v", err)
	}
	defer dispStmt.Close()
	for i := 0; i < 5; i++ {
		if _, err := dispStmt.Exec(
			fmt.Sprintf("dec-%03d", i),
			items[i%len(items)].ItemID,
			fmt.Sprintf("lane-%02d", i%4),
			fmt.Sprintf("run-seed-%04d", i),
			now.Add(-time.Duration(i+1)*time.Hour).UnixMilli(),
		); err != nil {
			tb.Fatalf("inserting dispatch %d: %v", i, err)
		}
	}

	// Seed a live active drain session newer than the old stop event, with at least
	// hangGuard headroom so startup and request latency cannot expire the 2s heartbeat window.
	refreshNow := time.Now().UTC()
	sessionStart := refreshNow.Add(-30 * time.Minute).UnixMilli()
	sessionRefresh := refreshNow.Add(hangGuard).UnixMilli()
	sessionNext := refreshNow.Add(hangGuard + 60*time.Second).UnixMilli()
	if _, err := tx.Exec(`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, ended_at)
		VALUES ('sess-live-integ', ?, ?, ?, NULL)`, sessionStart, sessionRefresh, sessionNext); err != nil {
		tb.Fatalf("inserting live drain session: %v", err)
	}

	if err := tx.Commit(); err != nil {
		tb.Fatalf("committing seed tx: %v", err)
	}

	// Write an older valid drain result with stop="quota-hit", plus malformed legacy pass files.
	oldStopAt := now.Add(-2 * time.Hour).UTC()
	stamp := oldStopAt.Format("20060102T150405Z")
	payload, err := json.Marshal(map[string]any{
		"stop":   "quota-hit",
		"ticks":  1,
		"detail": "a full tick planned nothing dispatchable",
	})
	if err != nil {
		tb.Fatalf("marshaling loop result: %v", err)
	}
	validPass, err := record.Encode(record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          "drain.loop",
		ID:            "loop-" + stamp,
		Producer:      record.Producer{System: record.System, Utility: "drain", Version: "0.1.0"},
		CreatedAt:     oldStopAt,
		Payload:       payload,
	})
	if err != nil {
		tb.Fatalf("encoding loop result: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.loopDir, "drain-"+stamp+".json"), validPass, 0o644); err != nil {
		tb.Fatalf("writing valid pass file: %v", err)
	}
	malformedMissingStop := `{"record_version":1,"command":"tillr-drain loop","result":{"started_at":"2026-12-06T14:00:00Z","finished_at":"2026-12-06T14:05:00Z","stop":"","passes":0}}`
	if err := os.WriteFile(filepath.Join(f.loopDir, "drain-84944-84962.json"), []byte(malformedMissingStop), 0o644); err != nil {
		tb.Fatalf("writing malformed legacy pass file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(f.loopDir, "drain-corrupt.json"), []byte(`{truncated`), 0o644); err != nil {
		tb.Fatalf("writing corrupt pass file: %v", err)
	}

	return f
}

type runningObservatory struct {
	baseURL string
	cmd     *exec.Cmd
	perfDir string
	stderr  *bytes.Buffer
	done    chan error
}

func startRealObservatoryServer(tb testing.TB, f observatoryFixture) *runningObservatory {
	tb.Helper()

	cmd := exec.Command(viewBinPath(tb),
		"serve",
		"--store", f.storePath,
		"--loop-dir", f.loopDir,
		"--lane-root", f.laneRoot,
		"--root", f.rootDir,
		"--addr", "127.0.0.1:0",
		"--perf-log", f.perfDir,
		"--tillr-drain", f.planner,
		"--questions-cmd", f.vantageCmd,
		"--no-notify",
	)
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TILLR_LAUNCHER=") || strings.HasPrefix(kv, "BOARD_DB=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env

	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		tb.Fatalf("creating stderr pipe: %v", err)
	}
	cmd.Stdout = io.Discard

	if err := cmd.Start(); err != nil {
		tb.Fatalf("starting tillr-view serve: %v", err)
	}

	ready := make(chan struct{})
	var stderrBuf bytes.Buffer
	var baseURL string
	done := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stderrPipe)
		signaled := false
		for scanner.Scan() {
			line := scanner.Text()
			stderrBuf.WriteString(line)
			stderrBuf.WriteByte('\n')
			if !signaled {
				if u, ok := extractServedBaseURL(line); ok {
					baseURL = u
					signaled = true
					close(ready)
				}
			}
		}
		if !signaled {
			close(ready)
		}
	}()
	go func() {
		done <- cmd.Wait()
	}()

	timer := time.NewTimer(hangGuard)
	defer timer.Stop()
	select {
	case <-ready:
	case <-timer.C:
		_ = cmd.Process.Kill()
		tb.Fatalf("tillr-view serve did not become ready within %s\nstderr:\n%s", hangGuard, stderrBuf.String())
	}

	// Verify it did not exit prematurely.
	select {
	case err := <-done:
		tb.Fatalf("tillr-view serve exited before serving (%v)\nstderr:\n%s", err, stderrBuf.String())
	default:
	}
	if baseURL == "" {
		_ = cmd.Process.Kill()
		tb.Fatalf("tillr-view serve became ready without logging its listening address\nstderr:\n%s", stderrBuf.String())
	}

	return &runningObservatory{
		baseURL: baseURL,
		cmd:     cmd,
		perfDir: f.perfDir,
		stderr:  &stderrBuf,
		done:    done,
	}
}

func (o *runningObservatory) stop(tb testing.TB) {
	tb.Helper()
	if o.cmd.Process == nil {
		return
	}
	_ = o.cmd.Process.Signal(os.Interrupt)
	timer := time.NewTimer(hangGuard)
	defer timer.Stop()
	select {
	case err := <-o.done:
		if err != nil {
			tb.Fatalf("tillr-view serve exited with error on interrupt: %v\nstderr:\n%s", err, o.stderr.String())
		}
	case <-timer.C:
		_ = o.cmd.Process.Kill()
		tb.Fatalf("tillr-view serve did not exit within %s", hangGuard)
	}
}

func (o *runningObservatory) waitForBuildStarted(tb testing.TB, storePath string) {
	tb.Helper()
	objID := fmt.Sprintf("view-%d", o.cmd.Process.Pid)
	db, err := sql.Open("sqlite", "file:"+storePath+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		tb.Fatalf("opening store to wait for drain.build-started: %v", err)
	}
	defer db.Close()

	timer := time.NewTimer(hangGuard)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	for {
		var count int
		err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.build-started' AND object_id = ?`, objID).Scan(&count)
		if err == nil && count > 0 {
			return
		}
		select {
		case exitErr := <-o.done:
			tb.Fatalf("tillr-view serve exited before recording drain.build-started (%v)\nstderr:\n%s", exitErr, o.stderr.String())
		case <-timer.C:
			tb.Fatalf("timed out after %s waiting for drain.build-started (%s) in %s (last err: %v)", hangGuard, objID, storePath, err)
		case <-ticker.C:
		}
	}
}

func TestObservatoryRealServerIntegration(t *testing.T) {
	_ = viewBinPath(t)
	now := time.Now().UTC()
	f := seedRealisticObservatoryStore(t, now)
	srv := startRealObservatoryServer(t, f)
	srv.waitForBuildStarted(t, f.storePath)

	endpoints := []string{
		"/api/v1/control-room",
		"/api/v1/snapshot",
		"/api/v1/waiting",
		"/api/v1/roadmap",
		"/api/v1/passes",
	}

	coldReqIDs := make(map[string]string, len(endpoints))
	warmReqIDs := make(map[string]string, len(endpoints))
	coldBodies := make(map[string][]byte, len(endpoints))

	fetchEndpoint := func(ep string) (string, []byte) {
		t.Helper()
		start := time.Now()
		resp, err := http.Get(srv.baseURL + ep)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("GET %s failed: %v", ep, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading %s body: %v", ep, err)
		}
		t.Logf("diagnostic GET %s status=%d bytes=%d elapsed=%s", ep, resp.StatusCode, len(body), elapsed)

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d, want 200; body=%s", ep, resp.StatusCode, string(body))
		}
		bodyStr := string(body)
		if strings.Contains(bodyStr, "unknown-route") {
			t.Fatalf("GET %s returned unknown-route error: %s", ep, bodyStr)
		}
		if strings.Contains(bodyStr, "Passes refused") {
			t.Fatalf("GET %s returned Passes refused error: %s", ep, bodyStr)
		}
		reqID := resp.Header.Get("X-Request-Id")
		if reqID == "" {
			t.Fatalf("GET %s missing X-Request-Id header", ep)
		}
		return reqID, body
	}

	// Pass 1 (cold): hit all 5 endpoints and capture responses for invariant checks.
	for _, ep := range endpoints {
		id, body := fetchEndpoint(ep)
		coldReqIDs[ep] = id
		coldBodies[ep] = body
	}
	// Pass 2 (settle): ensure every endpoint's cache is populated at the settled event_head_seq
	// (startup may append a drain.build-started event asynchronously during pass 1).
	for _, ep := range endpoints {
		_, _ = fetchEndpoint(ep)
	}
	// Pass 3 (warm repeat): every endpoint must hit shared_cache.
	for _, ep := range endpoints {
		id, _ := fetchEndpoint(ep)
		warmReqIDs[ep] = id
	}

	// Verify cross-surface truth invariants on the seeded store.
	{
		var snapEnv struct {
			Data struct {
				DrainSummary *struct {
					Active     bool   `json:"active"`
					Stop       any    `json:"stop"`
					StopReason string `json:"stop_reason"`
				} `json:"drain_summary"`
			} `json:"data"`
		}
		if err := json.Unmarshal(coldBodies["/api/v1/snapshot"], &snapEnv); err != nil {
			t.Fatalf("decoding /api/v1/snapshot: %v", err)
		}
		if snapEnv.Data.DrainSummary == nil {
			t.Fatalf("expected drain_summary in /api/v1/snapshot")
		}
		if !snapEnv.Data.DrainSummary.Active {
			t.Errorf("/api/v1/snapshot drain_summary.active=false, want true")
		}
		if snapEnv.Data.DrainSummary.Stop != nil || snapEnv.Data.DrainSummary.StopReason != "" {
			t.Errorf("/api/v1/snapshot leaked stale stop despite newer live heartbeat: stop=%#v reason=%q",
				snapEnv.Data.DrainSummary.Stop, snapEnv.Data.DrainSummary.StopReason)
		}
	}

	{
		var passesEnv struct {
			Data []json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(coldBodies["/api/v1/passes"], &passesEnv); err != nil {
			t.Fatalf("decoding /api/v1/passes: %v", err)
		}
		if len(passesEnv.Data) < 1 {
			t.Errorf("/api/v1/passes returned %d passes, want >= 1", len(passesEnv.Data))
		}
	}

	{
		var crEnv struct {
			Data struct {
				Alerts struct {
					Active int `json:"active"`
				} `json:"alerts"`
				OQRunway struct {
					TotalQueueReady int `json:"total_queue_ready"`
				} `json:"oq_runway"`
				Throughput []struct {
					Window         string `json:"window"`
					ItemsAdded     int    `json:"items_added"`
					QueueStart     int    `json:"queue_start"`
					QueueNow       int    `json:"queue_now"`
					NetQueueChange int    `json:"net_queue_change"`
				} `json:"throughput"`
			} `json:"data"`
		}
		if err := json.Unmarshal(coldBodies["/api/v1/control-room"], &crEnv); err != nil {
			t.Fatalf("decoding /api/v1/control-room: %v", err)
		}
		if crEnv.Data.Alerts.Active != 3 {
			t.Errorf("/api/v1/control-room alerts.active=%d, want 3 (live unsettled alerts only)", crEnv.Data.Alerts.Active)
		}
		if crEnv.Data.OQRunway.TotalQueueReady != 15 {
			t.Errorf("/api/v1/control-room oq_runway.total_queue_ready=%d, want 15", crEnv.Data.OQRunway.TotalQueueReady)
		}
		if len(crEnv.Data.Throughput) == 0 {
			t.Fatalf("/api/v1/control-room throughput is empty")
		}
		byWindow := make(map[string]struct {
			ItemsAdded     int
			QueueStart     int
			QueueNow       int
			NetQueueChange int
		}, len(crEnv.Data.Throughput))
		for _, row := range crEnv.Data.Throughput {
			byWindow[row.Window] = struct {
				ItemsAdded     int
				QueueStart     int
				QueueNow       int
				NetQueueChange int
			}{row.ItemsAdded, row.QueueStart, row.QueueNow, row.NetQueueChange}
		}
		if w1h := byWindow["1h"]; w1h.ItemsAdded != 2 || w1h.QueueNow <= w1h.QueueStart {
			t.Errorf("/api/v1/control-room throughput 1h=%+v, want items_added=2 and queue growth", w1h)
		}
		if w7d := byWindow["7d"]; w7d.ItemsAdded != 5 {
			t.Errorf("/api/v1/control-room throughput 7d=%+v, want items_added=5", w7d)
		}
	}

	for _, ep := range []string{"/api/v1/waiting", "/api/v1/roadmap"} {
		var env struct {
			Snapshot struct {
				Build struct {
					Digest string `json:"digest"`
				} `json:"build"`
			} `json:"snapshot"`
		}
		if err := json.Unmarshal(coldBodies[ep], &env); err != nil {
			t.Fatalf("decoding %s: %v", ep, err)
		}
		if env.Snapshot.Build.Digest == "" {
			t.Errorf("%s missing snapshot.build.digest", ep)
		}
	}

	// Stop the server cleanly so its perf log is flushed, then verify recorded cache-reuse observables.
	srv.stop(t)

	perfFiles, err := filepath.Glob(filepath.Join(f.perfDir, "server-*.jsonl"))
	if err != nil || len(perfFiles) == 0 {
		t.Fatalf("expected perf log files in %s, got %v (err=%v)", f.perfDir, perfFiles, err)
	}
	type perfRecord struct {
		Kind   string         `json:"kind"`
		ID     string         `json:"id"`
		Path   string         `json:"path"`
		Status int            `json:"status"`
		MS     float64        `json:"ms"`
		Phases map[string]any `json:"phases"`
	}
	byID := make(map[string]perfRecord)
	for _, pf := range perfFiles {
		raw, err := os.ReadFile(pf)
		if err != nil {
			t.Fatalf("reading perf log %s: %v", pf, err)
		}
		scanner := bufio.NewScanner(bytes.NewReader(raw))
		for scanner.Scan() {
			var rec perfRecord
			if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
				continue
			}
			if rec.Kind == "request" && rec.ID != "" {
				byID[rec.ID] = rec
			}
		}
	}

	for _, ep := range endpoints {
		coldRec, ok := byID[coldReqIDs[ep]]
		if !ok {
			t.Fatalf("missing perf log record for cold %s (id=%s)", ep, coldReqIDs[ep])
		}
		if got, _ := coldRec.Phases["shared_cache"].(string); got != "miss" {
			t.Errorf("cold %s recorded shared_cache=%q, want \"miss\" (phases=%v)", ep, got, coldRec.Phases)
		}

		warmRec, ok := byID[warmReqIDs[ep]]
		if !ok {
			t.Fatalf("missing perf log record for warm %s (id=%s)", ep, warmReqIDs[ep])
		}
		if got, _ := warmRec.Phases["shared_cache"].(string); got != "hit" {
			if db, err := sql.Open("sqlite", "file:"+f.storePath+"?mode=ro"); err == nil {
				var maxSeq int64
				_ = db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&maxSeq)
				rows, _ := db.Query(`SELECT seq, kind, object_id FROM events WHERE seq >= 3005 ORDER BY seq`)
				var evs []string
				if rows != nil {
					for rows.Next() {
						var seq int64
						var kind, obj string
						_ = rows.Scan(&seq, &kind, &obj)
						evs = append(evs, fmt.Sprintf("%d:%s:%s", seq, kind, obj))
					}
					rows.Close()
				}
				db.Close()
				t.Logf("events maxSeq=%d tail=%v", maxSeq, evs)
			}
			t.Errorf("warm %s recorded shared_cache=%q, want \"hit\" (phases=%v)\nstderr:\n%s", ep, got, warmRec.Phases, srv.stderr.String())
		}
		t.Logf("diagnostic perf %s: cold_ms=%.2f (shared_cache=%v) warm_ms=%.2f (shared_cache=%v)",
			ep, coldRec.MS, coldRec.Phases["shared_cache"], warmRec.MS, warmRec.Phases["shared_cache"])
	}
}

func BenchmarkObservatoryWarmRequests(b *testing.B) {
	f := seedRealisticObservatoryStore(b, time.Now().UTC())
	srv := startRealObservatoryServer(b, f)
	defer srv.stop(b)

	endpoints := []string{
		"/api/v1/control-room",
		"/api/v1/snapshot",
		"/api/v1/waiting",
		"/api/v1/roadmap",
		"/api/v1/passes",
	}
	for _, ep := range endpoints {
		resp, err := http.Get(srv.baseURL + ep)
		if err != nil {
			b.Fatalf("warmup GET %s: %v", ep, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	for _, ep := range endpoints {
		b.Run(ep, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				resp, err := http.Get(srv.baseURL + ep)
				if err != nil {
					b.Fatalf("GET %s: %v", ep, err)
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					b.Fatalf("GET %s status=%d", ep, resp.StatusCode)
				}
			}
		})
	}
}
