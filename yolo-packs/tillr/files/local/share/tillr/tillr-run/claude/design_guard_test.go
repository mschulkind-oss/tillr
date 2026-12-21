package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testDesignPolicy = `{
  "seat": "design",
  "agents": {
    "scout": {
      "backend": "s1", "adapter": "claude", "model": "tiny",
      "fallbacks": [{"backend": "s2", "adapter": "claude", "model": "tiny2"}]
    }
  },
  "parent_limits": {
    "stripped_tools": ["grep", "find", "ls", "codemode", "background_task"],
    "uncapped_commands": [
      "uvx vantage-check",
      "tools/gate/repo-gate",
      "git status",
      "git diff",
      "git add",
      "git commit",
      "git hash-object",
      "git merge",
      "git rebase",
      "git rev-parse",
      "git cherry-pick",
      "git log",
      "go test",
      "just test"
    ],
    "shell_warn_at": 6,
    "shell_cap": 10,
    "read_warn_at": 15,
    "read_cap": 30,
    "read_bonus_per_batch": 15,
    "scout_unlock_on_fail": true
  }
}
`

func callGuardHook(t *testing.T, subcmd, policyPath, statePath, markerPath string, event map[string]any) (int, string) {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	code := RunDesignGuard([]string{subcmd, "--policy", policyPath, "--state", statePath, "--scout-fallback", markerPath}, bytes.NewReader(raw), &out, &errBuf)
	if errBuf.Len() > 0 {
		t.Logf("stderr: %s", errBuf.String())
	}
	return code, out.String()
}

func TestClaudeDesignGuardHooksAndScoutFallback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "subagent-policy.json")
	if err := os.WriteFile(policyPath, []byte(testDesignPolicy), 0o644); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(dir, "scout-fallback")
	if err := os.WriteFile(markerPath, []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if rc := RunDesignGuard([]string{"prepare", "--policy", policyPath, "--durable", dir, "--scout-fallback", markerPath}, strings.NewReader(""), &out, &errBuf); rc != 0 {
		t.Fatalf("prepare failed (%d): %s", rc, errBuf.String())
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("prepare did not clear stale scout-fallback marker")
	}
	statePath := filepath.Join(dir, "design-guard-state.json")

	// Stripped tools are denied for parent, allowed for subagents (parent_tool_use_id set).
	_, preOut := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Grep", "tool_input": map[string]any{"pattern": "foo"}})
	if !strings.Contains(preOut, `"permissionDecision":"deny"`) {
		t.Fatalf("expected Grep to be denied, got %q", preOut)
	}
	_, subOut := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"parent_tool_use_id": "call-1", "tool_name": "Grep", "tool_input": map[string]any{"pattern": "foo"}})
	if subOut != "" {
		t.Fatalf("subagent Grep must not be denied, got %q", subOut)
	}

	// Uncapped commands do not increment shell count.
	for _, cmd := range []string{"uvx vantage-check docs/a.md", "tools/gate/repo-gate documents", "git status", "git diff", "git add .", "git commit -m 'x'", "git hash-object a"} {
		_, pOut := callGuardHook(t, "post-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}})
		if pOut != "" {
			t.Fatalf("uncapped command %q produced output: %q", cmd, pOut)
		}
	}

	// Non-check shell warns at 6 and denies after 10.
	for i := 1; i <= 10; i++ {
		_, pre := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "rg foo"}})
		if pre != "" {
			t.Fatalf("shell call %d unexpectedly denied: %s", i, pre)
		}
		_, post := callGuardHook(t, "post-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "rg foo"}})
		if i == 6 && !strings.Contains(post, "Warning: 6/10") {
			t.Fatalf("expected shell warning at 6, got %q", post)
		}
	}
	_, deniedShell := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "rg bar"}})
	if !strings.Contains(deniedShell, `"permissionDecision":"deny"`) || !strings.Contains(deniedShell, "Agent tool in parallel") {
		t.Fatalf("expected shell denial at 11 with scout syntax, got %q", deniedShell)
	}
	// Worktree integration stays uncapped after the shell cap is reached.
	for _, cmd := range []string{"git merge --no-edit origin/main", "git rebase --continue"} {
		_, pre := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}})
		if pre != "" {
			t.Fatalf("uncapped command %q denied after shell cap: %s", cmd, pre)
		}
	}

	// Read warns at 15, denies after 30, +15 after completed scout.
	for i := 1; i <= 30; i++ {
		_, pre := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "a.md"}})
		if pre != "" {
			t.Fatalf("read call %d unexpectedly denied: %s", i, pre)
		}
		_, post := callGuardHook(t, "post-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "a.md"}})
		if i == 15 && !strings.Contains(post, "Warning: 15/30") {
			t.Fatalf("expected read warning at 15, got %q", post)
		}
	}
	_, deniedRead := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "a.md"}})
	if !strings.Contains(deniedRead, `"permissionDecision":"deny"`) {
		t.Fatalf("expected read denial at 31, got %q", deniedRead)
	}
	callGuardHook(t, "post-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Agent", "tool_input": map[string]any{"subagent_type": "scout"}, "tool_response": "found 2 files"})
	_, allowedRead := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "a.md"}})
	if allowedRead != "" {
		t.Fatalf("expected read to be allowed after scout batch (+15), got %q", allowedRead)
	}

	// Scout failure + 1 retry unlocks Read and Bash and writes scout-fallback marker.
	_, retryNote := callGuardHook(t, "post-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Agent", "tool_input": map[string]any{"subagent_type": "scout"}, "is_error": true, "tool_response": "timed out after 300s"})
	if !strings.Contains(retryNote, "Retry once") {
		t.Fatalf("expected retry note on 1st failure, got %q", retryNote)
	}
	_, unlockNote := callGuardHook(t, "post-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Agent", "tool_input": map[string]any{"subagent_type": "scout"}, "tool_response": ""})
	if !strings.Contains(unlockNote, "scout_fallback: true") {
		t.Fatalf("expected unlock note on 2nd failure, got %q", unlockNote)
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("expected scout-fallback marker at %s: %v", markerPath, err)
	}
	_, postUnlockShell := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "rg z"}})
	if postUnlockShell != "" {
		t.Fatalf("expected Bash unlocked after scout_fallback, got %q", postUnlockShell)
	}
}

