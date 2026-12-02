package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createTestStoreDB(t *testing.T, dbPath string, runs []struct {
	runID     string
	startedAt int64
}) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE runs (
		run_id TEXT PRIMARY KEY,
		item_id TEXT,
		lane_id TEXT,
		backend TEXT,
		state TEXT,
		exit_code INTEGER,
		started_at INTEGER,
		finished_at INTEGER,
		artifact_refs TEXT
	)`); err != nil {
		t.Fatalf("create runs table: %v", err)
	}
	for _, r := range runs {
		if _, err := db.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs)
			 VALUES (?, 'item-1', 'lane-1', 'pi-build', 'done', 0, ?, ?, '[]')`,
			r.runID, r.startedAt, r.startedAt+1000,
		); err != nil {
			t.Fatalf("insert run %s: %v", r.runID, err)
		}
	}
}

func captureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return code, buf.String()
}

func TestSlowSingleRunJSONTextAndReadOnly(t *testing.T) {
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	loopDir := filepath.Join(tmp, "loop")
	traceRoot := filepath.Join(tmp, "trace")
	runID := "run-slow-1"
	runDir := filepath.Join(loopDir, runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestStoreDB(t, storePath, []struct {
		runID     string
		startedAt int64
	}{{runID: runID, startedAt: 1000}})

	// 1. steps.jsonl (with a 500ms unaccounted gap between plan and run)
	stepsData := strings.Join([]string{
		`{"step":"plan","started_at_ms":1000,"finished_at_ms":1200,"exit_code":0}`,
		`{"step":"run","started_at_ms":1700,"finished_at_ms":3700,"exit_code":0}`,
		`{"step":"gate","started_at_ms":3700,"finished_at_ms":4700,"exit_code":0}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(runDir, "steps.jsonl"), []byte(stepsData), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. gate.timing.jsonl
	timingData := `{"run_id":"run-slow-1","gate_execution_id":"g1","wall_ms":1000,"exit_code":0,"checks":{"go-affected":{"execution":"ran","wall_ms":800,"cpu_time_ms":500,"cpu_source":"kernel task-clock counter","budget_ms":400,"over_budget_ms":100}}}` + "\n"
	if err := os.WriteFile(filepath.Join(runDir, "gate.timing.jsonl"), []byte(timingData), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. gate.verdict.json
	verdictData := `{"record_version":1,"kind":"gate.verdict","id":"v-1","payload":{"checks":[{"check_id":"go-affected","result":"pass","wall_ms":800,"cpu_time_ms":500,"cpu_source":"kernel task-clock counter","execution":"ran"},{"check_id":"lint","result":"pass","wall_ms":200,"execution":"reused"}]}}`
	if err := os.WriteFile(filepath.Join(runDir, "gate.verdict.json"), []byte(verdictData), 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. gate.slowness-profile.json
	profileData := `{
		"record_version": 1,
		"kind": "gate.slowness-profile",
		"verdict_id": "v-1",
		"run_id": "run-slow-1",
		"generated_at": "2026-12-01T00:00:00Z",
		"checks": [{
			"check_id": "go-affected",
			"execution": "ran",
			"result": "pass",
			"wall_ms": 800,
			"cpu_time_ms": 500,
			"cpu_source": "kernel task-clock counter",
			"cpu_utilization_ratio": 0.625,
			"budget": {"cpu_budget_ms": 400, "wall_target_ms": 900, "over_cpu_budget_ms": 100, "over_wall_target_ms": 0},
			"top_tests": [{"package": "pkg/a", "test": "TestSlow", "elapsed_ms": 450, "parallel": false, "cached": false}],
			"parallelism": {"total_tests": 5, "parallel_tests": 0, "serial_tests": 5, "pause_events_seen": 0, "runner_parallel_limit": 1},
			"builds": {"go_build_invocations": 2, "cached_packages": 1, "uncached_packages": 1, "test_subprocess_builds": [{"file": "a_test.go", "test": "TestBuild", "count": 2}]},
			"structural_findings": [{"rule": "forbid_explicit_sleep", "file": "a_test.go", "symbol": "TestSleep", "severity": "profile", "detail": "time.Sleep(100ms)"}]
		}]
	}`
	if err := os.WriteFile(filepath.Join(runDir, "gate.slowness-profile.json"), []byte(profileData), 0o644); err != nil {
		t.Fatal(err)
	}

	// 5. proc-exec.jsonl
	procData := `{"argv":["go","build","."],"duration_ms":300,"exit_code":0}` + "\n"
	if err := os.WriteFile(filepath.Join(runDir, "proc-exec.jsonl"), []byte(procData), 0o644); err != nil {
		t.Fatal(err)
	}

	dbBefore, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	entriesBefore, err := os.ReadDir(runDir)
	if err != nil {
		t.Fatal(err)
	}

	// Single-run JSON
	code, out := captureStdout(t, func() int {
		return runCLI([]string{"--trace-root", traceRoot, "--store", storePath, "--loop-dir", loopDir, "slow", "--json", runID})
	})
	if code != 0 {
		t.Fatalf("slow --json exit %d: %s", code, out)
	}
	if strings.Contains(out, "\\u003c") {
		t.Fatalf("expected unescaped HTML in JSON output: %s", out)
	}

	var report SlowRunReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("unmarshal report: %v\n%s", err, out)
	}
	if report.Mode != "single" || report.RunID != runID {
		t.Fatalf("unexpected mode/runID: %+v", report)
	}
	if report.TotalWallMS != 3700 || report.UnaccountedMS != 500 {
		t.Fatalf("wall=%d unaccounted=%d, want 3700/500", report.TotalWallMS, report.UnaccountedMS)
	}
	if len(report.Phases) != 4 || report.Phases[3].Phase != "unaccounted" {
		t.Fatalf("expected 4 phases with trailing unaccounted, got %+v", report.Phases)
	}
	if len(report.GateChecks) != 2 {
		t.Fatalf("expected 2 gate_checks, got %d", len(report.GateChecks))
	}
	if len(report.Unreadable) != 0 {
		t.Fatalf("expected 0 unreadable, got %+v", report.Unreadable)
	}
	if report.ProcSummary.TotalProcs != 1 || report.ProcSummary.GoBuilds != 1 {
		t.Fatalf("unexpected proc_summary: %+v", report.ProcSummary)
	}

	kinds := map[string]bool{}
	for _, b := range report.Bottlenecks {
		kinds[b.Kind] = true
	}
	for _, want := range []string{"phase", "check", "test", "redundant_build", "explicit_sleep", "serial_tests"} {
		if !kinds[want] {
			t.Fatalf("missing bottleneck kind %q in %+v", want, report.Bottlenecks)
		}
	}

	// Single-run text table
	code, textOut := captureStdout(t, func() int {
		return runCLI([]string{"--trace-root", traceRoot, "--store", storePath, "--loop-dir", loopDir, "slow", runID})
	})
	if code != 0 {
		t.Fatalf("slow text exit %d", code)
	}
	for _, want := range []string{"slow run run-slow-1", "phases:", "gate_checks:", "bottlenecks:", "go-affected"} {
		if !strings.Contains(textOut, want) {
			t.Fatalf("text output missing %q:\n%s", want, textOut)
		}
	}

	// Read-only guarantee: no new files, no DB modification
	dbAfter, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dbBefore, dbAfter) {
		t.Fatal("store DB bytes changed after read-only tillr-trace slow")
	}
	entriesAfter, err := os.ReadDir(runDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesBefore) != len(entriesAfter) {
		t.Fatalf("runDir file count changed: %d -> %d", len(entriesBefore), len(entriesAfter))
	}
	if _, err := os.Stat(storePath + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("unexpected WAL file created")
	}
}

func TestSlowUnreadableSidecars(t *testing.T) {
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	loopDir := filepath.Join(tmp, "loop")
	runID := "run-corrupt"
	runDir := filepath.Join(loopDir, runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	createTestStoreDB(t, storePath, []struct {
		runID     string
		startedAt int64
	}{{runID: runID, startedAt: 1000}})

	// Corrupt steps.jsonl and gate.verdict.json; leave the other 3 missing.
	if err := os.WriteFile(filepath.Join(runDir, "steps.jsonl"), []byte("{not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "gate.verdict.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, out := captureStdout(t, func() int {
		return runCLI([]string{"--store", storePath, "--loop-dir", loopDir, "slow", "--json", runID})
	})
	if code != 0 {
		t.Fatalf("expected exit 0 on missing/corrupt sidecars, got %d", code)
	}
	var report SlowRunReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(report.Unreadable) != 5 {
		t.Fatalf("expected 5 unreadable entries (2 corrupt + 3 missing), got %+v", report.Unreadable)
	}
	states := map[string]string{}
	for _, u := range report.Unreadable {
		states[u.Artifact] = u.State
	}
	if states["steps.jsonl"] != "corrupt" || states["gate.verdict.json"] != "corrupt" {
		t.Fatalf("expected corrupt state for steps.jsonl and gate.verdict.json, got %+v", states)
	}
	if states["gate.timing.jsonl"] != "missing" || states["gate.slowness-profile.json"] != "missing" || states["proc-exec.jsonl"] != "missing" {
		t.Fatalf("expected missing state for absent sidecars, got %+v", states)
	}
}

func TestSlowAggregateAndCheckFilter(t *testing.T) {
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	loopDir := filepath.Join(tmp, "loop")

	var storeRuns []struct {
		runID     string
		startedAt int64
	}
	// Create 3 runs: run-1 (oldest), run-2, run-3 (newest)
	for i := 1; i <= 3; i++ {
		rid := fmt.Sprintf("run-%d", i)
		storeRuns = append(storeRuns, struct {
			runID     string
			startedAt int64
		}{runID: rid, startedAt: int64(i * 1000)})
		runDir := filepath.Join(loopDir, rid)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		gateWall := int64(i * 100) // 100, 200, 300
		steps := fmt.Sprintf(`{"step":"gate","started_at_ms":1000,"finished_at_ms":%d,"exit_code":0}`+"\n", 1000+gateWall)
		if err := os.WriteFile(filepath.Join(runDir, "steps.jsonl"), []byte(steps), 0o644); err != nil {
			t.Fatal(err)
		}
		overCPU := int64(0)
		if i >= 2 {
			overCPU = 50
		}
		prof := fmt.Sprintf(`{
			"record_version": 1,
			"kind": "gate.slowness-profile",
			"checks": [
				{
					"check_id": "go-affected",
					"execution": "ran",
					"result": "pass",
					"wall_ms": %d,
					"cpu_time_ms": %d,
					"cpu_source": "kernel task-clock counter",
					"budget": {"cpu_budget_ms": 150, "wall_target_ms": 250, "over_cpu_budget_ms": %d, "over_wall_target_ms": %d},
					"top_tests": [{"package": "p", "test": "TestA", "elapsed_ms": %d, "parallel": false, "cached": false}],
					"structural_findings": [{"rule": "forbid_explicit_sleep", "file": "a_test.go", "symbol": "TestA", "severity": "profile", "detail": "sleep"}]
				},
				{
					"check_id": "lint",
					"execution": "ran",
					"result": "pass",
					"wall_ms": 50,
					"cpu_time_ms": 40,
					"cpu_source": "kernel task-clock counter",
					"budget": {},
					"top_tests": [],
					"structural_findings": [{"rule": "require_parallel_tests", "file": "b_test.go", "symbol": "TestB", "severity": "profile", "detail": "serial"}]
				}
			]
		}`, gateWall, i*80, overCPU, max64(0, gateWall-250), i*30)
		if err := os.WriteFile(filepath.Join(runDir, "gate.slowness-profile.json"), []byte(prof), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	createTestStoreDB(t, storePath, storeRuns)

	// Test --runs 2 (should read run-3 and run-2 only)
	code, out := captureStdout(t, func() int {
		return runCLI([]string{"--store", storePath, "--loop-dir", loopDir, "slow", "--runs", "2", "--json"})
	})
	if code != 0 {
		t.Fatalf("aggregate --runs 2 exit %d: %s", code, out)
	}
	var agg2 SlowAggregateReport
	if err := json.Unmarshal([]byte(out), &agg2); err != nil {
		t.Fatalf("unmarshal agg2: %v", err)
	}
	if agg2.RunsScanned != 2 || agg2.RunsRequested != 2 {
		t.Fatalf("expected 2 runs scanned/requested, got %+v", agg2)
	}
	if len(agg2.Phases) != 1 || agg2.Phases[0].P50WallMS != 200 || agg2.Phases[0].P95WallMS != 300 {
		t.Fatalf("unexpected phases for runs=2: %+v", agg2.Phases)
	}

	// Test --runs 0 (unbounded: all 3 runs) + --check go-affected
	code, outFiltered := captureStdout(t, func() int {
		return runCLI([]string{"--store", storePath, "--loop-dir", loopDir, "slow", "--runs", "0", "--check", "go-affected", "--json"})
	})
	if code != 0 {
		t.Fatalf("aggregate --runs 0 --check go-affected exit %d", code)
	}
	var aggFiltered SlowAggregateReport
	if err := json.Unmarshal([]byte(outFiltered), &aggFiltered); err != nil {
		t.Fatalf("unmarshal aggFiltered: %v", err)
	}
	if aggFiltered.RunsScanned != 3 || aggFiltered.CheckFilter != "go-affected" {
		t.Fatalf("unexpected header: %+v", aggFiltered)
	}
	if len(aggFiltered.GateChecks) != 1 || aggFiltered.GateChecks[0].CheckID != "go-affected" {
		t.Fatalf("expected only go-affected, got %+v", aggFiltered.GateChecks)
	}
	ch := aggFiltered.GateChecks[0]
	if ch.Runs != 3 || ch.P50WallMS != 200 || ch.P95WallMS != 300 || ch.P50CPUTimeMS != 160 || ch.P95CPUTimeMS != 240 {
		t.Fatalf("unexpected check percentiles: %+v", ch)
	}
	if ch.CPUBudgetOverruns != 2 || ch.WallTargetOverruns != 1 {
		t.Fatalf("unexpected overrun counts: %+v", ch)
	}
	if len(aggFiltered.TopTests) != 1 || aggFiltered.TopTests[0].Occurrences != 3 {
		t.Fatalf("unexpected top_tests: %+v", aggFiltered.TopTests)
	}
	if aggFiltered.StructuralCounts["forbid_explicit_sleep"] != 3 || aggFiltered.StructuralCounts["require_parallel_tests"] != 0 {
		t.Fatalf("unexpected structural_counts with --check filter: %+v", aggFiltered.StructuralCounts)
	}

	// Ensure DefaultRuns is 100 when --runs is omitted
	code, outDefault := captureStdout(t, func() int {
		return runCLI([]string{"--store", storePath, "--loop-dir", loopDir, "slow", "--json"})
	})
	if code != 0 {
		t.Fatalf("aggregate default --runs exit %d", code)
	}
	var aggDefault SlowAggregateReport
	if err := json.Unmarshal([]byte(outDefault), &aggDefault); err != nil {
		t.Fatal(err)
	}
	if aggDefault.RunsRequested != 100 {
		t.Fatalf("expected default RunsRequested=100, got %d", aggDefault.RunsRequested)
	}
	_ = time.Second
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
