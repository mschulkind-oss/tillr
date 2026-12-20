package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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
		"brief.md":          filledBrief(t, worktree+" (lane worktree)"),
		"base_sha":          "0000000000000000000000000000000000000000\n",
		"brace-literals":    "0\n",
		"ending-capability": "footer\n",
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
		var settingsArg string
		for i, line := range lines {
			if line == "--subagents-model-settings" && i+1 < len(lines) {
				settingsArg = lines[i+1]
			}
			if line != "--skill" {
				continue
			}
			if _, err := os.Stat(lines[i+1]); err != nil || !strings.HasSuffix(lines[i+1], "/SKILL.md") {
				t.Errorf("--skill names %q: %v", lines[i+1], err)
			}
		}
		assertSessionModelSettingsV1(t, settingsArg,
			map[string]string{"scout": "v/small", "researcher": "v/small", "evidence-auditor": "v/small"},
			map[string]string{"scout": "low", "researcher": "low", "evidence-auditor": "low"},
			[]string{"v/small"},
		)
		full, err := os.ReadFile(filepath.Join(lane, "scratch", "subagent-run-settings.json"))
		if err != nil || !strings.Contains(string(full), `"allowedAgents"`) {
			t.Errorf("run-scoped settings: %q %v", full, err)
		}
	}
}

type sessionModelSettingsV1 struct {
	Version         int               `json:"version"`
	DefaultProvider *string           `json:"defaultProvider"`
	DefaultModel    *string           `json:"defaultModel"`
	Roles           map[string]string `json:"roles"`
	Thinking        map[string]string `json:"thinking,omitempty"`
	ModelScope      struct {
		Enforce bool     `json:"enforce"`
		Strict  bool     `json:"strict"`
		Allow   []string `json:"allow"`
		Agents  map[string]struct {
			Enforce bool     `json:"enforce"`
			Strict  bool     `json:"strict"`
			Allow   []string `json:"allow"`
		} `json:"agents"`
	} `json:"modelScope"`
}

func assertSessionModelSettingsV1(t *testing.T, raw string, wantRoles, wantThinking map[string]string, wantAllow []string) {
	t.Helper()
	if raw == "" {
		t.Fatal("missing --subagents-model-settings value")
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		t.Fatalf("decode settings keys: %v\nraw=%s", err, raw)
	}
	if _, has := keys["agentOverrides"]; has {
		t.Fatalf("unexpected legacy agentOverrides key in %s", raw)
	}
	for _, req := range []string{"version", "defaultProvider", "defaultModel", "roles", "modelScope"} {
		if _, has := keys[req]; !has {
			t.Fatalf("missing required key %q in %s", req, raw)
		}
	}
	if string(keys["defaultProvider"]) != "null" || string(keys["defaultModel"]) != "null" {
		t.Fatalf("expected null defaultProvider and defaultModel, got %s / %s", keys["defaultProvider"], keys["defaultModel"])
	}
	if len(wantThinking) == 0 {
		if _, has := keys["thinking"]; has {
			t.Fatalf("unexpected thinking key when no role has effort: %s", raw)
		}
	}
	var got sessionModelSettingsV1
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode SessionModelSettingsV1: %v\nraw=%s", err, raw)
	}
	if got.Version != 1 || got.DefaultProvider != nil || got.DefaultModel != nil {
		t.Fatalf("unexpected header: %+v", got)
	}
	if !reflect.DeepEqual(got.Roles, wantRoles) {
		t.Errorf("roles = %#v, want %#v", got.Roles, wantRoles)
	}
	if len(wantThinking) > 0 && !reflect.DeepEqual(got.Thinking, wantThinking) {
		t.Errorf("thinking = %#v, want %#v", got.Thinking, wantThinking)
	}
	if !got.ModelScope.Enforce || !got.ModelScope.Strict || !reflect.DeepEqual(got.ModelScope.Allow, wantAllow) {
		t.Errorf("modelScope = %+v, want enforce=true strict=true allow=%v", got.ModelScope, wantAllow)
	}
	for role, model := range wantRoles {
		agent, ok := got.ModelScope.Agents[role]
		if !ok || !agent.Enforce || !agent.Strict {
			t.Errorf("modelScope.agents[%q] = %+v, want enforce=true strict=true", role, agent)
			continue
		}
		found := false
		for _, allowed := range agent.Allow {
			if allowed == model {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("modelScope.agents[%q].allow = %v, missing pinned model %q", role, agent.Allow, model)
		}
	}
}