func TestClaudeDesignGuardPrepareIsIdempotentOnSameDurableDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "subagent-policy.json")
	if err := os.WriteFile(policyPath, []byte(testDesignPolicy), 0o644); err != nil {
		t.Fatal(err)
	}
	const userHook = "user-pre-hook-marker"
	settingsJSON := `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"` + userHook + `"}]}]}}`
	prepareArgs := []string{"prepare", "--policy", policyPath, "--durable", dir, "--settings-json", settingsJSON}
	for i := 0; i < 2; i++ {
		var out, errBuf bytes.Buffer
		if rc := RunDesignGuard(prepareArgs, strings.NewReader(""), &out, &errBuf); rc != 0 {
			t.Fatalf("prepare #%d failed (%d): %s", i+1, rc, errBuf.String())
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "claude-guard-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks struct {
			PreToolUse  []map[string]any `json:"PreToolUse"`
			PostToolUse []map[string]any `json:"PostToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	for name, entries := range map[string][]map[string]any{"PreToolUse": settings.Hooks.PreToolUse, "PostToolUse": settings.Hooks.PostToolUse} {
		counts := map[string]int{}
		for _, entry := range entries {
			hooks, _ := entry["hooks"].([]any)
			for _, h := range hooks {
				cmd, _ := h.(map[string]any)["command"].(string)
				switch {
				case strings.Contains(cmd, userHook):
					counts["user"]++
				case strings.Contains(cmd, "claude-design-guard pre-tool-use"):
					counts["guard-pre"]++
				case strings.Contains(cmd, "claude-design-guard post-tool-use"):
					counts["guard-post"]++
				}
			}
		}
		for key, n := range counts {
			if n != 1 {
				t.Fatalf("%s: %s hook appears %d times after two prepares, want 1", name, key, n)
			}
		}
		if len(counts) == 0 {
			t.Fatalf("%s: no hooks found in settings", name)
		}
	}
}

// Verification and commit commands stay exempt after the non-check shell cap is reached, so a
// build worker can test and commit its edit; chained non-exempt parts still count against the cap.
func TestUncappedShellHasBuiltInGitBookkeepingFloor(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{
		"git status",
		"git -C worktree --no-pager diff --stat",
		"git -Cworktree add docs/a.md && git -C worktree commit -m x",
	} {
		if !IsUncappedShellCommand(cmd, nil) {
			t.Errorf("git bookkeeping command %q counted against shell cap", cmd)
		}
	}
	for _, cmd := range []string{"git -C worktree log -1", "git -C worktree grep needle"} {
		if IsUncappedShellCommand(cmd, nil) {
			t.Errorf("non-bookkeeping git command %q unexpectedly uncapped", cmd)
		}
	}
}

func TestClaudeDesignGuardExemptsVerificationAfterShellCap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "subagent-policy.json")
	if err := os.WriteFile(policyPath, []byte(testDesignPolicy), 0o644); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(dir, "scout-fallback")
	statePath := filepath.Join(dir, "design-guard-state.json")
	for i := 0; i < 10; i++ {
		callGuardHook(t, "post-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "rg foo"}})
	}
	shell := func(cmd string) string {
		_, pre := callGuardHook(t, "pre-tool-use", policyPath, statePath, markerPath, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}})
		return pre
	}
	if pre := shell("rg bar"); !strings.Contains(pre, `"permissionDecision":"deny"`) {
		t.Fatalf("ordinary shell at cap must be denied, got %q", pre)
	}
	for _, cmd := range []string{
		"git commit -m 'x'",
		"git add .",
		"git status",
		"git diff --stat",
		"git log --oneline -3",
		"go test -run '^TestX$' ./...",
		"GOMAXPROCS=2 go test -run '^TestX$' -timeout 120s ./tools/tillr-run/...",
		"just test",
		"uvx vantage-check docs/a.md",
	} {
		if pre := shell(cmd); pre != "" {
			t.Fatalf("exempt command %q denied at cap: %s", cmd, pre)
		}
	}
	for _, cmd := range []string{
		"git status && echo foo",
		"git status && rm -rf x",
		"go test ./... ; rg foo",
		"GIT_SSH_COMMAND='touch x' git status",
		"PATH=/tmp/evil go test ./...",
		"GOMAXPROCS=2",
	} {
		if pre := shell(cmd); !strings.Contains(pre, `"permissionDecision":"deny"`) {
			t.Fatalf("non-exempt command %q not denied at cap, got %q", cmd, pre)
		}
	}
}
