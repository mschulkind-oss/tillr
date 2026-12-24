package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// effectiveClaudeSettings returns the settings the harness would use: it honors only the
// last `--settings` in its argument list, so any earlier one is lost.
func effectiveClaudeSettings(t *testing.T, argv string) map[string]any {
	t.Helper()
	words := strings.Split(strings.TrimSuffix(argv, "\n"), "\n")
	spec := ""
	for i, word := range words {
		if word == "--settings" && i+1 < len(words) {
			spec = words[i+1]
		}
	}
	if spec == "" {
		t.Fatalf("the harness got no --settings:\n%s", argv)
	}
	raw := []byte(spec)
	if !strings.HasPrefix(spec, "{") {
		raw = []byte(readFile(t, spec))
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("settings %q: %v", spec, err)
	}
	return settings
}

// A watcher the `watchers` plugin arms (CI after a push, for one) holds a headless session
// open after its final result, so every way the adapter launches the harness turns the
// plugin off without losing the settings that launch already carried.
func TestClaudeRunsDisableTheWatchersPlugin(t *testing.T) {
	for _, tc := range []struct {
		name       string
		capability string
		args       []string
		env        []string
		hook       string
	}{
		{name: "footer", capability: "footer"},
		{name: "footer with a policy row's settings", capability: "footer", args: []string{"--account", "subscription", "--", "--settings", `{"env":{"CUSTOM_FLAG":"yes"}}`}},
		{name: "landing call", capability: "call-suspends", args: []string{"--", "--settings", `{"env":{"CUSTOM_FLAG":"yes"}}`}, hook: "Stop"},
		{name: "node ending", capability: "footer", args: []string{"--account", "subscription", "--", `--settings={"env":{"CUSTOM_FLAG":"yes"}}`},
			env: []string{`TILLR_NODE_ENDING_CONTRACT={"kind":"verdict","required_tools":["verdict"]}`}, hook: "Stop"},
		{name: "probe", capability: "footer", args: []string{"--probe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter, dir, worktree, durable, bin := stageClaudeLane(t)
			if tc.capability == "footer" {
				for name, body := range map[string]string{"ending-capability": "footer\n", "brief.md": filledBrief(t, worktree)} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			writeExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STUB_ARGV\"\ncat >/dev/null\nprintf '%s\\n' '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}'\n")
			argv := filepath.Join(dir, "argv")
			cmd := exec.Command(adapter, append([]string{"--backend", "claude-build", "--model", "fixture-model", "--effort", "medium"}, tc.args...)...)
			cmd.Dir = worktree
			cmd.Env = append(os.Environ(), "PATH="+withTillrRunPath(t, bin), "TILLR_RUN_BIN="+ensureTillrRunBin(t), "YOLO_DURABLE_DIR="+durable,
				"TILLR_SESSION_MODE=new", "TILLR_RESUME_PROMPT_FILE=", "TILLR_READ_ONLY_GROUP=", "TILLR_PAUSE_REQUEST=", "TILLR_NODE_ENDING_CONTRACT=", "STUB_ARGV="+argv)
			cmd.Env = append(cmd.Env, tc.env...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("adapter: %v %s", err, out)
			}
			settings := effectiveClaudeSettings(t, readFile(t, argv))
			plugins, _ := settings["enabledPlugins"].(map[string]any)
			if enabled, ok := plugins["watchers@inline"].(bool); !ok || enabled {
				t.Fatalf("the watchers plugin is not disabled: %v", settings)
			}
			env, _ := settings["env"].(map[string]any)
			words := strings.Join(tc.args, " ")
			if strings.Contains(words, "CUSTOM_FLAG") && env["CUSTOM_FLAG"] != "yes" {
				t.Fatalf("the policy row's settings were lost: %v", settings)
			}
			if _, ok := env["CLAUDE_CODE_USE_BEDROCK"]; strings.Contains(words, "subscription") && !ok {
				t.Fatalf("the subscription override was lost: %v", settings)
			}
			if hooks, _ := settings["hooks"].(map[string]any); tc.hook != "" && hooks[tc.hook] == nil {
				t.Fatalf("the %s hook was lost: %v", tc.hook, settings)
			}
		})
	}
}
