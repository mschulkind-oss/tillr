package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tillrrun "github.com/mschulkind-oss/tillr-run/run"
)

func TestRunClaudeBreakerMechanicFinishNode(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
	if err != nil {
		t.Fatal(err)
	}
	lane := t.TempDir()
	worktree, durable, bin := filepath.Join(lane, "worktree"), filepath.Join(lane, "durable"), filepath.Join(lane, "bin")
	for _, dir := range []string{worktree, durable} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{
		"brief.md": strings.Replace(filledBrief(t, worktree), "## Report shape", "## Finishing", 1), "base_sha": strings.Repeat("0", 40) + "\n",
		"brace-literals": "0\n", "ending-capability": "call-suspends\n",
	} {
		if err := os.WriteFile(filepath.Join(lane, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	argvPath := filepath.Join(lane, "claude-argv")
	writeExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CLAUDE_ARGV\"\ncat >/dev/null\n")
	runBin := ensureTillrRunBin(t)
	env := testEnv([]string{"TILLR_READ_ONLY_GROUP", "TILLR_SEAT_BASH_ENV", "BASH_ENV", "TILLR_PAUSE_REQUEST", "TILLR_RUN_ID", "TILLR_SUBAGENT_POLICY"},
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "TILLR_RUN_BIN="+runBin,
		"TILLR_NON_LANDING=1", "CLAUDE_ARGV="+argvPath, "YOLO_DURABLE_DIR="+durable, "TILLR_ACCESS=read_only", "TILLR_SEAT=mechanic",
		`TILLR_NODE_ENDING_CONTRACT={"kind":"mechanic","required_tools":["finish_node","obstacle"],"max_nudges":2}`)
	invoke := func(input, binary string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, args...)
		cmd.Dir, cmd.Env, cmd.Stdin = worktree, env, strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", binary, args, err, out)
		}
		return string(out)
	}
	invoke("", adapter, "--backend", "claude", "--model", "fixture", "--effort", "medium", "--brief", filepath.Join(lane, "brief.md"))
	raw, err := os.ReadFile(argvPath)
	if err != nil {
		t.Fatal(err)
	}
	_, configArg, ok := strings.Cut(string(raw), "\n--mcp-config\n")
	if !ok {
		t.Fatalf("Claude mechanic did not receive an MCP config:\n%s", raw)
	}
	configPath, _, _ := strings.Cut(configArg, "\n")
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	server, ok := config.MCPServers["tillr"]
	if !ok {
		t.Fatalf("missing tillr MCP server in %s", raw)
	}
	list := invoke(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n", server.Command, server.Args...)
	var listed struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if err := json.Unmarshal([]byte(list), &listed); err != nil {
		t.Fatalf("tools/list: %v: %s", err, list)
	}
	if tools := listed.Result.Tools; len(tools) != 1 || tools[0].Name != "finish_node" {
		t.Fatalf("Claude mechanic tools = %+v, want only mcp__tillr__finish_node", tools)
	}
	if out := invoke("{}", runBin, "claude-landing", "ending-stop", "--durable", durable); !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("Stop before finish_node did not block: %q", out)
	}
	const verdict = `{"verdict":"retry_with_brief","diagnosis":"Inspect the saved refusal before retrying."}`
	summary, err := json.Marshal(verdict)
	if err != nil {
		t.Fatal(err)
	}
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"finish_node","arguments":{"summary":` + string(summary) + `}}}`
	if out := invoke(call+"\n", server.Command, server.Args...); !strings.Contains(out, "Node finished:") {
		t.Fatalf("finish_node was not accepted: %s", out)
	}
	if out := invoke("{}", runBin, "claude-landing", "ending-stop", "--durable", durable); out != "" {
		t.Fatalf("Stop after finish_node did not allow exit: %q", out)
	}
	code := 0
	ending := tillrrun.ResolveStatedEnding(tillrrun.StatedEndingInput{Backend: "claude", DurableDir: durable, State: tillrrun.StateExited, ExitCode: &code})
	if ending == nil || ending.Cause != "pass" || ending.Source != tillrrun.MechanicFinishSource || ending.Evidence != verdict {
		t.Fatalf("normalized mechanic ending = %+v", ending)
	}
	if got, err := tillrrun.DecodeMechanicVerdict(ending.Evidence); err != nil || got.Verdict != "retry_with_brief" {
		t.Fatalf("decode mechanic verdict = %+v, %v", got, err)
	}
}
