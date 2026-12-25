package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/record"
)

func initLiveTestRepo(t *testing.T, decls map[string]map[string]any) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	writeFile := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-q")
	writeFile("README.md", "# Base\n")
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")

	for name, decl := range decls {
		raw, err := json.Marshal(decl)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(filepath.Join("tools/gate/checks", name+".json"), string(raw))
	}
	writeFile("src/app.txt", "v1\n")
	git("add", ".")
	git("commit", "-qm", "head")
	head := git("rev-parse", "HEAD")
	return root, base, head
}

func TestLiveCheckFileSchemaValidation(t *testing.T) {
	validRaw := []byte(`{
		"id": "product-live-smoke",
		"label": "Live smoke",
		"command": ["true"],
		"scope": "tree",
		"tier": "live",
		"environment": "staging-product_1",
		"timeout_ms": 1200000
	}`)
	decl, err := parseCheckDeclaration("live.json", validRaw)
	if err != nil {
		t.Fatalf("valid live declaration rejected: %v", err)
	}
	if decl.Tier != "live" || decl.Environment != "staging-product_1" || decl.UnavailableExitCode != 75 || decl.TimeoutMS != 1200000 {
		t.Fatalf("unexpected parsed declaration: %+v", decl)
	}

	customRaw := []byte(`{
		"id": "product-live-custom",
		"label": "Live custom",
		"command": ["true"],
		"scope": "tree",
		"tier": "live",
		"environment": "staging",
		"unavailable_exit_code": 76,
		"timeout_ms": 5000
	}`)
	customDecl, err := parseCheckDeclaration("custom.json", customRaw)
	if err != nil {
		t.Fatalf("valid custom live declaration rejected: %v", err)
	}
	if customDecl.UnavailableExitCode != 76 {
		t.Fatalf("UnavailableExitCode = %d, want 76", customDecl.UnavailableExitCode)
	}

	reg := &Registry{Declarations: []Declaration{customDecl}}
	planned, err := reg.Plan([]string{"README.md"}, t.TempDir())
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(planned) != 1 || planned[0].Environment != "staging" || planned[0].UnavailableExitCode != 76 {
		t.Fatalf("unexpected planned check: %+v", planned)
	}

	invalidCases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "scope-change",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"change","tier":"live","environment":"staging","timeout_ms":1000}`,
			want: "scope must be tree",
		},
		{
			name: "missing-environment",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"live","timeout_ms":1000}`,
			want: "environment is required",
		},
		{
			name: "empty-environment",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"live","environment":"","timeout_ms":1000}`,
			want: "environment is required",
		},
		{
			name: "invalid-environment-uppercase",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"live","environment":"Staging","timeout_ms":1000}`,
			want: "environment is required",
		},
		{
			name: "invalid-environment-leading-dash",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"live","environment":"-staging","timeout_ms":1000}`,
			want: "environment is required",
		},
		{
			name: "invalid-environment-slash",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"live","environment":"staging/a","timeout_ms":1000}`,
			want: "environment is required",
		},
		{
			name: "missing-timeout-ms",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"live","environment":"staging"}`,
			want: "timeout_ms is required",
		},
		{
			name: "environment-on-fast",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"fast","budget_ms":100,"environment":"staging"}`,
			want: "environment is only allowed for tier live",
		},
		{
			name: "unavailable-exit-code-on-heavy",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"heavy","timeout_ms":1000,"unavailable_exit_code":75}`,
			want: "unavailable_exit_code is only allowed for tier live",
		},
		{
			name: "unavailable-exit-code-zero",
			raw:  `{"id":"x","label":"x","command":["true"],"scope":"tree","tier":"live","environment":"staging","timeout_ms":1000,"unavailable_exit_code":0}`,
			want: "unavailable_exit_code must be between 1 and 255",
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseCheckDeclaration(tc.name+".json", []byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestLiveChecksExcludedFromNonLiveModes(t *testing.T) {
	liveMarker := filepath.Join(t.TempDir(), "live-ran")
	decls := map[string]map[string]any{
		"change-check": {
			"id": "change-check", "label": "change", "command": []string{"true"},
			"scope": "change", "tier": "fast", "budget_ms": 100, "remember": false,
		},
		"fast-check": {
			"id": "fast-check", "label": "fast", "command": []string{"true"},
			"scope": "tree", "tier": "fast", "budget_ms": 100, "remember": false,
		},
		"heavy-check": {
			"id": "heavy-check", "label": "heavy", "command": []string{"true"},
			"scope": "tree", "tier": "heavy", "timeout_ms": 5000, "remember": false,
		},
		"live-check": {
			"id": "live-check", "label": "live",
			"command":     []string{"touch", liveMarker},
			"scope":       "tree",
			"tier":        "live",
			"environment": "staging",
			"timeout_ms":  5000,
			"remember":    false,
		},
	}
	root, base, head := initLiveTestRepo(t, decls)
	logs := t.TempDir()

	// Default checks (change only)
	if code := checksFace([]string{"--base", base, "--head", head, "--worktree", root, "--logs", filepath.Join(logs, "default")}); code != 0 {
		t.Fatalf("default checksFace exited %d", code)
	}
	// --fast-tree
	if code := checksFace([]string{"--fast-tree", "--base", base, "--head", head, "--worktree", root, "--logs", filepath.Join(logs, "fast")}); code != 0 {
		t.Fatalf("fast-tree checksFace exited %d", code)
	}
	// --heavy-tree
	if code := checksFace([]string{"--heavy-tree", "--base", base, "--head", head, "--worktree", root, "--logs", filepath.Join(logs, "heavy")}); code != 0 {
		t.Fatalf("heavy-tree checksFace exited %d", code)
	}
	if _, err := os.Stat(liveMarker); !os.IsNotExist(err) {
		t.Fatalf("live check ran during non-live modes: stat err=%v", err)
	}

	// Mode flag validation
	if code := checksFace([]string{"--live", "--head", head, "--worktree", root, "--logs", logs}); code != record.ExitUsage {
		t.Fatalf("--live without --only exited %d, want %d", code, record.ExitUsage)
	}
	if code := checksFace([]string{"--live", "--only", "live-check", "--fast-tree", "--head", head, "--worktree", root, "--logs", logs}); code != record.ExitUsage {
		t.Fatalf("--live --fast-tree exited %d, want %d", code, record.ExitUsage)
	}
	if code := checksFace([]string{"--live", "--only", "live-check", "--heavy-tree", "--head", head, "--worktree", root, "--logs", logs}); code != record.ExitUsage {
		t.Fatalf("--live --heavy-tree exited %d, want %d", code, record.ExitUsage)
	}
	if code := checksFace([]string{"--live", "--only", "live-check", "--scope-to-change", "--head", head, "--worktree", root, "--logs", logs}); code != record.ExitUsage {
		t.Fatalf("--live --scope-to-change exited %d, want %d", code, record.ExitUsage)
	}
	if code := checksFace([]string{"--only", "live-check", "--base", base, "--head", head, "--worktree", root, "--logs", logs}); code != record.ExitExternal {
		t.Fatalf("focused change mode with a live-only ID exited %d, want %d", code, record.ExitExternal)
	}
	if code := checksFace([]string{"--live", "--only", "fast-check", "--head", head, "--worktree", root, "--logs", logs}); code != record.ExitExternal {
		t.Fatalf("--live --only fast-check exited %d, want %d", code, record.ExitExternal)
	}
}

func TestLiveChecksFaceExecution(t *testing.T) {
	liveMarker := filepath.Join(t.TempDir(), "live-ran")
	decls := map[string]map[string]any{
		"live-pass": {
			"id": "live-pass", "label": "live pass",
			"command":     []string{"touch", liveMarker},
			"scope":       "tree",
			"tier":        "live",
			"environment": "staging",
			"timeout_ms":  5000,
			"remember":    false,
		},
		"live-fail": {
			"id": "live-fail", "label": "live fail",
			"command":     []string{"sh", "-c", "exit 1"},
			"scope":       "tree",
			"tier":        "live",
			"environment": "staging",
			"timeout_ms":  5000,
			"remember":    false,
		},
	}
	root, _, head := initLiveTestRepo(t, decls)
	logs := t.TempDir()

	if code := checksFace([]string{"--live", "--only", "live-pass", "--head", head, "--worktree", root, "--logs", filepath.Join(logs, "pass")}); code != 0 {
		t.Fatalf("live-pass exited %d, want 0", code)
	}
	if _, err := os.Stat(liveMarker); err != nil {
		t.Fatalf("live-pass did not run: %v", err)
	}
	if code := checksFace([]string{"--live", "--only", "live-fail", "--head", head, "--worktree", root, "--logs", filepath.Join(logs, "fail")}); code != 1 {
		t.Fatalf("live-fail exited %d, want 1", code)
	}
}

func TestLiveCheckUnknownClassificationAndTimeoutTarget(t *testing.T) {
	decls := map[string]map[string]any{
		"live-tempfail": {
			"id": "live-tempfail", "label": "live tempfail",
			"command":     []string{"sh", "-c", "exit 75"},
			"scope":       "tree",
			"tier":        "live",
			"environment": "staging",
			"timeout_ms":  5000,
			"remember":    false,
		},
		"live-custom-tempfail": {
			"id": "live-custom-tempfail", "label": "live custom tempfail",
			"command":               []string{"sh", "-c", "exit 76"},
			"scope":                 "tree",
			"tier":                  "live",
			"environment":           "staging",
			"unavailable_exit_code": 76,
			"timeout_ms":            5000,
			"remember":              false,
		},
		"live-runner-err": {
			"id": "live-runner-err", "label": "live runner err",
			"command":     []string{"sh", "-c", "exit 4"},
			"scope":       "tree",
			"tier":        "live",
			"environment": "staging",
			"timeout_ms":  5000,
			"remember":    false,
		},
		"live-overbudget": {
			"id": "live-overbudget", "label": "live overbudget",
			"command":     []string{"sh", "-c", "sleep 0.02"},
			"scope":       "tree",
			"tier":        "live",
			"environment": "staging",
			"timeout_ms":  1,
			"remember":    false,
		},
	}
	root, _, head := initLiveTestRepo(t, decls)
	logs := t.TempDir()

	// EX_TEMPFAIL (75) -> exit 4 (Unknown / error)
	if code := checksFace([]string{"--live", "--only", "live-tempfail", "--head", head, "--worktree", root, "--logs", filepath.Join(logs, "tempfail")}); code != record.ExitExternal {
		t.Fatalf("live-tempfail exited %d, want %d", code, record.ExitExternal)
	}
	// Custom unavailable_exit_code (76) -> exit 4 (Unknown / error)
	if code := checksFace([]string{"--live", "--only", "live-custom-tempfail", "--head", head, "--worktree", root, "--logs", filepath.Join(logs, "custom")}); code != record.ExitExternal {
		t.Fatalf("live-custom-tempfail exited %d, want %d", code, record.ExitExternal)
	}
	// Runner error (4) -> exit 4 (Unknown / error)
	if code := checksFace([]string{"--live", "--only", "live-runner-err", "--head", head, "--worktree", root, "--logs", filepath.Join(logs, "err")}); code != record.ExitExternal {
		t.Fatalf("live-runner-err exited %d, want %d", code, record.ExitExternal)
	}

	// Verify Unknown classification directly on runCheck + checkresult.Classify
	directTempfailLogs := filepath.Join(logs, "direct-tempfail")
	if err := os.MkdirAll(directTempfailLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	tempfailOut := runCheck(PlanCheck{
		CheckID:     "live-tempfail",
		Scope:       "tree",
		Tier:        "live",
		Environment: "staging",
		TimeoutMS:   5000,
		Command:     []string{"sh", "-c", "exit 75"},
	}, root, directTempfailLogs, 0)
	res := classifyCheck(checkresult.Observation{
		Check:  tempfailOut.CheckID,
		Source: checkresult.ResultWord,
		Word:   tempfailOut.Result,
	})
	if res.Outcome != checkresult.Unknown || res.Detail != checkresult.DetailError {
		t.Fatalf("EX_TEMPFAIL classified as (%q, %q), want (unknown, error)", res.Outcome, res.Detail)
	}

	// budget_ms is a soft target (overrun keeps pass verdict); timeout_ms > 0 is a hard kill deadline.
	overBudgetLogs := filepath.Join(logs, "overbudget")
	if err := os.MkdirAll(overBudgetLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	overBudgetOut := runCheck(PlanCheck{
		CheckID:     "live-overbudget",
		Scope:       "tree",
		Tier:        "live",
		Environment: "staging",
		BudgetMS:    1,
		TimeoutMS:   5000,
		Command:     []string{"sh", "-c", "sleep 0.02"},
	}, root, overBudgetLogs, 0)
	if overBudgetOut.Result != ResultPass {
		t.Fatalf("over-budget live check result = %q, want %q", overBudgetOut.Result, ResultPass)
	}
	if overBudgetOut.BudgetMS != 1 || overBudgetOut.OverBudgetMS <= 0 {
		t.Fatalf("expected BudgetMS=1 and OverBudgetMS>0, got BudgetMS=%d OverBudgetMS=%d", overBudgetOut.BudgetMS, overBudgetOut.OverBudgetMS)
	}

	// 60-second silent progress stall -> Unknown / stalled (exit 6)
	ticks := make(chan time.Time, WatchdogSilentSamples+5)
	for i := 0; i < WatchdogSilentSamples+2; i++ {
		ticks <- time.Unix(int64(i+1), 0)
	}
	sources := &watchSources{
		Ticks: func() (<-chan time.Time, func()) { return ticks, func() {} },
		Sample: func(_ int, log *os.File) (watchSample, error) {
			info, err := log.Stat()
			if err != nil {
				return watchSample{}, err
			}
			return watchSample{Bytes: info.Size(), CPUTimeNS: 100}, nil
		},
	}
	stallLogs := filepath.Join(logs, "stall")
	if err := os.MkdirAll(stallLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	stallOut := runCheckWithOptions(PlanCheck{
		CheckID:     "live-stall",
		Scope:       "tree",
		Tier:        "live",
		Environment: "staging",
		TimeoutMS:   5000,
		Command:     []string{"python3", "-c", "import signal; signal.pause()"},
	}, root, stallLogs, 0, RunOptions{watchdog: sources}, nil)
	stallRes := classifyCheck(checkresult.Observation{
		Check:  stallOut.CheckID,
		Source: checkresult.ResultWord,
		Word:   stallOut.Result,
	})
	if stallRes.Outcome != checkresult.Unknown || stallRes.Detail != checkresult.DetailStalled {
		t.Fatalf("stalled live check classified as (%q, %q), want (unknown, stalled)", stallRes.Outcome, stallRes.Detail)
	}
}
