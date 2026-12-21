package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const stagedDesignGuardPolicy = `{
  "version": 1,
  "seat": "design",
  "allowed_agents": ["scout", "researcher", "evidence-auditor"],
  "max_concurrency": 4,
  "timeout_ms": 300000,
  "agents": {
    "scout": {"backend": "s", "adapter": "pi", "model": "v/small", "effort": "low", "fallbacks": [{"backend": "s2", "adapter": "pi", "model": "v/fallback", "effort": "low"}]},
    "researcher": {"backend": "s", "adapter": "pi", "model": "v/small", "effort": "low"},
    "evidence-auditor": {"backend": "s", "adapter": "pi", "model": "v/small", "effort": "low"}
  },
  "parent_limits": {
    "stripped_tools": ["grep", "find", "ls", "codemode", "background_task"],
    "uncapped_commands": [
      "uvx vantage-check",
      "vantage-check",
      "tillr-gate",
      "tools/gate/repo-gate",
      "go run -C tools/tillr-gate",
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

func TestPiAdapterDesignGuardAndResumePreservesTranscript(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	guardExt, err := filepath.Abs("backends/pi/design-guard.ts")
	if err != nil {
		t.Fatal(err)
	}

	lane, worktree := stagePolicyLane(t, false)
	if err := os.WriteFile(filepath.Join(lane, "subagent-policy.json"), []byte(stagedDesignGuardPolicy), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(lane, "bin")
	argv := filepath.Join(lane, "argv.txt")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\ncat >/dev/null\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$STUB_ARGV\"\n")
	agentDir := filepath.Join(lane, "agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"pi-subagents", "pi-background-tasks"} {
		if err := os.MkdirAll(filepath.Join(agentDir, "yolo-patched", pkg), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a resumed designer desk session with an existing JSONL transcript.
	sessionID := "desk-session-1234"
	transcriptPath := filepath.Join(lane, "desk-transcript.jsonl")
	priorTranscript := "{\"type\":\"session\",\"id\":\"desk-session-1234\"}\n{\"type\":\"message\",\"role\":\"assistant\",\"content\":\"prior turn\"}\n"
	if err := os.WriteFile(transcriptPath, []byte(priorTranscript), 0o644); err != nil {
		t.Fatal(err)
	}

	resumePrompt := filepath.Join(lane, "resume-prompt.md")
	if err := os.WriteFile(resumePrompt, []byte("continue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(adapter, "--backend", "pi", "--model", "m", "--effort", "medium", "--session-id", sessionID)
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(),
		"TILLR_RESUME_PROMPT_FILE="+resumePrompt,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_ARGV="+argv,
		"PI_CODING_AGENT_DIR="+agentDir,
		"TILLR_SESSION_MODE=resume",
		"TILLR_SHARE_DIR="+filepath.Join(lane, "none"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"--session\n" + sessionID,
		"--exclude-tools\ngrep,find,ls,codemode,background_task",
		"-e\n" + guardExt,
		"--subagents-model-settings",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("resumed design argv lacks %q:\n%s", want, got)
		}
	}
	afterTranscript, err := os.ReadFile(transcriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterTranscript) != priorTranscript {
		t.Fatalf("prior JSONL transcript modified:\ngot:  %q\nwant: %q", string(afterTranscript), priorTranscript)
	}

	// Exercise DesignGuard state machine directly via Node 24's TypeScript runner.
	script := `
import assert from "node:assert/strict";
import { DesignGuard, isScoutFailureOrEmpty, isUncappedCommand } from ` + jsonQuote(guardExt) + `;

const policy = ` + stagedDesignGuardPolicy + `;
const uncapped = policy.parent_limits.uncapped_commands;

