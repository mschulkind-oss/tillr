package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

type hookBlockPayload struct {
	Decision string                    `json:"decision"`
	Hook     string                    `json:"hook"`
	CycleID  string                    `json:"cycle_id"`
	LoopID   string                    `json:"loop_id"`
	Reason   string                    `json:"reason"`
	Failures []loops.CheckpointFailure `json:"failures"`
	Block    bool                      `json:"block"`
}

func buildAuditBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tillr-audit")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build tillr-audit: %v\n%s", err, string(out))
	}
	return bin
}

func repoRootFromCmd(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatalf("abs repo root: %v", err)
	}
	return root
}

func mustRunAudit(t *testing.T, bin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("tillr-audit %v failed: %v\nstdout: %s\nstderr: %s", args, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func TestClaudeCodeHookAdapter(t *testing.T) {
	t.Parallel()
	auditBin := buildAuditBinary(t)
	repoRoot := repoRootFromCmd(t)
	hooksDir := filepath.Join(repoRoot, "tools", "tillr", "loops", "hooks")
	hookScript := filepath.Join(hooksDir, "claude-tillr-audit-hook.sh")
	loopsDir := filepath.Join(repoRoot, "config", "tillr", "loops")
	storePath := filepath.Join(t.TempDir(), "state.db")

	// 1. No active TILLR_AUDIT_CYCLE -> exit 0 (no-op).
	cmd := exec.Command(hookScript)
	cmd.Env = append(os.Environ(), "TILLR_AUDIT_CYCLE=", "TILLR_AUDIT_STORE="+storePath, "TILLR_AUDIT_BIN="+auditBin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("claude hook with no active cycle failed: %v\n%s", err, string(out))
	}

	// 2. Seed a green trunk proof and start a periodic-checkin cycle with unmet checkpoints -> hook must exit 2 with structured block JSON.
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES (1,1,'drain.heavy-progress','trunk','main','{"phase":"ended","outcome":"green","tip_sha":"tip-green"}')`)
		return err
	}); err != nil {
		t.Fatalf("seeding green proof: %v", err)
	}
	_ = s.Close()

	startedRaw := mustRunAudit(t, auditBin, "start", "--store", storePath, "--loop", "periodic-checkin", "--loops-dir", loopsDir, "--json")
	var cycle loops.Cycle
	if err := json.Unmarshal([]byte(startedRaw), &cycle); err != nil {
		t.Fatalf("decoding started cycle: %v", err)
	}

	cmd = exec.Command(hookScript)
	cmd.Env = append(os.Environ(),
		"TILLR_AUDIT_CYCLE="+cycle.CycleID,
		"TILLR_AUDIT_STORE="+storePath,
		"TILLR_AUDIT_BIN="+auditBin,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err == nil {
		t.Fatalf("expected claude hook to refuse unmet periodic-checkin cycle, got exit 0")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("expected exit code 2, got %v (stderr=%s)", err, stderr.String())
	}
	var blocked hookBlockPayload
	if err := json.Unmarshal(stdout.Bytes(), &blocked); err != nil {
		t.Fatalf("decoding claude hook refusal JSON: %v\nstdout=%s", err, stdout.String())
	}
	if blocked.Decision != "block" || blocked.CycleID != cycle.CycleID || blocked.LoopID != "periodic-checkin" || len(blocked.Failures) < 4 {
		t.Fatalf("unexpected claude hook block payload: %+v", blocked)
	}

	// 3. Record all required evidence -> hook must exit 0.
	mustRunAudit(t, auditBin, "record", "--store", storePath, "--cycle", cycle.CycleID, "--kind", "subagent_run",
		"--payload", `{"run_id":"r1","session_id":"s-fresh","distinct_from_coordinator":true}`)
	mustRunAudit(t, auditBin, "record", "--store", storePath, "--cycle", cycle.CycleID, "--kind", "stratified_cpu_metrics",
		"--payload", `{"code_p50_ms":10000,"code_p90_ms":20000,"doc_p50_ms":1500,"over_budget_rate":0.02,"goodput":0.95}`)
	mustRunAudit(t, auditBin, "record", "--store", storePath, "--cycle", cycle.CycleID, "--kind", "priority_cork_audit",
		"--payload", `{"snapshot":{"watermark":1,"watch_watermark":0,"proof_state":"green","proof_tip":"tip-green","top_held_ids":[],"ordinary":{"target":-1,"running":0,"ready":0,"held":0,"blocked":0,"top_ready_id":""},"express":{"target":-1,"running":0,"ready":0,"held":0,"blocked":0,"top_ready_id":""},"unsettled_alerts":[]},"verdict":"healthy","findings":{},"action":{"kind":"audit","subject":"drain-health","name":"audited proof and idle queue"}}`)
	mustRunAudit(t, auditBin, "record", "--store", storePath, "--cycle", cycle.CycleID, "--kind", "timer_rearmed",
		"--payload", `{"timer_name":"attended-drain-checkin-30m","next_due_at":"2099-01-01T00:00:00Z"}`)

	cmd = exec.Command(hookScript)
	cmd.Env = append(os.Environ(),
		"TILLR_AUDIT_CYCLE="+cycle.CycleID,
		"TILLR_AUDIT_STORE="+storePath,
		"TILLR_AUDIT_BIN="+auditBin,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("claude hook after satisfying checkpoints failed: %v\n%s", err, string(out))
	}

	// 4. Verify claude-settings.json is valid JSON referencing the hook script.
	settingsRaw, err := os.ReadFile(filepath.Join(hooksDir, "claude-settings.json"))
	if err != nil {
		t.Fatalf("reading claude-settings.json: %v", err)
	}
	var settings map[string]any
	if err := json.Unmarshal(settingsRaw, &settings); err != nil {
		t.Fatalf("claude-settings.json invalid JSON: %v", err)
	}
	if !strings.Contains(string(settingsRaw), "claude-tillr-audit-hook.sh") {
		t.Fatalf("claude-settings.json does not reference claude-tillr-audit-hook.sh")
	}
}

func TestPiHookAdapterCLIAndExtension(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed; skipping Pi adapter integration test")
	}

	auditBin := buildAuditBinary(t)
	repoRoot := repoRootFromCmd(t)
	piHook := filepath.Join(repoRoot, "tools", "tillr", "loops", "hooks", "pi-tillr-audit.mjs")
	loopsDir := filepath.Join(repoRoot, "config", "tillr", "loops")
	storePath := filepath.Join(t.TempDir(), "state.db")

	// 1. CLI --check with no active cycle -> exit 0.
	cmd := exec.Command("node", piHook, "--check")
	cmd.Env = append(os.Environ(), "TILLR_AUDIT_CYCLE=", "TILLR_AUDIT_STORE="+storePath, "TILLR_AUDIT_BIN="+auditBin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pi hook with no active cycle failed: %v\n%s", err, string(out))
	}

	// 2. Start watch-alert-response cycle -> CLI --check must exit 2 and Pi agent_end hook must return block=true.
	startedRaw := mustRunAudit(t, auditBin, "start", "--store", storePath, "--loop", "watch-alert-response",
		"--loops-dir", loopsDir, "--trigger-payload", `{"alert_ids":["a-1"],"rule_ids":["r-1"],"seen_through_seq":77}`, "--json")
	var cycle loops.Cycle
	if err := json.Unmarshal([]byte(startedRaw), &cycle); err != nil {
		t.Fatalf("decoding started cycle: %v", err)
	}

	cmd = exec.Command("node", piHook, "--check", "--store", storePath, "--cycle", cycle.CycleID, "--bin", auditBin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		t.Fatalf("expected pi hook CLI to refuse unmet watch-alert-response cycle, got exit 0")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("expected exit code 2, got %v (stderr=%s)", err, stderr.String())
	}
	var blocked hookBlockPayload
	if err := json.Unmarshal(stdout.Bytes(), &blocked); err != nil {
		t.Fatalf("decoding pi hook CLI JSON: %v\nstdout=%s", err, stdout.String())
	}
	if !blocked.Block || blocked.Decision != "block" || blocked.LoopID != "watch-alert-response" || len(blocked.Failures) < 3 {
		t.Fatalf("unexpected pi hook block payload: %+v", blocked)
	}

	// Verify Pi extension `agent_end` hook API directly via node import.
	extTestJS := `
import { createPiTillrAuditExtension } from ` + strconv.Quote(piHook) + `;
let handler = null;
const fakePi = { on(ev, fn) { if (ev === "agent_end") handler = fn; } };
const ext = createPiTillrAuditExtension({
  cycleId: process.env.TEST_CYCLE_ID,
  storePath: process.env.TEST_STORE_PATH,
  auditBin: process.env.TEST_AUDIT_BIN,
});
ext(fakePi);
if (!handler) { process.exit(3); }
const res = handler({}, { cwd: process.cwd() });
process.stdout.write(JSON.stringify(res));
`
	runExt := func() hookBlockPayload {
		t.Helper()
		c := exec.Command("node", "--input-type=module", "-e", extTestJS)
		c.Env = append(os.Environ(),
			"TEST_CYCLE_ID="+cycle.CycleID,
			"TEST_STORE_PATH="+storePath,
			"TEST_AUDIT_BIN="+auditBin,
		)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("pi extension test failed: %v\n%s", err, string(out))
		}
		var res hookBlockPayload
		if err := json.Unmarshal(out, &res); err != nil {
			t.Fatalf("decoding extension result: %v\nout=%s", err, string(out))
		}
		return res
	}

	extBlocked := runExt()
	if !extBlocked.Block || extBlocked.Decision != "block" || len(extBlocked.Failures) < 3 {
		t.Fatalf("expected Pi agent_end extension to block unmet cycle, got %+v", extBlocked)
	}

	// 3. Satisfy all watch-alert-response checkpoints -> both CLI --check and Pi agent_end must allow.
	mustRunAudit(t, auditBin, "record", "--store", storePath, "--cycle", cycle.CycleID, "--kind", "alert_dispositions",
		"--payload", `{"dispositions":{"a-1":"settled"}}`)
	mustRunAudit(t, auditBin, "record", "--store", storePath, "--cycle", cycle.CycleID, "--kind", "rule_audit",
		"--payload", `{"verdicts":{"r-1":"clean"}}`)
	mustRunAudit(t, auditBin, "record", "--store", storePath, "--cycle", cycle.CycleID, "--kind", "watch_cursor",
		"--payload", `{"seen_through_seq":80,"rearmed":true}`)

	cmd = exec.Command("node", piHook, "--check", "--store", storePath, "--cycle", cycle.CycleID, "--bin", auditBin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pi hook CLI after satisfying checkpoints failed: %v\n%s", err, string(out))
	}

	extAllowed := runExt()
	if extAllowed.Block {
		t.Fatalf("expected Pi agent_end extension to allow satisfied cycle, got %+v", extAllowed)
	}
}
