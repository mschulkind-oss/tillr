package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestPiAdapterUnsetsInheritedSubagentChildEnv verifies that inherited Pi subagent-child
// markers are scrubbed before launching pi (in standard run-pi, run-pi --probe, and
// pi-harness.sh --exec --), so pi-subagents registers --subagents-model-settings and
// allows subagent spawning for the worker.
func TestPiAdapterUnsetsInheritedSubagentChildEnv(t *testing.T) {
	inheritedVars := []string{
		"PI_SUBAGENT_CHILD=1",
		"PI_SUBAGENT_PARENT_SESSION=parent-session-123",
		"PI_SUBAGENT_RUNNER_PID=99999",
		"PI_SUBAGENTS_HERDR_BRIDGE=1",
	}
	forbiddenKeys := []string{
		"PI_SUBAGENT_CHILD=",
		"PI_SUBAGENT_PARENT_SESSION=",
		"PI_SUBAGENT_RUNNER_PID=",
		"PI_SUBAGENTS_HERDR_BRIDGE=",
	}

	assertScrubbed := func(t *testing.T, envFile string) {
		t.Helper()
		raw, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatalf("read stub env %s: %v", envFile, err)
		}
		lines := strings.Split(string(raw), "\n")
		for _, line := range lines {
			for _, prefix := range forbiddenKeys {
				if strings.HasPrefix(line, prefix) {
					t.Fatalf("pi environment still carries inherited %q:\n%s", line, string(raw))
				}
			}
		}
	}

	t.Run("run-pi", func(t *testing.T) {
		adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
		if err != nil {
			t.Fatal(err)
		}
		base := scratch(t, "subagent-env-run")
		binDir := filepath.Join(base, "bin")
		envLog := filepath.Join(base, "env.txt")
		writeExecutable(t, filepath.Join(binDir, "pi"), "#!/bin/sh\ncat >/dev/null\nenv > \"$STUB_ENV\"\n")
		worktree := filepath.Join(base, "lane", "worktree")
		if err := os.MkdirAll(worktree, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "lane", "brief.md"), []byte(filledBrief(t, worktree)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "lane", "brace-literals"), []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "lane", "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "lane", "ending-capability"), []byte("footer\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(adapter, "--backend", "pi", "--model", "m", "--effort", "medium")
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"STUB_ENV="+envLog,
			"TILLR_NON_LANDING=1",
		)
		cmd.Env = append(cmd.Env, inheritedVars...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run-pi failed: %v\n%s", err, out)
		}
		assertScrubbed(t, envLog)
	})

	t.Run("run-pi-probe", func(t *testing.T) {
		adapter, err := filepath.Abs(filepath.Join("backends", "pi", "run-pi"))
		if err != nil {
			t.Fatal(err)
		}
		base := scratch(t, "subagent-env-probe")
		binDir := filepath.Join(base, "bin")
		agentDir := filepath.Join(base, "agent")
		if err := os.MkdirAll(filepath.Join(agentDir, "extensions"), 0o755); err != nil {
			t.Fatal(err)
		}
		envLog := filepath.Join(base, "env.txt")
		writeExecutable(t, filepath.Join(binDir, "pi"), `#!/bin/sh
env > "$STUB_ENV"
printf '{"type":"turn_end","message":{"role":"assistant","stopReason":"stop"}}\n'
printf '{"type":"agent_end","messages":[{"role":"assistant","stopReason":"stop"}]}\n'
`)
		workDir := filepath.Join(base, "repo")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(adapter, "--probe", "--backend", "pi", "--model", "anthropic/test", "--effort", "low", "--timeout", "15")
		cmd.Dir = workDir
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TILLR_RUN_BIN="+ensureTillrRunBin(t),
			"PI_CODING_AGENT_DIR="+agentDir,
			"TILLR_NON_LANDING=1",
			"STUB_ENV="+envLog,
		)
		cmd.Env = append(cmd.Env, inheritedVars...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run-pi --probe failed: %v\n%s", err, out)
		}
		assertScrubbed(t, envLog)
	})

	t.Run("pi-harness-exec", func(t *testing.T) {
		harness, err := filepath.Abs(filepath.Join("backends", "pi", "pi-harness.sh"))
		if err != nil {
			t.Fatal(err)
		}
		base := scratch(t, "subagent-env-exec")
		binDir := filepath.Join(base, "bin")
		envLog := filepath.Join(base, "env.txt")
		writeExecutable(t, filepath.Join(binDir, "pi"), "#!/bin/sh\nenv > \"$STUB_ENV\"\n")
		workDir := filepath.Join(base, "repo")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(harness, "--exec", "--", "--version")
		cmd.Dir = workDir
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"TILLR_NON_LANDING=1",
			"STUB_ENV="+envLog,
		)
		cmd.Env = append(cmd.Env, inheritedVars...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pi-harness.sh --exec failed: %v\n%s", err, out)
		}
		assertScrubbed(t, envLog)
	})
}
