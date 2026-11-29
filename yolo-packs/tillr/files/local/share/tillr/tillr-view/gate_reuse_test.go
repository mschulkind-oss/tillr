package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// The gate payload reports the registry's reused and executed counts read on demand from the
// run's gate.spans.json.
func TestGatePayloadReportsReuseCounts(t *testing.T) {
	h := newServeHarness(t)
	seedGateSpans(t, h.store, 1_700_000_000_000_000_000, 1_700_000_000_000_178_000)
	dir := filepath.Join(h.loopDir, "run-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	spans := `{"reused_checks":["go-tool/land","go-tool/run"],"summary":{"checks":5,"executed":3,"skipped":0,"outcome":"pass"}}`
	if err := os.WriteFile(filepath.Join(dir, "gate.spans.json"), []byte(spans), 0o644); err != nil {
		t.Fatal(err)
	}
	status, body, raw := h.get("/api/v1/runs/run-1/gate")
	if status != http.StatusOK {
		t.Fatalf("gate route answered %d: %s", status, raw)
	}
	data := body["data"].(map[string]any)
	if data["reused"] != float64(2) || data["executed"] != float64(3) {
		t.Fatalf("reused/executed = %v/%v, want 2/3: %s", data["reused"], data["executed"], raw)
	}
}

func TestGateReuseCountsWithoutSpansFile(t *testing.T) {
	reused, executed := gateReuseCounts(t.TempDir(), 4)
	if reused != 0 || executed != 4 {
		t.Fatalf("reused/executed = %d/%d, want 0/4", reused, executed)
	}
}
