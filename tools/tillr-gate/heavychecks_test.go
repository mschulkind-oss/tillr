package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHeavyDeclarationsUseInjectedClockAndKeepOverrunVerdict(t *testing.T) {
	parent := os.Getenv("YOLO_DURABLE_DIR")
	if parent == "" {
		parent = filepath.Join("..", "..", ".yolo", "durable")
	}
	if err := os.MkdirAll(parent, 0755); err != nil {
		t.Fatal(err)
	}
	parent, err := filepath.Abs(parent)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", parent)
	root, tree := memoryRepo(t)
	reg := &Registry{Digest: "fixture", Declarations: []Declaration{{ID: "slow", Scope: "tree", Tier: "heavy", BudgetMS: 10, TimeoutMS: 1000, Command: []string{"sh", "-c", "true"}, Watches: []Pattern{{Path: "input/"}}}, {ID: "change", Scope: "change", Tier: "fast"}, {ID: "fast", Scope: "tree", Tier: "fast"}}}
	if err := selectHeavyDeclarations(reg, ""); err != nil {
		t.Fatal(err)
	}
	plan, err := Plan(reg, Change{BaseSHA: "base", TreeSHA: tree}, root)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	clock := func() time.Time { calls++; return time.UnixMilli(int64(calls * 25)) }
	verdict, err := RunWith(plan, root, filepath.Join(t.TempDir(), "logs"), RunOptions{watchdog: &watchSources{Now: clock}})
	if err != nil {
		t.Fatal(err)
	}
	var payload VerdictPayload
	if err := json.Unmarshal(verdict.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Result != "pass" || len(payload.Checks) != 1 || payload.Checks[0].DurationMS != 25 || payload.Checks[0].OverBudgetMS != 0 {
		t.Fatalf("expected high wall time with low CPU time to have OverBudgetMS=0, got verdict=%+v", payload)
	}
}
func TestHeavyLegacyTimeoutRemainsATargetWithoutABudget(t *testing.T) {
	if target := checkTargetMS(PlanCheck{Tier: "heavy", TimeoutMS: 1000}); target != 1000 {
		t.Fatalf("legacy target = %d", target)
	}
}

func TestHeavySelectionRefusesMissingCheck(t *testing.T) {
	reg := &Registry{Declarations: []Declaration{{ID: "fast", Scope: "tree", Tier: "fast"}}}
	if err := selectHeavyDeclarations(reg, "fast"); err == nil {
		t.Fatal("accepted a non-heavy check")
	}
}

func TestChecksHeavyTreeWritesVerdictAndSpansOnFailure(t *testing.T) {
	root, _ := memoryRepo(t)
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeCheck := func(id string, body map[string]any) {
		t.Helper()
		body["id"] = id
		body["scope"] = "tree"
		body["tier"] = "heavy"
		body["remember"] = false
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		memoryWrite(t, filepath.Join(checksDir, id+".json"), string(raw)+"\n")
	}
	writeCheck("lint-ci", map[string]any{
		"label":      "lint ci",
		"command":    []string{"sh", "-c", "echo lint failed >&2; exit 1"},
		"timeout_ms": 5000,
		"reads":      []string{"input/"},
	})
	writeCheck("test-fast", map[string]any{
		"label":      "test fast",
		"command":    []string{"sh", "-c", "sleep 0.02; echo over budget failed >&2; exit 1"},
		"budget_ms":  1,
		"timeout_ms": 5000,
		"reads":      []string{"outside"},
	})
	writeCheck("pass-heavy", map[string]any{
		"label":      "pass heavy",
		"command":    []string{"sh", "-c", "true"},
		"timeout_ms": 5000,
		"reads":      []string{"input/"},
	})
	memoryGit(t, root, "add", ".")
	memoryGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "add heavy checks")
	tip := memoryGit(t, root, "rev-parse", "HEAD")

	outDir := filepath.Join(t.TempDir(), ".rolling")
	spansPath := filepath.Join(outDir, "gate.spans.json")
	verdictPath := filepath.Join(outDir, "gate.verdict.json")
	logsDir := filepath.Join(outDir, "logs")
	t.Setenv("TILLR_GATE_SPANS_OUT", spansPath)
	t.Setenv("TILLR_FAST_VERDICT_OUT", "")

	code := checksFace([]string{
		"--heavy-tree",
		"--base", tip,
		"--head", tip,
		"--worktree", root,
		"--checks", checksDir,
		"--logs", logsDir,
	})
	if code != 1 {
		t.Fatalf("checksFace exited %d, want 1", code)
	}

	verdictRaw, err := os.ReadFile(verdictPath)
	if err != nil {
		t.Fatalf("reading %s: %v", verdictPath, err)
	}
	var env struct {
		Kind    string         `json:"kind"`
		Payload VerdictPayload `json:"payload"`
	}
	if err := json.Unmarshal(verdictRaw, &env); err != nil {
		t.Fatalf("decoding verdict %s: %v", verdictPath, err)
	}
	if env.Kind != VerdictKind || env.Payload.Result != ResultFail {
		t.Fatalf("verdict=%+v, want kind=%q result=%q", env, VerdictKind, ResultFail)
	}
	byID := map[string]VerdictCheck{}
	for _, chk := range env.Payload.Checks {
		byID[chk.CheckID] = chk
	}
	if byID["lint-ci"].Result != ResultFail || byID["pass-heavy"].Result != ResultPass {
		t.Fatalf("unexpected verdict checks: %+v", byID)
	}
	if byID["test-fast"].Result != ResultFail || byID["test-fast"].OverBudgetMS <= 0 {
		t.Fatalf("test-fast = %+v, want fail with over_budget_ms > 0", byID["test-fast"])
	}

	spansRaw, err := os.ReadFile(spansPath)
	if err != nil {
		t.Fatalf("reading %s: %v", spansPath, err)
	}
	var spans checksGateSpansFile
	if err := json.Unmarshal(spansRaw, &spans); err != nil {
		t.Fatalf("decoding spans %s: %v", spansPath, err)
	}
	if spans.Summary.Outcome != ResultFail || spans.Summary.Executed != 3 {
		t.Fatalf("spans summary=%+v, want outcome=%q executed=3", spans.Summary, ResultFail)
	}
	spanStatus := map[string]string{}
	spanReads := map[string][]string{}
	for _, sp := range spans.CheckSpans {
		spanStatus[sp.CheckID] = sp.Status
		var attrs struct {
			Reads []string `json:"reads"`
		}
		if err := json.Unmarshal([]byte(sp.AttributesJSON), &attrs); err != nil {
			t.Fatalf("decoding span attributes for %s: %v", sp.CheckID, err)
		}
		spanReads[sp.CheckID] = attrs.Reads
	}
	if spanStatus["lint-ci"] != "FAIL" || spanStatus["test-fast"] != "FAIL" || spanStatus["pass-heavy"] != "PASS" {
		t.Fatalf("span statuses = %+v", spanStatus)
	}
	if len(spanReads["lint-ci"]) != 1 || spanReads["lint-ci"][0] != "input/" {
		t.Fatalf("lint-ci reads = %v, want [input/]", spanReads["lint-ci"])
	}

	// Explicit TILLR_FAST_VERDICT_OUT is also honored alongside TILLR_GATE_SPANS_OUT.
	customVerdict := filepath.Join(t.TempDir(), "custom-verdict.json")
	customSpans := filepath.Join(t.TempDir(), "custom-spans.json")
	t.Setenv("TILLR_FAST_VERDICT_OUT", customVerdict)
	t.Setenv("TILLR_GATE_SPANS_OUT", customSpans)
	code = checksFace([]string{
		"--heavy-tree",
		"--only", "lint-ci",
		"--base", tip,
		"--head", tip,
		"--worktree", root,
		"--checks", checksDir,
		"--logs", logsDir,
	})
	if code != 1 {
		t.Fatalf("checksFace --only lint-ci exited %d, want 1", code)
	}
	if _, err := os.Stat(customVerdict); err != nil {
		t.Fatalf("expected custom verdict at %s: %v", customVerdict, err)
	}
	if _, err := os.Stat(customSpans); err != nil {
		t.Fatalf("expected custom spans at %s: %v", customSpans, err)
	}
}
