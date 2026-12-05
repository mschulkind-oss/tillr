package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/loops"
)

func TestTillrAuditCLILifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	loopsDir := filepath.Join(tmp, "loops")
	if err := os.MkdirAll(loopsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	loopCfg := `{
		"version": 1,
		"id": "cli-test-loop",
		"kind": "meta-loop",
		"charters": ["*"],
		"trigger": {"type": "manual"},
		"prose": {"instructions": "verify cli"},
		"mechanical": {
			"preconditions": [{"id": "store-ok", "check": "store.accessible"}],
			"evidence_required": [{"kind": "subagent_run", "fields": ["run_id", "distinct_from_coordinator"]}],
			"postconditions": [{"id": "fresh-subagent", "predicate": "evidence.subagent_run.distinct_from_coordinator == true"}],
			"on_violation": "refuse-close"
		}
	}`
	if err := os.WriteFile(filepath.Join(loopsDir, "cli-test-loop.json"), []byte(loopCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. start
	var out, errBuf bytes.Buffer
	code := run(ctx, []string{"start", "--store", storePath, "--loop", "cli-test-loop", "--loops-dir", loopsDir, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("start exit=%d stderr=%s", code, errBuf.String())
	}
	var started loops.Cycle
	if err := json.Unmarshal(out.Bytes(), &started); err != nil {
		t.Fatalf("decoding start JSON: %v", err)
	}

	// 2. close without evidence -> must exit 1 with structured JSON failures
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"close", "--store", storePath, "--cycle", started.CycleID, "--by", "tester", "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("close without evidence exit=%d, want 1", code)
	}
	var refused loops.VerifyResult
	if err := json.Unmarshal(out.Bytes(), &refused); err != nil {
		t.Fatalf("decoding refusal JSON: %v (stdout=%s)", err, out.String())
	}
	if refused.OK || len(refused.Failures) == 0 {
		t.Fatalf("expected structured refusal failures, got %+v", refused)
	}

	// 3. record evidence
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"record", "--store", storePath, "--cycle", started.CycleID, "--kind", "subagent_run", "--payload", `{"run_id":"r1","distinct_from_coordinator":true}`, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("record exit=%d stderr=%s", code, errBuf.String())
	}

	// 4. verify -> exit 0
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"verify", "--store", storePath, "--cycle", started.CycleID, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("verify exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	// 5. close -> exit 0
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"close", "--store", storePath, "--cycle", started.CycleID, "--by", "tester", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("close exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	// 6. list -> exit 0 with 1 closed cycle
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"list", "--store", storePath, "--loop", "cli-test-loop", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("list exit=%d stderr=%s", code, errBuf.String())
	}
	var listed []loops.Cycle
	if err := json.Unmarshal(out.Bytes(), &listed); err != nil {
		t.Fatalf("decoding list JSON: %v", err)
	}
	if len(listed) != 1 || listed[0].State != loops.CycleStateClosed {
		t.Fatalf("unexpected list result: %+v", listed)
	}
}
