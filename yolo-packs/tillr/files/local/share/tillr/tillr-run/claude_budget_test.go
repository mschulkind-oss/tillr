package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestClaudeMaxTurnsForwarding(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "claude", "run-claude"))
	if err != nil {
		t.Fatal(err)
	}
	dir := scratch(t, "claude-max-turns")
	bin := filepath.Join(dir, "bin")
	argvLog := filepath.Join(dir, "argv")
	writeExecutable(t, filepath.Join(bin, "claude"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STUB_ARGV\"\ncat >/dev/null\n")
	worktree := filepath.Join(dir, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	brief := filledBrief(t, worktree)
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const session = "12345678-1234-1234-1234-123456789abc"
	if err := os.WriteFile(filepath.Join(dir, "session-id"), []byte(session+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		envVal   string
		wantFlag bool
		wantVal  string
	}{
		{name: "positive", envVal: "7", wantFlag: true, wantVal: "7"},
		{name: "unset", envVal: "", wantFlag: false},
		{name: "zero", envVal: "0", wantFlag: false},
		{name: "non-numeric", envVal: "abc", wantFlag: false},
		{name: "negative", envVal: "-3", wantFlag: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(argvLog)
			cmd := exec.Command(adapter, "--backend", "claude", "--model", "fixture-model", "--effort", "medium")
			cmd.Dir = worktree
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"STUB_ARGV="+argvLog,
				"TILLR_MAX_TURNS="+tc.envVal,
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("adapter: %v\n%s", err, out)
			}
			raw, err := os.ReadFile(argvLog)
			if err != nil {
				t.Fatal(err)
			}
			args := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
			idx := slices.Index(args, "--max-turns")
			if tc.wantFlag {
				if idx < 0 || idx+1 >= len(args) || args[idx+1] != tc.wantVal {
					t.Fatalf("argv=%q, want --max-turns %s", args, tc.wantVal)
				}
			} else if idx >= 0 {
				t.Fatalf("argv=%q unexpectedly contained --max-turns for TILLR_MAX_TURNS=%q", args, tc.envVal)
			}
		})
	}
}