// Uncapped checks and git bookkeeping.
assert.equal(isUncappedCommand("uvx vantage-check docs/design/a.md", uncapped), true);
assert.equal(isUncappedCommand("tools/gate/repo-gate documents", uncapped), true);
assert.equal(isUncappedCommand("git status && git diff --stat", uncapped), true);
assert.equal(isUncappedCommand("git -C ../lane --no-pager status", []), true);
assert.equal(isUncappedCommand("git -C../lane diff --stat", []), true);
assert.equal(isUncappedCommand("git add docs/a.md && git commit -m \"docs: update; note\"", uncapped), true);
assert.equal(isUncappedCommand("git -C ../lane add docs/a.md && git -C ../lane commit -m x", []), true);
assert.equal(isUncappedCommand("git hash-object docs/a.md", uncapped), true);
assert.equal(isUncappedCommand("git merge --no-edit origin/main", uncapped), true);
assert.equal(isUncappedCommand("git rebase main", uncapped), true);
assert.equal(isUncappedCommand("git rev-parse HEAD", uncapped), true);
assert.equal(isUncappedCommand("git cherry-pick abc123", uncapped), true);
assert.equal(isUncappedCommand("git status | rg foo", uncapped), false);
assert.equal(isUncappedCommand("rg foo docs/", uncapped), false);
assert.equal(isUncappedCommand("GOMAXPROCS=2 go test -run '^TestX$' ./...", uncapped), true);
assert.equal(isUncappedCommand("just test", uncapped), true);
assert.equal(isUncappedCommand("git log --oneline -3", uncapped), true);
assert.equal(isUncappedCommand("git status && echo foo", uncapped), false);
assert.equal(isUncappedCommand("GIT_SSH_COMMAND='touch x' git status", uncapped), false);
assert.equal(isUncappedCommand("PATH=/tmp/evil go test ./...", uncapped), false);
assert.equal(isScoutFailureOrEmpty({ content: [{ type: "text", text: "result" }], details: { results: [{ exitCode: 0 }] } }), false);
assert.equal(isScoutFailureOrEmpty({ content: [{ type: "text", text: "result" }], details: { results: [{ timedOut: true }] } }), true);
assert.equal(isScoutFailureOrEmpty({ content: [{ type: "text", text: "result" }], details: { results: [{ error: "failed" }] } }), true);
assert.equal(isScoutFailureOrEmpty({ content: [{ type: "text", text: "result" }], details: { results: [{ exitCode: 1 }] } }), true);

// Zero-scout small edit: 3 reads + vantage-check + git commit -> no warnings, no blocks.
{
  const g = new DesignGuard(policy);
  for (let i = 0; i < 3; i++) {
    assert.equal(g.onToolCall("read", { path: "a.md" }), undefined);
    assert.equal(g.onToolResult({ toolName: "read", input: { path: "a.md" } }), undefined);
  }
  assert.equal(g.onToolCall("bash", { command: "uvx vantage-check docs/a.md" }), undefined);
  assert.equal(g.onToolResult({ toolName: "bash", input: { command: "uvx vantage-check docs/a.md" } }), undefined);
  assert.equal(g.onToolCall("bash", { command: "git commit -m \"docs: small edit\"" }), undefined);
  assert.equal(g.onToolResult({ toolName: "bash", input: { command: "git commit -m \"docs: small edit\"" } }), undefined);
  assert.equal(g.shellCount, 0);
  assert.equal(g.readCount, 3);
}

