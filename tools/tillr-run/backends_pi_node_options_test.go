package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiAdapterGuardsEmptySubagentSettingsAndNodeOptions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	for _, empty := range []bool{false, true} {
		name := "valid-settings"
		if empty {
			name = "empty-settings"
		}
		t.Run(name, func(t *testing.T) {
			lane, worktree := stagePolicyLane(t, true)
			bin := filepath.Join(lane, "bin")
			argv := filepath.Join(lane, "argv.txt")
			envLog := filepath.Join(lane, "node-options.txt")
			writeExecutable(t, filepath.Join(bin, "node"), `#!/bin/sh
printf 'node:%s\n' "${NODE_OPTIONS-}" >> "$STUB_OPTIONS"
case "$2" in
    *'process.stdout.write(JSON.stringify(settings))'*)
        [ "$STUB_EMPTY_SETTINGS" != 1 ] || exit 0 ;;
esac
exec "$REAL_NODE" "$@"
`)
			writeExecutable(t, filepath.Join(bin, "pi"), `#!/bin/sh
cat >/dev/null
printf 'pi:%s\n' "${NODE_OPTIONS-}" >> "$STUB_OPTIONS"
printf '%s\n' "$@" > "$STUB_ARGV"
`)
			agentDir := filepath.Join(lane, "agent")
			if err := os.MkdirAll(agentDir, 0o755); err != nil {
				t.Fatal(err)
			}
			emptyValue := "0"
			if empty {
				emptyValue = "1"
			}
			cmd := exec.Command(adapter, "--backend", "pi", "--model", "m", "--effort", "medium")
			cmd.Dir = worktree
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"REAL_NODE="+node, "STUB_ARGV="+argv, "STUB_OPTIONS="+envLog,
				"STUB_EMPTY_SETTINGS="+emptyValue, "NODE_OPTIONS=--inspect=127.0.0.1:0",
				"PI_CODING_AGENT_DIR="+agentDir, "TILLR_SHARE_DIR="+filepath.Join(lane, "none"))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("adapter: %v\n%s", err, out)
			}
			raw, err := os.ReadFile(argv)
			if err != nil {
				t.Fatal(err)
			}
			got := string(raw)
			if empty {
				if strings.Contains(got, "--subagents-model-settings") {
					t.Errorf("empty settings must not become a CLI flag:\n%s", got)
				}
			} else if !strings.Contains(got, "--subagents-model-settings\n{\"version\":1") {
				t.Errorf("valid settings missing from argv:\n%s", got)
			}
			envs, err := os.ReadFile(envLog)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(envs), "--inspect") || strings.Contains(string(out), "Debugger listening") {
				t.Errorf("adapter inherited Node debugger options:\n%s\n%s", envs, out)
			}
			if !strings.Contains(string(envs), "node:\n") || !strings.Contains(string(envs), "pi:\n") {
				t.Errorf("missing sanitized node/pi launches:\n%s", envs)
			}
		})
	}
}
