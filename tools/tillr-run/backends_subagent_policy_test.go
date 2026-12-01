package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const stagedSubagentPolicy = `{
  "version": 1,
  "seat": "design",
  "allowed_agents": ["scout", "researcher", "evidence-auditor"],
  "max_concurrency": 4,
  "timeout_ms": 300000,
  "agents": {
    "scout": {"backend": "s", "adapter": "pi", "model": "v/small", "effort": "low", "fallbacks": [{"backend": "c", "adapter": "claude", "model": "tiny", "effort": "low"}]},
    "researcher": {"backend": "s", "adapter": "pi", "model": "v/small", "effort": "low"},
    "evidence-auditor": {"backend": "s", "adapter": "pi", "model": "v/small", "effort": "low"}
  }
}
`

// stagePolicyLane lays out a lane directory with a staged brief, base sha and policy.
func stagePolicyLane(t *testing.T, policy bool) (lane, worktree string) {
	t.Helper()
	lane = scratch(t, "subagent-policy")
	worktree = filepath.Join(lane, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"brief.md":       filledBrief(t, worktree+" (lane worktree)"),
		"base_sha":       "0000000000000000000000000000000000000000\n",
		"brace-literals": "0\n",
	}
	if policy {
		files["subagent-policy.json"] = stagedSubagentPolicy
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(lane, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return lane, worktree
}

func TestPiAdapterSubagentPolicyAndDesignSkills(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	for _, withPolicy := range []bool{true, false} {
		lane, worktree := stagePolicyLane(t, withPolicy)
		bin := filepath.Join(lane, "bin")
		argv := filepath.Join(lane, "argv.txt")
		writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\ncat >/dev/null\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$STUB_ARGV\"\n")
		agentDir := filepath.Join(lane, "agent")
		for _, skill := range []string{"design-doc", "vantage-docs"} { // tillr-designs is absent on purpose
			dir := filepath.Join(agentDir, "skills", skill)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+skill+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		settings := filepath.Join(agentDir, "settings.json")
		if err := os.WriteFile(settings, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, pkg := range []string{"pi-subagents", "pi-background-tasks"} {
			if err := os.MkdirAll(filepath.Join(agentDir, "yolo-patched", pkg), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		scratchDir := filepath.Join(lane, "scratch")
		if err := os.MkdirAll(scratchDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(adapter, "--backend", "pi", "--model", "m", "--effort", "medium")
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_ARGV="+argv,
			"PI_CODING_AGENT_DIR="+agentDir, "YOLO_DURABLE_DIR="+scratchDir, "TILLR_SHARE_DIR="+filepath.Join(lane, "none"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("adapter: %v %s", err, out)
		}
		raw, err := os.ReadFile(argv)
		if err != nil {
			t.Fatal(err)
		}
		got := string(raw)
		after, _ := os.ReadFile(settings)
		if string(after) != "{}\n" {
			t.Fatalf("settings.json mutated: %s", after)
		}
		if !withPolicy {
			if strings.Contains(got, "--subagents-model-settings") || strings.Contains(got, "--skill") {
				t.Fatalf("no policy staged, yet argv carries policy flags:\n%s", got)
			}
			continue
		}
		for _, want := range []string{"--no-skills", "--subagents-model-settings", `"strict":true`, `"v/small"`} {
			if !strings.Contains(got, want) {
				t.Errorf("argv lacks %q:\n%s", want, got)
			}
		}
		if strings.Contains(got, `"tiny"`) {
			t.Errorf("argv names a non-pi route:\n%s", got)
		}
		// The adapter picks the agent directory itself, so which skills exist is the
		// host's; every --skill it passes must name a file that is there.
		lines := strings.Split(got, "\n")
		for i, line := range lines {
			if line != "--skill" {
				continue
			}
			if _, err := os.Stat(lines[i+1]); err != nil || !strings.HasSuffix(lines[i+1], "/SKILL.md") {
				t.Errorf("--skill names %q: %v", lines[i+1], err)
			}
		}
		full, err := os.ReadFile(filepath.Join(lane, "scratch", "subagent-run-settings.json"))
		if err != nil || !strings.Contains(string(full), `"allowedAgents"`) {
			t.Errorf("run-scoped settings: %q %v", full, err)
		}
	}
}

func TestClaudeAdapterTranslatesSubagentPolicyToAgents(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
	if err != nil {
		t.Fatal(err)
	}
	lane, worktree := stagePolicyLane(t, true)
	bin := filepath.Join(lane, "bin")
	argv := filepath.Join(lane, "argv.txt")
	writeExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\ncat >/dev/null\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$STUB_ARGV\"\n")
	cmd := exec.Command(adapter, "--backend", "claude", "--model", "m", "--effort", "medium")
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_ARGV="+argv)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{"--agents", `"scout"`, `"researcher"`, `"evidence-auditor"`, `"model":"tiny"`, `"tools":["Read","Grep","Glob"]`} {
		if !strings.Contains(got, want) {
			t.Errorf("argv lacks %q:\n%s", want, got)
		}
	}
	for _, banned := range []string{`"worker"`, `"oracle"`, `"designer"`, "Write", "Bash"} {
		if strings.Contains(got, banned) {
			t.Errorf("argv names %s:\n%s", banned, got)
		}
	}
}
