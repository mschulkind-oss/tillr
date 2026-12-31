package main_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdaptersProbeMode(t *testing.T) {
	t.Run("pi", func(t *testing.T) {
		adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
		if err != nil {
			t.Fatal(err)
		}
		base := scratch(t, "probe-pi")
		binDir := filepath.Join(base, "bin")
		agentDir := filepath.Join(base, "agent")
		if err := os.MkdirAll(filepath.Join(agentDir, "extensions"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agentDir, "extensions", "provider.ts"), []byte("// provider\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(agentDir, "extensions", "steering-timer.ts"), []byte("// skip\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		argvFile := filepath.Join(base, "argv.txt")
		sessionFile := filepath.Join(base, "agent", "sessions", "--probe-work--", "probe-session.jsonl")
		writeExecutable(t, filepath.Join(binDir, "pi"), `#!/bin/sh
if [ "${1:-}" = "--features" ]; then
  printf '["parked-tool-calls"]\n'
  exit 0
fi
printf '%s\n' "$@" > "$PROBE_ARGV"
sessionless=0
for arg in "$@"; do
  [ "$arg" = "--no-session" ] && sessionless=1
done
if [ "$sessionless" -eq 0 ]; then
  mkdir -p "$(dirname "$PROBE_SESSION_FILE")"
  printf '{"type":"session","id":"probe-session"}\n{"type":"message","message":{"role":"assistant","usage":{"input":3,"output":1,"totalTokens":4}}}\n' > "$PROBE_SESSION_FILE"
fi
if [ "$PROBE_FAIL" = "1" ]; then
  printf '%s\n' "$PROBE_ERROR_EVENT"
  exit 0
fi
printf '{"type":"turn_end","message":{"role":"assistant","stopReason":"stop"}}\n'
printf '{"type":"agent_end","messages":[{"role":"assistant","stopReason":"stop"}]}\n'
`)
		workDir := filepath.Join(base, "repo")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}

		runPi := func(failMode string) (string, error) {
			cmd := exec.Command(adapter, "--probe", "--backend", "pi", "--model", "anthropic/test", "--effort", "low", "--timeout", "15")
			cmd.Dir = workDir
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"TILLR_RUN_BIN="+ensureTillrRunBin(t),
				"PI_CODING_AGENT_DIR="+agentDir,
				"TILLR_NON_LANDING=1",
				"PROBE_ARGV="+argvFile,
				"PROBE_SESSION_FILE="+sessionFile,
				"PROBE_FAIL="+failMode,
				"PROBE_ERROR_EVENT="+assistantTurn("message_end", "error", providerRefusal, ""),
			)
			out, err := cmd.CombinedOutput()
			return string(out), err
		}

		if out, err := runPi("0"); err != nil {
			t.Fatalf("run-pi --probe failed: %v\n%s", err, out)
		}
		argvBytes, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatal(err)
		}
		argvText := string(argvBytes)
		for _, forbidden := range []string{"--no-session", "--session", "--session-id"} {
			if strings.Contains(argvText, forbidden) {
				t.Fatalf("run-pi --probe must persist a fresh session; found %q in argv:\n%s", forbidden, argvText)
			}
		}
		for _, want := range []string{"--no-tools", "--no-skills", "--no-context-files", "--no-mcp", "--no-extensions", "provider.ts"} {
			if !strings.Contains(argvText, want) {
				t.Fatalf("run-pi --probe missing %q in argv:\n%s", want, argvText)
			}
		}
		persisted, err := os.ReadFile(sessionFile)
		if err != nil {
			t.Fatalf("run-pi --probe did not persist discoverable session evidence: %v", err)
		}
		if !strings.Contains(string(persisted), `"usage"`) {
			t.Fatalf("run-pi --probe session has no usage evidence: %s", persisted)
		}
		if strings.Contains(argvText, "steering-timer.ts") {
			t.Fatalf("run-pi --probe should exclude steering-timer.ts:\n%s", argvText)
		}
		if out, err := runPi("1"); err == nil || !strings.Contains(out, "pi probe error: "+providerRefusal) {
			t.Fatalf("run-pi --probe did not reject zero-exit provider error with its diagnostic: %v\n%s", err, out)
		}
	})

	t.Run("claude", func(t *testing.T) {
		adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
		if err != nil {
			t.Fatal(err)
		}
		base := scratch(t, "probe-claude")
		binDir := filepath.Join(base, "bin")
		argvFile := filepath.Join(base, "argv.txt")
		writeExecutable(t, filepath.Join(binDir, "claude"), `#!/bin/sh
printf '%s\n' "$@" > "$PROBE_ARGV"
if [ -n "${CLAUDE_CODE_USE_BEDROCK:-}" ]; then
  echo "bedrock should be unset in subscription mode" >&2
  exit 1
fi
if [ "$PROBE_FAIL" = "1" ]; then
  printf '{"type":"result","subtype":"success","is_error":true,"result":"API Error: 401"}\n'
  exit 0
fi
printf '{"type":"system","subtype":"init"}\n{"type":"result","subtype":"success","is_error":false,"result":"ok"}\n'
`)
		workDir := filepath.Join(base, "repo")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}

		runClaude := func(failMode string) (string, error) {
			cmd := exec.Command(adapter, "--probe", "--backend", "claude", "--model", "sonnet", "--effort", "medium", "--account", "subscription", "--", "--mcp-config", "/tmp/mcp.json", "--settings", "/tmp/s.json")
			cmd.Dir = workDir
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"TILLR_RUN_BIN="+ensureTillrRunBin(t),
				"CLAUDE_CODE_USE_BEDROCK=1",
				"PROBE_ARGV="+argvFile,
				"PROBE_FAIL="+failMode,
			)
			out, err := cmd.CombinedOutput()
			return string(out), err
		}

		if out, err := runClaude("0"); err != nil {
			t.Fatalf("run-claude --probe failed: %v\n%s", err, out)
		}
		argvBytes, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatal(err)
		}
		argvText := string(argvBytes)
		for _, want := range []string{"--no-session-persistence", "--tools", "--max-turns", "--strict-mcp-config", "/tmp/s.json"} {
			if !strings.Contains(argvText, want) {
				t.Fatalf("run-claude --probe missing %q in argv:\n%s", want, argvText)
			}
		}
		if strings.Contains(argvText, "--mcp-config") {
			t.Fatalf("run-claude --probe should strip --mcp-config:\n%s", argvText)
		}
		if out, err := runClaude("1"); err == nil {
			t.Fatalf("run-claude --probe accepted zero-exit error envelope:\n%s", out)
		}
	})

	t.Run("agy", func(t *testing.T) {
		adapter, err := filepath.Abs(filepath.Join("backends", "agy", "run-agy"))
		if err != nil {
			t.Fatal(err)
		}
		base := scratch(t, "probe-agy")
		binDir := filepath.Join(base, "bin")
		writeExecutable(t, filepath.Join(binDir, "agy"), `#!/bin/sh
if [ "$PROBE_FAIL" = "1" ]; then
  printf '{"status":"SUCCESS","response":"","usage":{"input_tokens":0,"output_tokens":0}}\n'
  exit 0
fi
printf '{"status":"SUCCESS","response":"ok","usage":{"input_tokens":3,"output_tokens":1}}\n'
`)
		workDir := filepath.Join(base, "repo")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}

		runAgy := func(failMode string) (string, error) {
			cmd := exec.Command(adapter, "--probe", "--backend", "agy", "--model", "gemini-flash-low")
			cmd.Dir = workDir
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"TILLR_RUN_BIN="+ensureTillrRunBin(t),
				"PROBE_FAIL="+failMode,
			)
			out, err := cmd.CombinedOutput()
			return string(out), err
		}

		if out, err := runAgy("0"); err != nil {
			t.Fatalf("run-agy --probe failed: %v\n%s", err, out)
		}
		if out, err := runAgy("1"); err == nil {
			t.Fatalf("run-agy --probe accepted empty timeout envelope:\n%s", out)
		}
	})

	t.Run("muse", func(t *testing.T) {
		adapter, err := filepath.Abs(filepath.Join("backends", "muse", "run-muse"))
		if err != nil {
			t.Fatal(err)
		}
		base := scratch(t, "probe-muse")
		binDir := filepath.Join(base, "bin")
		argvFile := filepath.Join(base, "argv.txt")
		writeExecutable(t, filepath.Join(binDir, "muse"), `#!/bin/sh
if [ "$1" = "model-profile" ]; then
  exit 0
fi
printf '%s\n' "$@" > "$PROBE_ARGV"
if [ "$PROBE_FAIL" = "1" ]; then
  printf '{"payload_type":"run.terminal.failed","payload":{"kind":"run_terminal","terminal":"failed","reason":"down"}}\n'
  exit 0
fi
printf '{"payload_type":"run.terminal.completed","payload":{"kind":"run_terminal","terminal":"completed","reason":null}}\n'
`)
		workDir := filepath.Join(base, "repo")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}

		runMuse := func(failMode string) (string, error) {
			cmd := exec.Command(adapter, "--probe", "--backend", "muse", "--model", "muse-model", "--effort", "medium")
			cmd.Dir = workDir
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"TILLR_RUN_BIN="+ensureTillrRunBin(t),
				"PROBE_ARGV="+argvFile,
				"PROBE_FAIL="+failMode,
			)
			out, err := cmd.CombinedOutput()
			return string(out), err
		}

		if out, err := runMuse("0"); err != nil {
			t.Fatalf("run-muse --probe failed: %v\n%s", err, out)
		}
		argvBytes, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(argvBytes), "--session-id") {
			t.Fatalf("run-muse --probe should be sessionless:\n%s", string(argvBytes))
		}
		if out, err := runMuse("1"); err == nil {
			t.Fatalf("run-muse --probe accepted run.terminal.failed:\n%s", out)
		}
	})

	t.Run("native", func(t *testing.T) {
		adapter, err := filepath.Abs(filepath.Join("backends", "native", "run-native"))
		if err != nil {
			t.Fatal(err)
		}
		failMode := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if tools, ok := req["tools"].([]any); ok && len(tools) > 0 {
				http.Error(w, "tools must be disabled in probe mode", http.StatusBadRequest)
				return
			}
			if failMode {
				http.Error(w, "upstream 503", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			raw, _ := json.Marshal(map[string]any{
				"type": "response",
				"response": map[string]any{
					"id":          "msg-1",
					"model":       "native-test",
					"stop_reason": "end_turn",
					"content":     []map[string]any{{"type": "text", "text": "ok"}},
					"usage":       map[string]any{"input": 5, "output": 1},
				},
			})
			_, _ = w.Write([]byte("data: " + string(raw) + "\n\n"))
		}))
		defer srv.Close()

		workDir := scratch(t, "probe-native")
		binPath := ensureTillrRunBin(t)
		cmd := exec.Command(adapter, "--probe", "--backend", "native", "--model", "native-test", "--timeout", "10")
		cmd.Dir = workDir
		cmd.Env = append(os.Environ(), "TILLR_RUN_BIN="+binPath, "TILLR_NATIVE_MOCK_URL="+srv.URL)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run-native --probe failed: %v\n%s", err, out)
		}

		failMode = true
		cmdFail := exec.Command(adapter, "--probe", "--backend", "native", "--model", "native-test", "--timeout", "10")
		cmdFail.Dir = workDir
		cmdFail.Env = append(os.Environ(), "TILLR_RUN_BIN="+binPath, "TILLR_NATIVE_MOCK_URL="+srv.URL)
		if out, err := cmdFail.CombinedOutput(); err == nil {
			t.Fatalf("run-native --probe succeeded on HTTP 503:\n%s", out)
		}
	})
}
