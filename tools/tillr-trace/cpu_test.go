package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/telemetry"
	_ "modernc.org/sqlite"
)

func createCPUStore(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	execProviderSeeds(t, db)
	_, err = db.Exec(`
		CREATE TABLE events (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL,
			ts INTEGER NOT NULL,
			object_type TEXT,
			object_id TEXT,
			payload TEXT NOT NULL
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestCPUReadsLaneSamplesFromTelemetryDB(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "state.db")
	db := createCPUStore(t, storePath)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	telemetryDB, err := telemetry.Open(context.Background(), filepath.Join(filepath.Dir(storePath), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Append(context.Background(), telemetryDB, []telemetry.Sample{{Kind: "drain.lane-cpu", TSMillis: at.UnixMilli(), Value: 640, Payload: `{"lane_id":"live","category":"agent","cpu_time_ms":640}`}}); err != nil {
		_ = telemetryDB.Close()
		t.Fatal(err)
	}
	if err := telemetryDB.Close(); err != nil {
		t.Fatal(err)
	}
	report, err := qCPU(storePath, "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Lanes) != 1 || report.Lanes[0].LaneID != "live" || report.Lanes[0].AgentMS != 640 {
		t.Fatalf("telemetry lanes = %+v", report.Lanes)
	}
}

func TestCPUReadsFastGateSamplesFromTelemetryDB(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "state.db")
	db := createCPUStore(t, storePath)
	if _, err := db.Exec(`INSERT INTO runs(run_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-old', 'lane-1', 'pi', 'exited', 1, 2), ('run-new', 'lane-1', 'pi', 'exited', 3, 4); INSERT INTO events(kind, ts, object_type, object_id, payload) VALUES ('drain.fast-gate-timing', 1, 'run', 'run-new', '{"run_id":"run-new","total_cpu_ms":1000}')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	telemetryDB, err := telemetry.Open(context.Background(), filepath.Join(filepath.Dir(storePath), "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := telemetry.Append(context.Background(), telemetryDB, []telemetry.Sample{
		{Kind: "drain.fast-gate-timing", TSMillis: at.UnixMilli(), Payload: `{"run_id":"run-old","total_cpu_ms":900}`},
		{Kind: "drain.fast-gate-timing", TSMillis: at.UnixMilli(), Payload: `{"run_id":"run-new","total_cpu_ms":300}`},
		{Kind: "drain.fast-gate-timing", TSMillis: at.UnixMilli(), Payload: `{"run_id":"run-new","wall_ms":10}`},
	}); err != nil {
		_ = telemetryDB.Close()
		t.Fatal(err)
	}
	if err := telemetryDB.Close(); err != nil {
		t.Fatal(err)
	}

	report, err := qCPU(storePath, "", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if report.GateCPU.PreGateCPUMS != 300 || report.GateCPU.PreGateRuns != 1 {
		t.Fatalf("telemetry gate CPU = %+v, want one measured run-new sample (300ms)", report.GateCPU)
	}
}

func TestCPUStoreAggregationJSONAndTable(t *testing.T) {
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	db := createCPUStore(t, storePath)
	defer db.Close()

	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC).UnixMilli()
	t1 := time.Date(2026, 12, 3, 11, 0, 0, 0, time.UTC).UnixMilli()
	t2 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC).UnixMilli()

	_, err := db.Exec(
		`INSERT INTO runs(run_id, lane_id, backend, state, started_at, finished_at) VALUES ('run-old', 'lane-1', 'pi', 'exited', ?, ?), ('run-new', 'lane-1', 'pi', 'exited', ?, ?)`,
		t0, t0+1000, t1, t1+1000,
	)
	if err != nil {
		t.Fatal(err)
	}

	insertEvent := func(kind string, ts int64, payload string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO events(kind, ts, object_type, object_id, payload) VALUES (?, ?, 'run', 'x', ?)`, kind, ts, payload); err != nil {
			t.Fatal(err)
		}
	}

	// Old event before t1 (should be excluded by --since 2026-12-03T11:00:00Z).
	insertEvent("drain.fast-gate-timing", t0, `{"run_id":"run-old","total_cpu_ms":9999}`)
	insertEvent("drain.lane-cpu", t0, `{"lane_id":"lane-1","run_id":"run-old","category":"agent","step":"run","cpu_time_ms":5000,"cpu_source":"process rusage"}`)

	// Current window events.
	insertEvent("drain.fast-gate-timing", t1, `{"run_id":"run-new","total_cpu_ms":1200}`)
	insertEvent("drain.fast-gate-timing", t2, `{"run_id":"run-new","total_cpu_ms":800}`)
	insertEvent("drain.heavy-progress", t1, `{"tip_sha":"abc","phase":"progress","cpu_time_ms":400}`)
	insertEvent("drain.heavy-progress", t2, `{"tip_sha":"abc","phase":"ended","outcome":"passed","total_cpu_ms":1000}`)

	insertEvent("drain.lane-cpu", t1, `{"lane_id":"lane-1","run_id":"run-new","category":"agent","step":"run","cpu_time_ms":300,"cpu_source":"process rusage"}`)
	insertEvent("drain.lane-cpu", t1, `{"lane_id":"lane-1","run_id":"run-new","category":"pre-gate","step":"gate","cpu_time_ms":1200,"cpu_source":"process rusage"}`)
	insertEvent("drain.lane-cpu", t2, `{"lane_id":"lane-1","run_id":"run-new","category":"staging/git","step":"land","cpu_time_ms":150,"cpu_source":"process rusage"}`)
	insertEvent("drain.lane-cpu", t2, `{"lane_id":"trunk","category":"build","step":"roll","cpu_time_ms":250,"cpu_source":"process rusage"}`)
	insertEvent("drain.lane-cpu", t2, `{"lane_id":"trunk","category":"post-gate","step":"heavy","cpu_time_ms":1000,"cpu_source":"process rusage"}`)

	report, err := qCPU(storePath, "", 0, "2026-12-03T11:00:00Z")
	if err != nil {
		t.Fatalf("qCPU: %v", err)
	}
	if report.GateCPU.PreGateCPUMS != 2000 || report.GateCPU.PostGateCPUMS != 1000 || report.GateCPU.TotalGateCPUMS != 3000 {
		t.Fatalf("unexpected GateCPU totals: %+v", report.GateCPU)
	}
	if report.GateCPU.PreGateRuns != 2 || report.GateCPU.PostGateRuns != 1 {
		t.Fatalf("unexpected GateCPU runs: %+v", report.GateCPU)
	}
	if report.GateCPU.PreToPostRatio == nil || *report.GateCPU.PreToPostRatio != 2.0 {
		t.Fatalf("PreToPostRatio = %v, want 2.0", report.GateCPU.PreToPostRatio)
	}
	if len(report.Lanes) != 2 {
		t.Fatalf("len(Lanes) = %d, want 2: %+v", len(report.Lanes), report.Lanes)
	}
	if report.Lanes[0].LaneID != "lane-1" || report.Lanes[0].AgentMS != 300 || report.Lanes[0].PreGateMS != 1200 || report.Lanes[0].StagingGitMS != 150 || report.Lanes[0].TotalMS != 1650 {
		t.Fatalf("lane-1 = %+v", report.Lanes[0])
	}
	if report.Lanes[1].LaneID != "trunk" || report.Lanes[1].BuildMS != 250 || report.Lanes[1].PostGateMS != 1000 || report.Lanes[1].TotalMS != 1250 {
		t.Fatalf("trunk = %+v", report.Lanes[1])
	}
	if report.LanesTotal.TotalMS != 2900 {
		t.Fatalf("LanesTotal = %+v, want TotalMS=2900", report.LanesTotal)
	}

	// Verify CLI JSON output and human table output.
	table := renderCPU(report)
	for _, want := range []string{"pre-gate vs post-gate:", "pre-gate", "2000", "post-gate", "1000", "ratio=2.00x", "lane-1", "trunk", "total"} {
		if !strings.Contains(table, want) {
			t.Fatalf("renderCPU missing %q:\n%s", want, table)
		}
	}

	rawJSON, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawJSON), `"pre_to_post_ratio":2`) {
		t.Fatalf("unexpected JSON: %s", string(rawJSON))
	}

	// Verify --runs 1 filters to run-new only when no --since is given.
	limited, err := qCPU(storePath, "", 1, "")
	if err != nil {
		t.Fatalf("qCPU --runs 1: %v", err)
	}
	if limited.GateCPU.PreGateCPUMS != 2000 {
		t.Fatalf("--runs 1 PreGateCPUMS = %d, want 2000", limited.GateCPU.PreGateCPUMS)
	}
}

func TestCPUArtifactFallbackAndEmptyStore(t *testing.T) {
	tmp := t.TempDir()
	loopDir := filepath.Join(tmp, "loop")
	runDir := filepath.Join(loopDir, "run-1")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(runDir, "gate.timing.jsonl"), []byte(`{"run_id":"run-1","total_cpu_ms":650}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "lane.cpu.jsonl"), []byte(
		`{"lane_id":"lane-2","run_id":"run-1","category":"agent","step":"run","cpu_time_ms":400,"cpu_source":"process rusage"}`+"\n"+
			`{"lane_id":"lane-2","run_id":"run-1","category":"pre-gate","step":"gate","cpu_time_ms":650,"cpu_source":"process rusage"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := qCPU(filepath.Join(tmp, "missing.db"), loopDir, 0, "")
	if err != nil {
		t.Fatalf("qCPU artifact fallback: %v", err)
	}
	if report.GateCPU.PreGateCPUMS != 650 || report.GateCPU.PostGateCPUMS != 0 || report.GateCPU.PreToPostRatio != nil {
		t.Fatalf("unexpected GateCPU: %+v", report.GateCPU)
	}
	if len(report.Lanes) != 1 || report.Lanes[0].LaneID != "lane-2" || report.Lanes[0].TotalMS != 1050 {
		t.Fatalf("unexpected Lanes: %+v", report.Lanes)
	}
	table := renderCPU(report)
	if !strings.Contains(table, "ratio=-") {
		t.Fatalf("expected ratio=- when post-gate is 0:\n%s", table)
	}
}