// Stripped tools, shell warn at 6 / cap at 10, read warn at 15 / cap at 30 (+15 per scout batch).
{
  const g = new DesignGuard(policy);
  for (const t of ["grep", "find", "ls", "codemode", "background_task"]) {
    const res = g.onToolCall(t, {});
    assert.equal(res?.block, true);
    assert.match(res.reason, /subagent\(\{ workflow: "parallel"/);
  }
  for (let i = 1; i <= 10; i++) {
    assert.equal(g.onToolCall("bash", { command: "rg foo" }), undefined);
    const warn = g.onToolResult({ toolName: "bash", input: { command: "rg foo" } });
    if (i === 6) assert.match(warn, /Warning: 6\/10/);
    else assert.equal(warn, undefined);
  }
  const blockedShell = g.onToolCall("bash", { command: "rg bar" });
  assert.equal(blockedShell?.block, true);
  assert.match(blockedShell.reason, /subagent\(\{ workflow: "parallel"/);
  // Uncapped commands still pass even after 10 search calls.
  assert.equal(g.onToolCall("bash", { command: "uvx vantage-check docs/a.md" }), undefined);
  assert.equal(g.onToolCall("bash", { command: "git commit -m \"ok\"" }), undefined);
  // Worktree integration stays uncapped after 10 search calls.
  assert.equal(g.onToolCall("bash", { command: "git merge --no-edit origin/main" }), undefined);
  assert.equal(g.onToolCall("bash", { command: "git rebase --continue" }), undefined);

  for (let i = 1; i <= 30; i++) {
    assert.equal(g.onToolCall("read", { path: "f" }), undefined);
    const warn = g.onToolResult({ toolName: "read", input: { path: "f" } });
    if (i === 15) assert.match(warn, /Warning: 15\/30/);
    else assert.equal(warn, undefined);
  }
  assert.equal(g.onToolCall("read", { path: "f" })?.block, true);
  // Completed scout batch grants +15 reads.
  g.onToolResult({ toolName: "subagent", input: { workflow: "parallel", args: { tasks: [{ agent: "scout", task: "x" }] } }, content: [{ type: "text", text: "found" }] });
  assert.equal(g.currentReadCap(), 45);
  assert.equal(g.onToolCall("read", { path: "f" }), undefined);
}

// Scout failure after one retry on fallback chain unlocks parent read and bash.
{
  let unlocked = false;
  const g = new DesignGuard(policy, () => { unlocked = true; });
  for (let i = 0; i < 10; i++) g.onToolResult({ toolName: "bash", input: { command: "rg x" } });
  for (let i = 0; i < 30; i++) g.onToolResult({ toolName: "read", input: { path: "x" } });
  assert.equal(g.onToolCall("bash", { command: "rg y" })?.block, true);
  assert.equal(g.onToolCall("read", { path: "y" })?.block, true);

  // 1st failure: asks to retry on fallback chain.
  const first = g.onToolResult({ toolName: "subagent", input: { agent: "scout", task: "q" }, isError: true, content: [{ type: "text", text: "timed out after 300s" }] });
  assert.match(first, /Retry once/);
  assert.equal(unlocked, false);

  // 2nd failure (empty output after retry): unlocks read and bash.
  const second = g.onToolResult({ toolName: "subagent", input: { agent: "scout", task: "q" }, isError: false, content: [{ type: "text", text: "   " }] });
  assert.match(second, /scout_fallback: true/);
  assert.equal(unlocked, true);
  assert.equal(g.onToolCall("bash", { command: "rg y" }), undefined);
  assert.equal(g.onToolCall("read", { path: "y" }), undefined);
}
`
	nodeCmd := exec.Command("node", "--experimental-strip-types", "--input-type=module", "-e", script)
	if out, err := nodeCmd.CombinedOutput(); err != nil {
		t.Fatalf("design-guard.ts tests failed: %v\n%s", err, out)
	}
}

func TestClaudeAdapterDesignGuardFlags(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
	if err != nil {
		t.Fatal(err)
	}
	tillrRunBin := ensureTillrRunBin(t)

	lane, worktree := stagePolicyLane(t, false)
	if err := os.WriteFile(filepath.Join(lane, "subagent-policy.json"), []byte(stagedDesignGuardPolicy), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(lane, "bin")
	argv := filepath.Join(lane, "argv.txt")
	writeExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\ncat >/dev/null\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$STUB_ARGV\"\n")
	durable := filepath.Join(lane, "durable")
	if err := os.MkdirAll(durable, 0o755); err != nil {
		t.Fatal(err)
	}

	resumePrompt := filepath.Join(lane, "claude-resume-prompt.md")
	if err := os.WriteFile(resumePrompt, []byte("continue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(adapter, "--backend", "claude", "--model", "m", "--effort", "medium", "--account", "subscription", "--session-id", "claude-desk-1", "--", "--settings", `{"hooks":{"PreToolUse":[{"matcher":"UserPromptSubmit","hooks":[{"type":"command","command":"user-hook"}]}]}}`)
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(),
		"TILLR_RESUME_PROMPT_FILE="+resumePrompt,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB_ARGV="+argv,
		"TILLR_RUN_BIN="+tillrRunBin,
		"YOLO_DURABLE_DIR="+durable,
		"TILLR_SESSION_MODE=resume",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"--resume\nclaude-desk-1",
		"--disallowedTools\ncodemode,background_task",
		"--settings\n" + filepath.Join(durable, "claude-guard-settings.json"),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("claude design argv lacks %q:\n%s", want, got)
		}
	}
	if gotCount := strings.Count(got, "--settings\n"); gotCount != 1 {
		t.Fatalf("expected exactly one --settings argument, got %d:\n%s", gotCount, got)
	}
	settingsRaw, err := os.ReadFile(filepath.Join(durable, "claude-guard-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settingsRaw), `"CLAUDE_CODE_USE_BEDROCK"`) ||
		!strings.Contains(string(settingsRaw), "user-hook") ||
		!strings.Contains(string(settingsRaw), "claude-design-guard pre-tool-use") ||
		!strings.Contains(string(settingsRaw), "claude-design-guard post-tool-use") {
		t.Fatalf("claude-guard-settings.json missing hooks:\n%s", settingsRaw)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
