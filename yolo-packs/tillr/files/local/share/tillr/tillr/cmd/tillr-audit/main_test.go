package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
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

func TestTillrAuditDeepDiveCLI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	loopsDir := filepath.Join(tmp, "loops")
	repoRoot := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(loopsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoRoot, "docs", "reference"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoRoot, "pkg", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed items table in store so findings-tracked and --auto-file can interact with items.
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			task TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			finding TEXT NOT NULL DEFAULT '',
			intake_source TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0
		)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	if err := os.WriteFile(filepath.Join(repoRoot, "docs", "reference", "demo.md"), []byte("# demo\nUses DemoFunc.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoRoot, "pkg", "demo", "demo.go"), []byte("package demo\nfunc DemoFunc() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ddCfg := `{
		"version": 1,
		"id": "deep-dive-audit",
		"kind": "meta-loop",
		"charters": ["*"],
		"trigger": {"type": "manual"},
		"prose": {"instructions": "audit demo"},
		"mechanical": {
			"preconditions": [
				{"id": "store-readable", "check": "store.accessible"},
				{"id": "scope-declared", "check": "deep_dive.scope_declared"}
			],
			"evidence_required": [
				{"kind": "audit_scope", "fields": ["packages", "reference_docs", "sm_specs"]},
				{"kind": "statemap_results", "fields": ["status", "specs_checked", "results"]},
				{"kind": "reference_audit", "fields": ["docs_checked", "anchors_checked", "findings"]}
			],
			"postconditions": [
				{"id": "scope-recorded", "predicate": "evidence.audit_scope.present"},
				{"id": "statemap-verified", "predicate": "deep_dive.statemap_recorded"},
				{"id": "findings-tracked", "predicate": "deep_dive.findings_tracked"}
			],
			"on_violation": "refuse-close"
		},
		"deep_dive_audit": {
			"packages": ["pkg/demo"],
			"reference_docs": ["docs/reference/demo.md"],
			"sm_specs": [],
			"code_anchors": [
				{"id": "demo-anchor", "doc": "docs/reference/demo.md", "file": "pkg/demo/demo.go", "symbols": ["DemoFunc"]}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(loopsDir, "deep-dive-audit.json"), []byte(ddCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Clean pass -> exit 0, cycle closed, statemap N/A.
	var out, errBuf bytes.Buffer
	code := run(ctx, []string{"deep-dive", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot, "--by", "tester", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("clean deep-dive exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var cleanRes loops.DeepDiveRunResult
	if err := json.Unmarshal(out.Bytes(), &cleanRes); err != nil {
		t.Fatalf("decoding clean deep-dive JSON: %v", err)
	}
	if !cleanRes.Verify.OK || cleanRes.Cycle.State != loops.CycleStateClosed || cleanRes.Statemap.Status != "na" {
		t.Fatalf("unexpected clean result: %+v", cleanRes)
	}

	// 2. Introduce code anchor drift -> without --auto-file, must exit 1 with findings-tracked refusal.
	if err := os.WriteFile(filepath.Join(repoRoot, "pkg", "demo", "demo.go"), []byte("package demo\nfunc RenamedFunc() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"deep-dive", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot, "--by", "tester", "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("drifted deep-dive without --auto-file exit=%d, want 1 (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	var refusedRes loops.DeepDiveRunResult
	if err := json.Unmarshal(out.Bytes(), &refusedRes); err != nil {
		t.Fatalf("decoding refused deep-dive JSON: %v (stdout=%s)", err, out.String())
	}
	if refusedRes.Verify.OK || len(refusedRes.Verify.Failures) == 0 || refusedRes.Verify.Failures[0].ID != "findings-tracked" {
		t.Fatalf("expected findings-tracked refusal, got %+v", refusedRes.Verify)
	}

	// 3. Re-run with --auto-file -> files item and closes cleanly (exit 0).
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"deep-dive", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot, "--by", "tester", "--auto-file", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("drifted deep-dive with --auto-file exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var filedRes loops.DeepDiveRunResult
	if err := json.Unmarshal(out.Bytes(), &filedRes); err != nil {
		t.Fatalf("decoding filed deep-dive JSON: %v", err)
	}
	if !filedRes.Verify.OK || filedRes.Cycle.State != loops.CycleStateClosed {
		t.Fatalf("expected closed cycle after --auto-file, got %+v", filedRes.Verify)
	}
	if len(filedRes.ReferenceAudit.Findings) != 1 || filedRes.ReferenceAudit.Findings[0].ItemID == "" {
		t.Fatalf("expected 1 tracked finding with item_id, got %+v", filedRes.ReferenceAudit.Findings)
	}
}

func TestTillrAuditStatemapDriftCLI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	loopsDir := filepath.Join(tmp, "loops")
	repoRoot := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(loopsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	specDir := filepath.Join(repoRoot, "pkg", "fsm")
	docDir := filepath.Join(repoRoot, "docs", "reference")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(docDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(specDir, "fsm.sm"), []byte("machine fsm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docDir, "fsm-transitions.md"), []byte("# fsm\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			task TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			finding TEXT NOT NULL DEFAULT '',
			intake_source TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0
		)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	smCfg := `{
		"version": 1,
		"id": "statemap-drift-audit",
		"kind": "meta-loop",
		"charters": ["*"],
		"trigger": {"type": "schedule", "interval": "24h", "every_landings": 50},
		"prose": {"instructions": "check statemap drift"},
		"mechanical": {
			"preconditions": [
				{"id": "store-readable", "check": "store.accessible"},
				{"id": "scope-declared", "check": "deep_dive.scope_declared"}
			],
			"evidence_required": [
				{"kind": "audit_scope", "fields": ["packages", "reference_docs", "sm_specs"]},
				{"kind": "statemap_results", "fields": ["status", "specs_checked", "results"]},
				{"kind": "switch_audit_results", "fields": ["status", "packages_scanned", "files_scanned", "switches_flagged", "findings"]},
				{"kind": "reference_audit", "fields": ["docs_checked", "anchors_checked", "findings"]}
			],
			"postconditions": [
				{"id": "scope-recorded", "predicate": "evidence.audit_scope.present"},
				{"id": "statemap-verified", "predicate": "deep_dive.statemap_recorded"},
				{"id": "switch-audit-verified", "predicate": "deep_dive.switch_audit_recorded"},
				{"id": "findings-tracked", "predicate": "deep_dive.findings_tracked"},
				{"id": "switch-findings-tracked", "predicate": "deep_dive.switch_findings_tracked"}
			],
			"on_violation": "refuse-close"
		},
		"deep_dive_audit": {
			"packages": ["pkg/fsm"],
			"reference_docs": ["docs/reference/fsm-transitions.md"],
			"sm_specs": [
				{
					"spec": "pkg/fsm/fsm.sm",
					"package": "fsm",
					"go_out": "pkg/fsm/zz_generated_transitions.go",
					"md_out": "docs/reference/fsm-transitions.md"
				}
			],
			"switch_audit": {
				"packages": ["pkg/fsm"]
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(loopsDir, "statemap-drift-audit.json"), []byte(smCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	// Fake statemap script that exits 0 for check/export/gen unless driftFlag exists.
	driftFlag := filepath.Join(tmp, "drift.flag")
	fakeBin := filepath.Join(tmp, "fake-statemap.sh")
	script := "#!/bin/sh\nif [ -f \"" + driftFlag + "\" ] && [ \"$1\" = \"export\" ]; then\n  echo \"md drift\" >&2\n  exit 1\nfi\necho '{\"ok\":true}'\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Clean statemap-drift run -> exit 0.
	var out, errBuf bytes.Buffer
	code := run(ctx, []string{"statemap-drift", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot, "--statemap-bin", fakeBin, "--by", "tester", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("clean statemap-drift exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var cleanRes loops.DeepDiveRunResult
	if err := json.Unmarshal(out.Bytes(), &cleanRes); err != nil {
		t.Fatalf("decoding clean statemap-drift JSON: %v", err)
	}
	if !cleanRes.Verify.OK || cleanRes.Cycle.State != loops.CycleStateClosed || cleanRes.Statemap.Status != "ok" {
		t.Fatalf("unexpected clean statemap-drift result: %+v", cleanRes)
	}

	// 2. Drifted run without --auto-file -> exit 1 with findings-tracked refusal.
	if err := os.WriteFile(driftFlag, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"statemap-drift", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot, "--statemap-bin", fakeBin, "--by", "tester", "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("drifted statemap-drift without --auto-file exit=%d, want 1", code)
	}
	var refusedRes loops.DeepDiveRunResult
	if err := json.Unmarshal(out.Bytes(), &refusedRes); err != nil {
		t.Fatalf("decoding refused statemap-drift JSON: %v", err)
	}
	if refusedRes.Verify.OK || len(refusedRes.Verify.Failures) == 0 || refusedRes.Verify.Failures[0].ID != "findings-tracked" {
		t.Fatalf("expected findings-tracked refusal, got %+v", refusedRes.Verify)
	}

	// 3. Drifted run with --auto-file -> files item and closes cleanly (exit 0).
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"statemap-drift", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot, "--statemap-bin", fakeBin, "--by", "tester", "--auto-file", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("drifted statemap-drift with --auto-file exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var filedRes loops.DeepDiveRunResult
	if err := json.Unmarshal(out.Bytes(), &filedRes); err != nil {
		t.Fatalf("decoding filed statemap-drift JSON: %v", err)
	}
	if !filedRes.Verify.OK || filedRes.Cycle.State != loops.CycleStateClosed || filedRes.ReferenceAudit.Findings[0].ItemID == "" {
		t.Fatalf("unexpected filed statemap-drift result: %+v", filedRes)
	}

	// 4. Hand-rolled Go routing switch without --auto-file -> exit 1 with switch-findings-tracked refusal.
	_ = os.Remove(driftFlag)
	routerGo := filepath.Join(repoRoot, "pkg", "fsm", "router.go")
	if err := os.WriteFile(routerGo, []byte("package fsm\nfunc routeOutcome(outcome string) error {\n\tswitch outcome {\n\tcase \"ok\":\n\t\treturn doLand()\n\tcase \"fail\":\n\t\treturn doHold()\n\t}\n\treturn nil\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"statemap-drift", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot, "--statemap-bin", fakeBin, "--by", "tester", "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("switch-audit without --auto-file exit=%d, want 1", code)
	}
	var switchRefused loops.DeepDiveRunResult
	if err := json.Unmarshal(out.Bytes(), &switchRefused); err != nil {
		t.Fatalf("decoding switch-refused JSON: %v", err)
	}
	if switchRefused.Verify.OK || len(switchRefused.Verify.Failures) == 0 || switchRefused.Verify.Failures[0].ID != "switch-findings-tracked" {
		t.Fatalf("expected switch-findings-tracked refusal, got %+v", switchRefused.Verify)
	}

	// 5. Hand-rolled Go routing switch with --auto-file -> files item and closes cleanly (exit 0).
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"statemap-drift", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot, "--statemap-bin", fakeBin, "--by", "tester", "--auto-file", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("switch-audit with --auto-file exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var switchFiled loops.DeepDiveRunResult
	if err := json.Unmarshal(out.Bytes(), &switchFiled); err != nil {
		t.Fatalf("decoding switch-filed JSON: %v", err)
	}
	if !switchFiled.Verify.OK || switchFiled.Cycle.State != loops.CycleStateClosed || switchFiled.SwitchAudit.SwitchesFlagged != 1 || switchFiled.SwitchAudit.Findings[0].ItemID == "" {
		t.Fatalf("unexpected switch-filed result: %+v", switchFiled)
	}
}

func TestTillrAuditCLISlowCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	loopsDir := filepath.Join("..", "..", "..", "..", "config", "tillr", "loops")

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			task TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			finding TEXT NOT NULL DEFAULT '',
			intake_source TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0
		)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		vid := "v-cli-" + string(rune('a'+i))
		payload, _ := json.Marshal(map[string]any{
			"verdict_id": vid,
			"result":     "pass",
			"checks": []map[string]any{
				{"check_id": "documents", "duration_ms": 2600 + i*200, "execution": "ran"},
			},
		})
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`,
				now.Add(-time.Duration(i+1)*time.Minute).UnixMilli(), "gate.verdict", "gate_verdict", vid, string(payload),
			)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()

	// 1. Without --auto-file -> refuses close on regressions-tracked (exit 1).
	var out, errBuf bytes.Buffer
	code := run(ctx, []string{"slow-check", "--store", storePath, "--loops-dir", loopsDir, "--by", "tester", "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("slow-check without --auto-file exit=%d, want 1 (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	var refused loops.SlowCheckRunResult
	if err := json.Unmarshal(out.Bytes(), &refused); err != nil {
		t.Fatalf("decoding refused slow-check JSON: %v (stdout=%s)", err, out.String())
	}
	if refused.Verify.OK || len(refused.Verify.Failures) == 0 || refused.Verify.Failures[0].ID != "regressions-tracked" {
		t.Fatalf("expected regressions-tracked refusal, got %+v", refused.Verify)
	}

	// 2. With --auto-file -> files item and closes cleanly (exit 0).
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{"slow-check", "--store", storePath, "--loops-dir", loopsDir, "--by", "tester", "--auto-file", "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("slow-check with --auto-file exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var filed loops.SlowCheckRunResult
	if err := json.Unmarshal(out.Bytes(), &filed); err != nil {
		t.Fatalf("decoding filed slow-check JSON: %v", err)
	}
	if !filed.Verify.OK || filed.Cycle.State != loops.CycleStateClosed {
		t.Fatalf("expected closed cycle, got %+v", filed.Verify)
	}
	if len(filed.Report.Regressions) != 1 || filed.Report.Regressions[0].ItemID == "" {
		t.Fatalf("expected 1 tracked regression with item_id, got %+v", filed.Report.Regressions)
	}
}

func TestCLIDocDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()
	storePath := filepath.Join(tmp, "state.db")
	loopsDir := filepath.Join(tmp, "loops")
	repoRoot := filepath.Join(tmp, "repo")
	binDir := filepath.Join(tmp, "bin")
	for _, dir := range []string{loopsDir, filepath.Join(repoRoot, "docs"), binDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repoRoot, "README.md"), []byte("# README\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rawCfg, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "config", "tillr", "loops", "doc-drift-audit.json"))
	if err != nil {
		t.Fatalf("reading doc-drift-audit.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(loopsDir, "doc-drift-audit.json"), rawCfg, 0o644); err != nil {
		t.Fatal(err)
	}

	vantageScript := filepath.Join(binDir, "vantage-check")
	if err := os.WriteFile(vantageScript, []byte("#!/bin/sh\nprintf '{\"tool\":\"vantage-check\",\"version\":\"0.12.0\",\"findings\":[{\"file\":\"docs/a.md\",\"line\":3,\"severity\":\"error\",\"rule\":\"broken-link\",\"message\":\"missing target\"}],\"failures\":[]}\\n'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoGateScript := filepath.Join(binDir, "repo-gate")
	if err := os.WriteFile(repoGateScript, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			task TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			finding TEXT NOT NULL DEFAULT '',
			intake_source TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0
		)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	// 1. Without --auto-file -> refuses close on findings-tracked (exit 1).
	var out, errBuf bytes.Buffer
	code := run(ctx, []string{
		"doc-drift", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot,
		"--vantage-bin", vantageScript, "--repo-gate", repoGateScript, "--citation-base", "HEAD", "--by", "tester", "--json",
	}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("doc-drift without --auto-file exit=%d, want 1 (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	var refused loops.DocDriftRunResult
	if err := json.Unmarshal(out.Bytes(), &refused); err != nil {
		t.Fatalf("decoding refused doc-drift JSON: %v (stdout=%s stderr=%s)", err, out.String(), errBuf.String())
	}
	if refused.Verify.OK || len(refused.Verify.Failures) == 0 || refused.Verify.Failures[0].ID != "findings-tracked" {
		t.Fatalf("expected findings-tracked refusal, got %+v", refused.Verify)
	}

	// 2. With --auto-file -> files item and closes cleanly (exit 0).
	out.Reset()
	errBuf.Reset()
	code = run(ctx, []string{
		"doc-drift", "--store", storePath, "--loops-dir", loopsDir, "--repo-root", repoRoot,
		"--vantage-bin", vantageScript, "--repo-gate", repoGateScript, "--citation-base", "HEAD", "--by", "tester", "--auto-file", "--json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("doc-drift with --auto-file exit=%d stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	var filed loops.DocDriftRunResult
	if err := json.Unmarshal(out.Bytes(), &filed); err != nil {
		t.Fatalf("decoding filed doc-drift JSON: %v", err)
	}
	if !filed.Verify.OK || filed.Cycle.State != loops.CycleStateClosed {
		t.Fatalf("expected closed cycle, got %+v", filed.Verify)
	}
	if len(filed.Report.Findings) != 1 || filed.Report.Findings[0].ItemID == "" {
		t.Fatalf("expected 1 tracked finding with item_id, got %+v", filed.Report.Findings)
	}
}
