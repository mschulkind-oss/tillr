package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/tmpspill"
)

// A passing offer check is recorded in offer-checks.jsonl with its tree and per-check results (D-RVE1),
// and its logs are removed. The call still returns nil, so the commit is not refused.
func TestOfferCheckPassIsRecordedInOfferChecksJSONL(t *testing.T) {
	// Pin free space to the production floor so the host's /tmp pressure cannot refuse the pass.
	prevFree := tmpspill.FreeSpaceFn
	tmpspill.FreeSpaceFn = func(string) (uint64, error) { return tmpspill.MinFreeBytes(), nil }
	t.Cleanup(func() { tmpspill.FreeSpaceFn = prevFree })
	f := newLandingFixture(t)
	checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rawDecl, _ := json.Marshal(map[string]any{
		"id": "lint", "label": "lint", "scope": "tree", "tier": "fast", "budget_ms": 5000,
		"command": []string{"sh", "-c", "true"},
	})
	if err := os.WriteFile(filepath.Join(checksDir, "lint.json"), rawDecl, 0o644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "tools/gate/checks/lint.json")
	f.sh("git", "commit", "-qm", "add lint check")
	var err error
	f.base, err = HeadOf(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, "ok.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "ok.txt")
	f.sh("git", "commit", "-qm", "c1")
	head, err := HeadOf(f.repo)
	if err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(t.TempDir(), "check.log")
	if err := os.WriteFile(logPath, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envelope := `{"record_version":1,"kind":"gate.verdict","id":"v1","producer":{"system":"tillr","utility":"tillr-gate","version":"test"},` +
		`"created_at":"2026-12-17T00:00:00Z","payload":{"tree_sha":"treeabc","result":"pass","checks":[{"check_id":"lint","result":"pass",` +
		`"duration_ms":7,"log_ref":` + "\"" + logPath + "\"" + `}]}}`
	stub := filepath.Join(t.TempDir(), "tillr-gate")
	script := "#!/bin/sh\nprintf '%s\\n' " + shQuote(envelope) + "\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_GATE_BIN", stub)

	durable := t.TempDir()
	if err := RunOfferChecks(OfferCheckRequest{
		CWD: f.repo, DurableDir: durable, BaseSHA: f.base, HeadSHA: head, CallID: "call-pass",
	}); err != nil {
		t.Fatalf("passing offer check returned %v, want nil", err)
	}

	raw, err := os.ReadFile(filepath.Join(durable, "offer-checks.jsonl"))
	if err != nil {
		t.Fatalf("pass left no offer-checks.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("offer-checks.jsonl has %d lines, want 1:\n%s", len(lines), raw)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("decoding record: %v", err)
	}
	if rec["result"] != "pass" || rec["head_sha"] != head || rec["base_sha"] != f.base || rec["call_id"] != "call-pass" {
		t.Fatalf("record = %v, want pass for head %s", rec, head)
	}
	if rec["tree_sha"] != "treeabc" {
		t.Fatalf("tree_sha = %v, want the verdict tree treeabc", rec["tree_sha"])
	}
	checks, _ := rec["checks"].([]any)
	if len(checks) != 1 {
		t.Fatalf("checks = %v, want one entry", rec["checks"])
	}
	entry, _ := checks[0].(map[string]any)
	if entry["id"] != "lint" || entry["result"] != "pass" {
		t.Fatalf("check entry = %v, want lint pass", entry)
	}
	if _, has := entry["log_path"]; has {
		t.Fatalf("passing check kept a log_path: %v", entry)
	}
	if entries, _ := os.ReadDir(filepath.Join(durable, "offer-checks")); len(entries) != 0 {
		t.Fatalf("pass left its logs behind: %v", entries)
	}
}