func TestPiAdapterSubagentModelSettingsV1WithoutEffortOrWithDuplicates(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	lane, worktree := stagePolicyLane(t, false)
	policy := `{
  "version": 1,
  "seat": "design",
  "allowed_agents": ["scout"],
  "max_concurrency": 2,
  "timeout_ms": 60000,
  "agents": {
    "scout": {"backend": "s", "adapter": "pi", "model": "v/small", "fallbacks": [{"backend": "s2", "adapter": "pi", "model": "v/small"}, {"backend": "s3", "adapter": "pi", "model": "v/alt"}]}
  }
}
`
	if err := os.WriteFile(filepath.Join(lane, "subagent-policy.json"), []byte(policy), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(lane, "bin")
	argv := filepath.Join(lane, "argv.txt")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\ncat >/dev/null\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$STUB_ARGV\"\n")
	agentDir := filepath.Join(lane, "agent")
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte("{}\n"), 0o644); err != nil {
		// ensure dir exists first
		_ = os.MkdirAll(agentDir, 0o755)
		if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, pkg := range []string{"pi-subagents", "pi-background-tasks"} {
		if err := os.MkdirAll(filepath.Join(agentDir, "yolo-patched", pkg), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(adapter, "--backend", "pi", "--model", "m", "--effort", "medium")
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_ARGV="+argv,
		"PI_CODING_AGENT_DIR="+agentDir, "TILLR_SHARE_DIR="+filepath.Join(lane, "none"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	var settingsArg string
	for i, line := range lines {
		if line == "--subagents-model-settings" && i+1 < len(lines) {
			settingsArg = lines[i+1]
			break
		}
	}
	assertSessionModelSettingsV1(t, settingsArg,
		map[string]string{"scout": "v/small"},
		nil,
		[]string{"v/small", "v/alt"},
	)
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
	for _, want := range []string{"--agents", `"scout"`, `"model":"tiny"`, `"tools":["Read","Grep","Glob"]`} {
		if !strings.Contains(got, want) {
			t.Errorf("argv lacks %q:\n%s", want, got)
		}
	}
	for _, banned := range []string{`"researcher"`, `"evidence-auditor"`, `"worker"`, `"oracle"`, `"designer"`, "Write", "Bash"} {
		if strings.Contains(got, banned) {
			t.Errorf("argv names %s:\n%s", banned, got)
		}
	}
}

// A role with no Claude route must not be registered: an --agents definition without a
// model would let Claude choose the model. The omission is logged on stderr.
func TestClaudeAdapterOmitsRolesWithoutClaudeRoute(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
	if err != nil {
		t.Fatal(err)
	}
	lane, worktree := stagePolicyLane(t, false)
	policy := `{
  "version": 1,
  "seat": "design",
  "allowed_agents": ["scout"],
  "max_concurrency": 4,
  "timeout_ms": 300000,
  "agents": {
    "scout": {"backend": "s", "adapter": "pi", "model": "v/small", "effort": "low"}
  }
}
`
	if err := os.WriteFile(filepath.Join(lane, "subagent-policy.json"), []byte(policy), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(lane, "bin")
	argv := filepath.Join(lane, "argv.txt")
	writeExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\ncat >/dev/null\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > \"$STUB_ARGV\"\n")
	cmd := exec.Command(adapter, "--backend", "claude", "--model", "m", "--effort", "medium")
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_ARGV="+argv)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Contains(got, "--agents") || strings.Contains(got, `"scout"`) {
		t.Fatalf("unpinned read-only agent registered without a claude route:\n%s", got)
	}
	if !strings.Contains(string(out), "omitting read-only agent scout") {
		t.Errorf("omission not logged: %s", out)
	}
}
