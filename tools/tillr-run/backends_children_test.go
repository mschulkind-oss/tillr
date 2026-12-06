package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiAdapterScopesChildDiscoveryAndBriefNamesProgress(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	base := scratch(t, "children-env")
	bin := filepath.Join(base, "bin")
	envLog := filepath.Join(base, "env.txt")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\ncat >/dev/null\nenv > \"$STUB_ENV\"\n")
	worktree := filepath.Join(base, "lane", "worktree")
	if err = os.MkdirAll(worktree, 0755); err != nil {
		t.Fatal(err)
	}
	brief := filledBrief(t, worktree)
	if !strings.Contains(brief, "TILLR_PROGRESS_FILE") || !strings.Contains(brief, "run.progress") || !strings.Contains(brief, "claimed") {
		t.Fatalf("brief does not tell worker how to claim criteria")
	}
	if err = os.WriteFile(filepath.Join(base, "lane", "brief.md"), []byte(brief), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(base, "lane", "brace-literals"), []byte("0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(base, "lane", "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(base, "lane", "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(base, "recorded")
	root := filepath.Join(base, "pi-subagents")
	cmd := exec.Command(adapter, "--backend", "pi", "--model", "m", "--effort", "medium")
	cmd.Dir = worktree
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_ENV="+envLog, "PI_SUBAGENTS_TEMP_ROOT=parent-runtime", "TILLR_CHILD_SESSIONS_ROOT="+root, "TILLR_CHILD_SESSIONS_MARKER="+marker)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	raw, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "PI_SUBAGENTS_TEMP_ROOT="+root+"\n") {
		t.Fatalf("child runtime is not run scoped: %s", raw)
	}
	raw, err = os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "pi-subagents-v1\n" {
		t.Fatalf("marker: %s", raw)
	}
}

// The Claude adapter names where Claude Code keeps this run's subagent transcripts and
// records the claude-subagents-v1 marker, only when it has a session to name.
func TestClaudeAdapterRecordsSubagentDiscovery(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
	if err != nil {
		t.Fatal(err)
	}
	for _, withSession := range []bool{true, false} {
		base := scratch(t, "claude-children")
		bin := filepath.Join(base, "bin")
		writeExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\ncat >/dev/null\n")
		worktree := filepath.Join(base, "worktree")
		if err = os.MkdirAll(worktree, 0755); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(base, "brief.md"), []byte(filledBrief(t, worktree)), 0644); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(base, "brace-literals"), []byte("0\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(base, "ending-capability"), []byte("footer\n"), 0644); err != nil {
			t.Fatal(err)
		}
		const session = "12345678-1234-1234-1234-123456789abc"
		if withSession {
			if err = os.WriteFile(filepath.Join(base, "session-id"), []byte(session+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		marker := filepath.Join(base, "recorded")
		root := filepath.Join(base, "pi-subagents")
		cmd := exec.Command(adapter, "--backend", "claude", "--model", "m", "--effort", "medium")
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "CLAUDE_CONFIG_DIR="+filepath.Join(base, "cfg"), "TILLR_CHILD_SESSIONS_ROOT="+root, "TILLR_CHILD_SESSIONS_MARKER="+marker)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("adapter: %v %s", err, out)
		}
		raw, err := os.ReadFile(marker)
		if !withSession {
			if err == nil {
				t.Fatalf("a run with no session id recorded children: %s", raw)
			}
			continue
		}
		if err != nil || string(raw) != "claude-subagents-v1\n" {
			t.Fatalf("marker: %q %v", raw, err)
		}
		raw, err = os.ReadFile(filepath.Join(root, "claude-session"))
		if want := filepath.Join(base, "cfg", "projects") + "\n" + session + "\n"; err != nil || string(raw) != want {
			t.Fatalf("claude-session = %q (%v), want %q", raw, err, want)
		}
	}
}
