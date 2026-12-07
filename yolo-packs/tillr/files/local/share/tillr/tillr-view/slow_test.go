package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRunSlowEndpoint(t *testing.T) {
	h := newServeHarness(t)

	// 1. 404 for unknown run
	status, body, raw := h.get("/api/v1/runs/not-a-run/slow")
	if status != 404 {
		t.Fatalf("absent run status = %d, want 404 (%s)", status, raw)
	}
	errObj, _ := body["error"].(map[string]any)
	if errObj["code"] != codeRunNotFound {
		t.Fatalf("absent run error code = %v, want %s", errObj["code"], codeRunNotFound)
	}

	// 2. 503 when tillr-trace is unavailable
	status, body, raw = h.get("/api/v1/runs/run-1/slow")
	if status != 503 {
		t.Fatalf("unavailable trace status = %d, want 503 (%s)", status, raw)
	}
	errObj, _ = body["error"].(map[string]any)
	if errObj["code"] != codeTraceUnavailable {
		t.Fatalf("unavailable error code = %v, want %s", errObj["code"], codeTraceUnavailable)
	}

	// 3. 200 delegating to tillr-trace (tillr-trace slow <id> --json) via stubbed executable
	traceBin := filepath.Join(t.TempDir(), "tillr-trace")
	stubScript := `#!/bin/sh
case "$*" in
  *"slow --runs "*)
    printf '%s\n' '{"mode":"aggregate","runs":10,"check_filter":"go-affected","checks":[{"check_id":"go-affected","wall_ms":450}]}'
    ;;
  *"slow run-1 --json"*)
    printf '%s\n' '{"mode":"single","run_id":"run-1","phases":[{"step":"gate","wall_ms":500}],"gate_checks":[{"check_id":"go-affected","wall_ms":450}]}'
    ;;
  *)
    echo "unexpected args: $*" >&2
    exit 2
    ;;
esac
`
	if err := os.WriteFile(traceBin, []byte(stubScript), 0o755); err != nil {
		t.Fatal(err)
	}

	srv := newServer(context.Background(), h.store, h.loopDir, h.laneRoot, traceBin, h.dir, h.vantageBase, h.questionsCmd)
	if srv.problem != nil {
		t.Fatalf("newServer problem: %v", srv.problem)
	}
	ts := httptest.NewServer(srv.routes())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/v1/runs/run-1/slow")
	if err != nil {
		t.Fatalf("GET /api/v1/runs/run-1/slow: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/v1/runs/run-1/slow status = %d, want 200", resp.StatusCode)
	}
	var env map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode slowBody: %v", err)
	}
	slowBody, _ := env["data"].(map[string]any)
	if slowBody["mode"] != "single" || slowBody["run_id"] != "run-1" {
		t.Fatalf("unexpected slow payload: %+v", env)
	}
	phases, ok := slowBody["phases"].([]any)
	if !ok || len(phases) != 1 {
		t.Fatalf("expected 1 phase, got %v", slowBody["phases"])
	}
	checks, ok := slowBody["gate_checks"].([]any)
	if !ok || len(checks) != 1 {
		t.Fatalf("expected 1 gate_check, got %v", slowBody["gate_checks"])
	}

	// 4. Aggregate delegation via traceReader.slowAggregate
	reader := newTraceReader(traceBin, h.store, h.loopDir)
	aggRaw, err := reader.slowAggregate(10, "go-affected")
	if err != nil {
		t.Fatalf("slowAggregate: %v", err)
	}
	var agg map[string]any
	if err := json.Unmarshal(aggRaw, &agg); err != nil {
		t.Fatalf("unmarshal slowAggregate: %v", err)
	}
	if agg["mode"] != "aggregate" || agg["check_filter"] != "go-affected" {
		t.Fatalf("unexpected slowAggregate payload: %s", aggRaw)
	}
}
