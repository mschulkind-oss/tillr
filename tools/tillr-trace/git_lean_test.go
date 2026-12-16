package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// gitLeanStore creates a tillr store with the git-lean charter recorded in its meta table,
// then seeds the run rows the drain would have written. This module does not import
// tillr/definition, so the charter record is written here in the shape that package decodes.
func gitLeanStore(t *testing.T, path string, rows []storeRunSeed) {
	t.Helper()
	def := filepath.Join(testRepoRoot, "config", "tillr", "charters", "git-lean", "definition.json")
	content, err := os.ReadFile(def)
	if err != nil {
		t.Fatalf("read git-lean charter: %v", err)
	}
	var head struct {
		Name    string `json:"definition"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(content, &head); err != nil {
		t.Fatalf("decode git-lean charter: %v", err)
	}
	raw, err := json.Marshal(struct {
		Name    string `json:"definition"`
		Version int    `json:"version"`
		Content string `json:"content"`
		SHA256  string `json:"sha256"`
		Default bool   `json:"default"`
	}{head.Name, head.Version, string(content), fmt.Sprintf("%x", sha256.Sum256(content)), false})
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatalf("create git-lean store: %v", err)
	}
	if err := s.WriteMeta("store.definition", string(raw)); err != nil {
		s.Close()
		t.Fatalf("record git-lean charter: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close git-lean store: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open sqlite %s: %v", path, err)
	}
	defer db.Close()
	execProviderSeeds(t, db)
	insertRunSeeds(t, db, rows)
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
