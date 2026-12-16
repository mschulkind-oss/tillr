package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// gitLeanStore creates a tillr store with the git-lean charter recorded, then seeds
// the run rows the drain would have written, through the same helper the other tests use.
func gitLeanStore(t *testing.T, path string, rows []storeRunSeed) {
	t.Helper()
	ctx := context.Background()
	content, err := os.ReadFile(filepath.Join(testRepoRoot, "config", "tillr", "charters", "git-lean", "definition.json"))
	if err != nil {
		t.Fatalf("read git-lean definition: %v", err)
	}
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("create store %s: %v", path, err)
	}
	if _, err := definition.Set(ctx, s, content); err != nil {
		_ = s.Close()
		t.Fatalf("record git-lean charter: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	makeStore(t, path, rows)
}

func TestGitLeanCharterStoreInspectsCleanly(t *testing.T) {
	work := t.TempDir()
	root := filepath.Join(work, "trace-root")
	const runID = "run-git-lean-1"
	writeTraceRun(t, root, runID, []map[string]any{
		{"type": "request_start", "timestamp": int64(1794510838000)},
		{"type": "tool_execution_start", "toolCallId": "e1", "toolName": "edit",
			"args": map[string]any{"path": "/w/lane-1/worktree/tools/tillr-trace/main.go"}},
		{"type": "tool_execution_end", "toolCallId": "e1", "toolName": "edit",
			"result":  map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}},
			"isError": false, "durationMs": 3, "timestamp": int64(1794510840000)},
		turnEnd(1, "Edited.\nRESULT: done", 1794510845000),
	}, []map[string]any{
		procFixture("2026-11-12T19:10:02.000Z", []string{"go", "test", "./..."}, "tools/tillr-trace", 0, "sh-00001"),
	})
	store := filepath.Join(work, "state.db")
	gitLeanStore(t, store, []storeRunSeed{{runID: runID, itemID: "574", laneID: "lane-1"}})

	res := runCLIProc(t, "--trace-root", root, "--store", store, "run", runID)
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("run exited %d with stderr %q", res.code, res.stderr)
	}
	var doc struct {
		Run struct {
			RunID     string `json:"run_id"`
			LogState  string `json:"log_state"`
			ProcState string `json:"proc_state"`
		} `json:"run"`
	}
	if err := json.Unmarshal([]byte(res.stdout), &doc); err != nil {
		t.Fatalf("run did not print JSON: %v\n%s", err, res.stdout)
	}
	if doc.Run.RunID != runID || doc.Run.LogState != "ok" || doc.Run.ProcState != "ok" {
		t.Fatalf("run document = %+v, want run %s with ok log and proc", doc.Run, runID)
	}

	audit := runCLIProc(t, "--trace-root", root, "--store", store, "audit", runID)
	if audit.code != 0 || audit.stderr != "" {
		t.Fatalf("audit exited %d with stderr %q", audit.code, audit.stderr)
	}
	if !strings.Contains(audit.stdout, runID) {
		t.Fatalf("audit does not name %s:\n%s", runID, audit.stdout)
	}

	// Negative control: a run the store never recorded yields a null run, not a row.
	absent := runCLIProc(t, "--trace-root", root, "--store", store, "run", "run-git-lean-missing")
	var absentDoc struct {
		Run    *json.RawMessage  `json:"run"`
		Events []json.RawMessage `json:"events"`
	}
	if absent.code != 0 || absent.stderr != "" {
		t.Fatalf("absent run: exit %d, stderr %q", absent.code, absent.stderr)
	}
	if err := json.Unmarshal([]byte(absent.stdout), &absentDoc); err != nil {
		t.Fatalf("absent run did not print JSON: %v\n%s", err, absent.stdout)
	}
	if absentDoc.Run != nil || len(absentDoc.Events) != 0 {
		t.Fatalf("absent run document = %s, want null run and no events", absent.stdout)
	}
}
