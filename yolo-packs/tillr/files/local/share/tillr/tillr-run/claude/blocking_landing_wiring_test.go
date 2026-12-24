package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Tests for the call-blocks wiring of the landing CLI: `--blocking` on `mcp`, `prepare`,
// and `pre-tool-use`. The default (non-blocking) behavior is asserted alongside each case.

func TestBlockingFlagIsRejectedWhenMalformedOrWithoutScratchDir(t *testing.T) {
	t.Setenv("YOLO_DURABLE_DIR", "")
	var stdin, stdout, stderr bytes.Buffer
	if code := RunLanding([]string{"mcp", "--blocking=yes", "--durable", t.TempDir()}, &stdin, &stdout, &stderr); code != 2 {
		t.Fatalf("--blocking=yes exit = %d, want 2 (stderr %q)", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := RunLanding([]string{"mcp", "--blocking"}, &stdin, &stdout, &stderr); code != 2 {
		t.Fatalf("mcp --blocking without a scratch dir exit = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "scratch directory") {
		t.Fatalf("stderr = %q, want the missing scratch directory refusal", stderr.String())
	}
}

func TestPrepareBlockingAddsFlagToMCPServerAndHooks(t *testing.T) {
	durable := t.TempDir()
	paths, err := prepare(durable, "basebase", "", "", true)
	if err != nil {
		t.Fatalf("prepare blocking: %v", err)
	}
	mcpRaw, err := os.ReadFile(paths["claude-mcp.json"])
	if err != nil {
		t.Fatal(err)
	}
	var mcpDoc map[string]any
	if err := json.Unmarshal(mcpRaw, &mcpDoc); err != nil {
		t.Fatal(err)
	}
	mcpArgs := mcpDoc["mcpServers"].(map[string]any)[serverName].(map[string]any)["args"].([]any)
	if !reflect.DeepEqual(mcpArgs[1:], []any{"mcp", "--durable", durable, "--blocking", "--base", "basebase"}) {
		t.Fatalf("blocking mcp args = %v, want the mcp subcommand with --durable, --blocking and --base", mcpArgs)
	}
	settingsRaw, err := os.ReadFile(paths["claude-settings.json"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settingsRaw), "--blocking") {
		t.Fatalf("blocking PreToolUse hook lacks --blocking: %s", settingsRaw)
	}

	defaultPaths, err := prepare(t.TempDir(), "basebase", "", "", false)
	if err != nil {
		t.Fatalf("prepare default: %v", err)
	}
	defaultMCP, err := os.ReadFile(defaultPaths["claude-mcp.json"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(defaultMCP), "--blocking") {
		t.Fatalf("default mcp config must not carry --blocking: %s", defaultMCP)
	}
	defaultSettings, err := os.ReadFile(defaultPaths["claude-settings.json"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(defaultSettings), "--blocking") {
		t.Fatalf("default settings must not carry --blocking: %s", defaultSettings)
	}
}

func TestBlockingPreToolUseDeniesOtherToolsOnlyWhileOfferIsOpen(t *testing.T) {
	f := newLandingFixture(t)
	offer := map[string]any{"call_id": "toolu_open", "tool": "land"}
	raw, err := json.Marshal(offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.durable, LandingOfferFile), raw, 0644); err != nil {
		t.Fatal(err)
	}
	if d, _ := f.pre("Edit", "toolu_edit_open", nil, "--blocking"); d != "deny" {
		t.Fatalf("Edit while a blocking offer is open: decision %q, want deny", d)
	}

	answer, err := json.Marshal(map[string]any{"call_id": "toolu_open", "text": "refused: land again after the fix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.durable, LandingAnswerFile), answer, 0644); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"Edit", "Bash", "Read"} {
		if d, reason := f.pre(tool, "toolu_after_"+tool, nil, "--blocking"); d != "" {
			t.Fatalf("%s after the answer was written: decision %q (%s), want silent pass-through", tool, d, reason)
		}
	}
	for _, name := range []string{LandingOfferFile, LandingAnswerFile} {
		if _, err := os.Stat(filepath.Join(f.durable, name)); err != nil {
			t.Fatalf("non-ending pre-tool-use changed %s: %v", name, err)
		}
	}
}

func TestBlockingPreToolUsePassesEndingToolsThroughWithoutOffer(t *testing.T) {
	f := newLandingFixture(t)
	for _, tool := range []string{landTool, obstacleTool, noChangeTool, surfaceWorkTool} {
		event := map[string]any{
			"tool_name":       tool,
			"tool_use_id":     "toolu_blocking",
			"tool_input":      map[string]any{},
			"cwd":             f.repo,
			"transcript_path": f.transcript,
		}
		code, stdout, stderr := f.call("pre-tool-use", event, "--blocking")
		if code != 0 || strings.TrimSpace(stdout) != "" {
			t.Fatalf("%s under --blocking: exit %d stdout %q stderr %q, want silent pass-through", tool, code, stdout, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(f.durable, "landing-offer.json")); !os.IsNotExist(err) {
		t.Fatalf("--blocking pre-tool-use wrote landing-offer.json, stat err = %v", err)
	}
}

func TestDefaultPreToolUseStillDefersEndingToolWithOffer(t *testing.T) {
	f := newLandingFixture(t)
	finding := map[string]any{"cause": "sibling fix", "evidence": "go test passed", "why_no_change": "already green"}
	if d, _ := f.pre(noChangeTool, "nc-default", finding, "--allow-no-change"); d != "defer" {
		t.Fatalf("default mode no_change: got %q, want defer", d)
	}
	if offer := f.offer(); offer["tool"] != "no_change" {
		t.Fatalf("default mode offer = %#v, want the no_change offer", offer)
	}
}

// runClaudeAdapterStaged runs backends/claude/run-claude in a staged lane whose ending
// capability is staged, with stub `claude` and `tillr-run` binaries. It returns the argv the
// stub harness received and the argv the stub tillr-run received (one line per argument, with
// a blank line between invocations), plus the scratch durable directory.
func runClaudeAdapterStaged(t *testing.T, staged string, env ...string) (harnessArgv, runArgv string, durable string) {
	t.Helper()
	harnessArgv, runArgv, durable, out, err := runClaudeAdapterStagedResult(t, staged, nil, env...)
	if err != nil {
		t.Fatalf("run-claude: %v\n%s", err, out)
	}
	return harnessArgv, runArgv, durable
}

// runClaudeAdapterStagedResult is runClaudeAdapterStaged without the failure check: it returns
// the adapter's combined output and exit error, for runs that must refuse. Each durableFiles
// entry is written into the scratch durable directory before the run.
func runClaudeAdapterStagedResult(t *testing.T, staged string, durableFiles map[string]string, env ...string) (harnessArgv, runArgv string, durable string, out []byte, runErr error) {
	t.Helper()
	adapter, err := filepath.Abs(filepath.Join("..", "backends", "claude", "run-claude"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	worktree := filepath.Join(dir, "worktree")
	durable = filepath.Join(dir, "durable")
	for _, d := range []string{bin, worktree, durable} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range durableFiles {
		if err := os.WriteFile(filepath.Join(durable, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	brief := strings.Join([]string{
		"# Brief",
		"",
		"- **Target:** " + worktree + " (lane worktree)",
		"",
		"Do the work.",
		"",
	}, "\n")
	lane := map[string]string{
		"brief.md": brief, "brief-kind": "bespoke\n", "base_sha": "basebase\n", "brace-literals": "0\n",
		"session-id": "12345678-1234-1234-1234-123456789abc\n", "ending-capability": staged + "\n",
	}
	for name, body := range lane {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	harnessArgv = filepath.Join(dir, "harness-argv")
	runArgv = filepath.Join(dir, "run-argv")
	stubs := map[string]string{
		"claude":    "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STUB_HARNESS_ARGV\"\ncat >/dev/null\n",
		"tillr-run": "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$STUB_RUN_ARGV\"\necho >> \"$STUB_RUN_ARGV\"\n",
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(adapter, "--backend", "claude", "--model", "fixture-model", "--effort", "medium",
		"--brief", filepath.Join(dir, "brief.md"))
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TILLR_RUN_BIN="+filepath.Join(bin, "tillr-run"),
		"YOLO_DURABLE_DIR="+durable,
		"TILLR_SESSION_MODE=new", "TILLR_RESUME_PROMPT_FILE=", "TILLR_READ_ONLY_GROUP=", "TILLR_PAUSE_REQUEST=",
		"TILLR_CALL_BLOCKS=",
		"STUB_HARNESS_ARGV="+harnessArgv, "STUB_RUN_ARGV="+runArgv,
	)
	cmd.Env = append(cmd.Env, env...)
	out, runErr = cmd.CombinedOutput()
	return harnessArgv, runArgv, durable, out, runErr
}

func readStubFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

func TestRunClaudeCallBlocksEnvLaunchesBlockingServer(t *testing.T) {
	harness, run, durable := runClaudeAdapterStaged(t, "call-suspends", "TILLR_CALL_BLOCKS=1")
	if args := readStubFile(t, harness); !strings.Contains(args, "--mcp-config\n"+durable+"/claude-mcp.json\n") {
		t.Fatalf("call-blocks run lacks the landing MCP config:\n%s", args)
	}
	if prep := readStubFile(t, run); !strings.Contains(prep, "claude-landing\nprepare\n") || !strings.Contains(prep, "--blocking\n") {
		t.Fatalf("call-blocks run did not prepare with --blocking:\n%s", prep)
	}
	if got := readStubFile(t, filepath.Join(durable, "ending-capability")); got != "call-blocks\n" {
		t.Fatalf("durable ending-capability = %q, want call-blocks", got)
	}
	if _, err := os.Stat(filepath.Join(durable, "ending-capability.txt")); !os.IsNotExist(err) {
		t.Fatalf("call-blocks wrote ending-capability.txt, stat err = %v", err)
	}
}

func TestRunClaudeCallBlocksUnsetOrZeroKeepsCallSuspends(t *testing.T) {
	for _, env := range []string{"", "TILLR_CALL_BLOCKS=0"} {
		var extra []string
		if env != "" {
			extra = append(extra, env)
		}
		harness, run, durable := runClaudeAdapterStaged(t, "call-suspends", extra...)
		if args := readStubFile(t, harness); !strings.Contains(args, "--mcp-config\n") {
			t.Fatalf("%q: call-suspends run lacks the landing MCP config:\n%s", env, args)
		}
		if strings.Contains(readStubFile(t, run), "--blocking") {
			t.Fatalf("%q: call-suspends prepare carried --blocking", env)
		}
		if _, err := os.Stat(filepath.Join(durable, "ending-capability")); !os.IsNotExist(err) {
			t.Fatalf("%q: call-suspends wrote a durable ending-capability, stat err = %v", env, err)
		}
	}
}

func TestRunClaudeCallBlocksNeverHijacksFooterRun(t *testing.T) {
	harness, run, durable := runClaudeAdapterStaged(t, "footer", "TILLR_CALL_BLOCKS=1")
	if args := readStubFile(t, harness); strings.Contains(args, "--mcp-config") || strings.Contains(args, "claude-settings.json") {
		t.Fatalf("footer run under TILLR_CALL_BLOCKS=1 got delivery flags:\n%s", args)
	}
	if prep := readStubFile(t, run); prep != "" {
		t.Fatalf("footer run under TILLR_CALL_BLOCKS=1 invoked tillr-run:\n%s", prep)
	}
	if _, err := os.Stat(filepath.Join(durable, "ending-capability")); !os.IsNotExist(err) {
		t.Fatalf("footer run wrote a durable ending-capability, stat err = %v", err)
	}
}

// TestRunClaudeStagedCallBlocksWithoutEnvAttachesBlockingWiring proves that a lane staged
// call-blocks gets the blocking landing wiring even when TILLR_CALL_BLOCKS is unset.
func TestRunClaudeStagedCallBlocksWithoutEnvAttachesBlockingWiring(t *testing.T) {
	harness, run, durable := runClaudeAdapterStaged(t, "call-blocks", "TILLR_CALL_BLOCKS=")
	if args := readStubFile(t, harness); !strings.Contains(args, "--mcp-config\n"+durable+"/claude-mcp.json\n") || !strings.Contains(args, "--settings\n"+durable+"/claude-settings.json\n") {
		t.Fatalf("call-blocks lane lacks the landing MCP config and settings:\n%s", args)
	}
	if prep := readStubFile(t, run); !strings.Contains(prep, "claude-landing\nprepare\n") || !strings.Contains(prep, "--blocking\n") {
		t.Fatalf("call-blocks lane did not prepare with --blocking:\n%s", prep)
	}
}

// TestRunClaudeStagedCallBlocksRefusesPromptlessResumeWithLeftoverAnswer proves that a
// call-blocks lane refuses a promptless resume when a leftover landing-answer.json is present,
// even with TILLR_CALL_BLOCKS unset, and never starts the harness.
func TestRunClaudeStagedCallBlocksRefusesPromptlessResumeWithLeftoverAnswer(t *testing.T) {
	harness, run, durable, out, err := runClaudeAdapterStagedResult(t, "call-blocks",
		map[string]string{"landing-answer.json": "{\"call_id\":\"toolu_old\",\"text\":\"stale\"}\n"},
		"TILLR_CALL_BLOCKS=", "TILLR_SESSION_MODE=resume")
	if err == nil {
		t.Fatalf("call-blocks promptless resume with a leftover answer ran, want a refusal:\n%s", out)
	}
	if !strings.Contains(string(out), "resume mode requires TILLR_RESUME_PROMPT_FILE") {
		t.Fatalf("refusal = %q, want the resume prompt refusal", out)
	}
	if args := readStubFile(t, harness); args != "" {
		t.Fatalf("refused resume started the harness:\n%s", args)
	}
	if prep := readStubFile(t, run); prep != "" {
		t.Fatalf("refused resume invoked tillr-run:\n%s", prep)
	}
	if _, err := os.Stat(filepath.Join(durable, "landing-answer.json")); err != nil {
		t.Fatalf("refused resume changed the leftover landing-answer.json: %v", err)
	}
}
