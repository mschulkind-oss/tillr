package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestExecRollsClaudeSubagentSpendIntoTheRunTotals runs an adapter that records one Claude
// subagent transcript under the claude-subagents-v1 marker, and checks the run record: the
// child's tokens and cost join the totals, the parent's own figures stay beside them, and the
// parent call counts the extractor measured ride along.
func TestExecRollsClaudeSubagentSpendIntoTheRunTotals(t *testing.T) {
	dir := scratch(t)
	backends := filepath.Join(dir, "backends")
	adapterDir := filepath.Join(backends, "fixture")
	if err := os.MkdirAll(adapterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(adapterDir, "pause-kind"), []byte("stops-where-it-stands\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(dir, "claude-projects")
	sub := filepath.Join(projects, "-proj", "sess-9", "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	transcript := `{"type":"assistant","timestamp":"2026-11-18T00:00:02Z","message":{"id":"m1","role":"assistant","model":"claude-haiku","usage":{"input_tokens":30,"output_tokens":20,"cost":{"total":0.25}},"content":[{"type":"tool_use","id":"t1","name":"Grep"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(sub, "agent-a1.jsonl"), []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(adapterDir, "run-fixture")
	script := `#!/bin/sh
set -eu
mkdir -p "$TILLR_CHILD_SESSIONS_ROOT"
printf '%s\n%s\n' '` + projects + `' sess-9 > "$TILLR_CHILD_SESSIONS_ROOT/claude-session"
printf 'claude-subagents-v1\n' > "$TILLR_CHILD_SESSIONS_MARKER"
`
	if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	extractor := `#!/bin/sh
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--out" ]; then out=$a; fi
  prev=$a
done
printf '# run report\ntokens: 1000\ncost usd: 2.000000\n---\n' > "$out"
printf '{"models":[],"turns":[],"parent_read_calls":4,"parent_search_bash_calls":7}' > "$out.usage.json"
exit 0
`
	if err := os.WriteFile(filepath.Join(adapterDir, "extract-report"), []byte(extractor), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(dir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	env, err := run.Exec(ctx, s, run.Request{RunID: "run_rollup", Backend: "fixture", Command: []string{adapter}, WorkingDir: ".", TimeoutMS: 60000},
		run.ExecOptions{LaneRoot: filepath.Join(dir, "lanes"), BackendsDir: backends, Now: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	u := rec.Usage
	if u == nil || u.Tokens == nil || *u.Tokens != 1050 || u.CostUSD == nil || *u.CostUSD != 2.25 {
		t.Fatalf("totals must be parent plus child: %+v", u)
	}
	if u.ParentTokens == nil || *u.ParentTokens != 1000 || *u.ParentCostUSD != 2.0 || *u.ChildRuns != 1 || *u.ChildTokens != 50 || *u.ChildCostUSD != 0.25 {
		t.Fatalf("breakdown: %+v", u)
	}
	if u.ParentReadCalls == nil || *u.ParentReadCalls != 4 || u.ParentSearchBashCalls == nil || *u.ParentSearchBashCalls != 7 {
		t.Fatalf("parent calls: %+v", u)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var tokens, childRuns, childTokens int64
		if err := r.QueryRow(`SELECT usage_tokens, child_runs, child_tokens FROM runs WHERE run_id='run_rollup'`).Scan(&tokens, &childRuns, &childTokens); err != nil {
			return err
		}
		if tokens != 1050 || childRuns != 1 || childTokens != 50 {
			t.Fatalf("row: %d %d %d", tokens, childRuns, childTokens)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
