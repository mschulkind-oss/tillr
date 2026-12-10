package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func gatePolicyTestRepo(t *testing.T) (repo, storePath, loopDir string) {
	t.Helper()
	repo = t.TempDir()
	tillrDir := filepath.Join(repo, ".tillr")
	loopDir = filepath.Join(tillrDir, "loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath = filepath.Join(tillrDir, "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return repo, storePath, loopDir
}

func TestStatuslineGatePolicyHumanAndJSON(t *testing.T) {
	repo, storePath, loopDir := gatePolicyTestRepo(t)
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)

	policyDir := filepath.Join(repo, "config", "tillr")
	if err := os.MkdirAll(policyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	policyJSON := `{
  "landing_strategy": "after-merge",
  "auto_revert": true,
  "budget_ms": 10000,
  "lane_base": "tip",
  "heavy_cadence": {
    "interval_minutes": 120,
    "commit_threshold": 30,
    "decouple_trunk": true
  },
  "test_budgets": {
    "pre_gate_budget_ms": 120000
  }
}`
	if err := os.WriteFile(filepath.Join(policyDir, "gate-policy.json"), []byte(policyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".tillr.toml"), []byte("[gate]\nchecks_dir = \"custom/checks\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	content := `{"default_backend":"claude","seats":{"build":"claude"},"backends":{"claude":{"adapter":"run-claude","model":"sonnet","effort":"medium"}}}`
	sum := sha256.Sum256([]byte(content))
	stateBytes, err := json.Marshal(map[string]any{
		"content": content,
		"hash":    hex.EncodeToString(sum[:]),
		"start_options": []map[string]string{
			{"name": "max-concurrent-gates", "value": "7", "source": "option", "detail": "--max-concurrent-gates"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "backend-policy.json"), stateBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var jsonBuf bytes.Buffer
	code := statuslineFace([]string{
		"--store", storePath,
		"--now", now.Format(time.RFC3339),
		"--json",
	}, &jsonBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}
	var payload statuslinePayload
	if err := json.Unmarshal(jsonBuf.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal statusline JSON: %v\n%s", err, jsonBuf.String())
	}
	gp := payload.GatePolicy
	if gp == nil {
		t.Fatalf("statusline --json missing gate_policy:\n%s", jsonBuf.String())
	}
	if gp.Mode != "post-gate" || gp.LandingStrategy != "after-merge" || !gp.AutoRevert || gp.LaneBase != "tip" || gp.PreGateBudgetMS != 120000 {
		t.Fatalf("gate_policy = %+v", gp)
	}
	if !gp.HeavyCadence.Enabled || gp.HeavyCadence.IntervalMinutes != 120 || gp.HeavyCadence.CommitThreshold != 30 || !gp.HeavyCadence.DecoupleTrunk {
		t.Fatalf("heavy_cadence = %+v", gp.HeavyCadence)
	}
	if gp.ConcurrentGateCap != 7 || gp.ConcurrentGateCapSource != "option (--max-concurrent-gates)" {
		t.Fatalf("concurrent_gate_cap = %d (%q)", gp.ConcurrentGateCap, gp.ConcurrentGateCapSource)
	}
	if gp.Source != "config/tillr/gate-policy.json" || gp.ChecksDir != "custom/checks" || gp.ChecksDirSource != ".tillr.toml ([gate] checks_dir)" {
		t.Fatalf("policy/checks sources = %+v", gp)
	}

	var textBuf bytes.Buffer
	code = statuslineFace([]string{
		"--store", storePath,
		"--now", now.Format(time.RFC3339),
	}, &textBuf)
	if code != record.ExitOK {
		t.Fatalf("statusline text exited %d, want 0", code)
	}
	gotText := strings.TrimSpace(textBuf.String())
	if gotText != payload.Text {
		t.Fatalf("text %q != json.text %q", gotText, payload.Text)
	}
	if !strings.Contains(gotText, "gate: post-gate 120m/30c cap=7") {
		t.Errorf("statusline text %q missing gate-policy summary", gotText)
	}
}

func TestRunningGatePolicyHumanAndJSON(t *testing.T) {
	repo, storePath, loopDir := gatePolicyTestRepo(t)
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)

	// 1. Absent gate-policy.json reports built-in defaults (pre-gate, cadence off, cap 4).
	env, code := runningFace([]string{
		"--store", storePath,
		"--now", now.Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("running --json exited %d, want 0", code)
	}
	var payload runningPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal running payload: %v", err)
	}
	if payload.GatePolicy == nil {
		t.Fatalf("running --json omitted gate_policy")
	}
	if payload.GatePolicy.Mode != "pre-gate" || payload.GatePolicy.LandingStrategy != "before-merge" ||
		payload.GatePolicy.HeavyCadence.Enabled || payload.GatePolicy.ConcurrentGateCap != 4 ||
		payload.GatePolicy.Source != "built-in default" || payload.GatePolicy.ChecksDir != "tools/gate/checks" {
		t.Fatalf("default running gate_policy = %+v", payload.GatePolicy)
	}
	var out bytes.Buffer
	renderRunning(&out, payload)
	for _, want := range []string{
		"gate-policy: pre-gate (before-merge)",
		"cadence off",
		"cap 4",
		"source=built-in default",
		"checks=tools/gate/checks",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("default renderRunning missing %q:\n%s", want, out.String())
		}
	}

	// 2. Configured gate-policy.json + env concurrent gate cap + explicit --root.
	policyDir := filepath.Join(repo, "config", "tillr")
	if err := os.MkdirAll(policyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	policyJSON := `{
  "landing_strategy": "after-merge",
  "auto_revert": true,
  "lane_base": "tip",
  "heavy_cadence": {
    "interval_minutes": 60,
    "commit_threshold": 15
  }
}`
	if err := os.WriteFile(filepath.Join(policyDir, "gate-policy.json"), []byte(policyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_DRAIN_MAX_CONCURRENT_GATES", "5")

	env, code = runningFace([]string{
		"--store", storePath,
		"--root", repo,
		"--loop-dir", loopDir,
		"--now", now.Format(time.RFC3339),
		"--json",
	})
	if code != record.ExitOK {
		t.Fatalf("configured running --json exited %d, want 0", code)
	}
	payload = runningPayload{}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("unmarshal configured running payload: %v", err)
	}
	if payload.GatePolicy == nil || payload.GatePolicy.Mode != "post-gate" ||
		!payload.GatePolicy.HeavyCadence.Enabled || payload.GatePolicy.HeavyCadence.IntervalMinutes != 60 ||
		payload.GatePolicy.HeavyCadence.CommitThreshold != 15 || payload.GatePolicy.ConcurrentGateCap != 5 ||
		payload.GatePolicy.Source != "config/tillr/gate-policy.json" {
		t.Fatalf("configured running gate_policy = %+v", payload.GatePolicy)
	}
	out.Reset()
	renderRunning(&out, payload)
	for _, want := range []string{
		"gate-policy: post-gate (after-merge)",
		"cadence 60m/15c",
		"cap 5",
		"source=config/tillr/gate-policy.json",
		"checks=tools/gate/checks",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("configured renderRunning missing %q:\n%s", want, out.String())
		}
	}
}
