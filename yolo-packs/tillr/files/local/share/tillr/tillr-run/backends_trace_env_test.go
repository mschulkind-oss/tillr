package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testEnv(unset []string, overrides ...string) []string {
	drop := make(map[string]bool, len(unset)+len(overrides))
	for _, k := range unset {
		drop[k] = true
	}
	overrideKeys := make(map[string]bool, len(overrides))
	for _, kv := range overrides {
		if k, _, ok := strings.Cut(kv, "="); ok {
			overrideKeys[k] = true
		}
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || drop[k] || overrideKeys[k] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, overrides...)
}

// TestNoRunAdapterExportsOrInheritsGitTrace2 pins the owner ruling of 2026-11-17: git trace2
// recording is removed. A run's environment is inherited by every test suite the run starts,
// so a GIT_TRACE2_* variable there recorded 918k git commands for one run. The shell-command
// seam (BASH_ENV) stays, and the case proves the recording branch ran, so the absence is
// not just the branch being skipped.
func TestNoRunAdapterExportsOrInheritsGitTrace2(t *testing.T) {
	cases := []struct {
		name, adapter, harness string
		args                   []string
		stub                   string
	}{
		{"pi", filepath.Join("backends", "pi", "run-pi"), "pi",
			[]string{"--backend", "pi", "--model", "m", "--effort", "medium"}, "cat >/dev/null\nenv > \"$STUB_ENV\"\n"},
		{"claude", filepath.Join("backends", "claude", "run-claude"), "claude",
			[]string{"--backend", "claude", "--model", "m", "--effort", "medium"}, "env > \"$STUB_ENV\"\n"},
		{"agy", filepath.Join("backends", "agy", "run-agy"), "agy",
			[]string{"--backend", "agy", "--model", "m"}, "cat >/dev/null\nenv > \"$STUB_ENV\"\n"},
		{"muse", filepath.Join("backends", "muse", "run-muse"), "muse",
			[]string{"--backend", "muse", "--model", "m", "--effort", "medium"}, "if [ \"${1:-}\" = model-profile ]; then exit 0; fi\nenv > \"$STUB_ENV\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter, err := filepath.Abs(tc.adapter)
			if err != nil {
				t.Fatal(err)
			}
			base := scratch(t, "trace2-env-"+tc.name)
			bin := filepath.Join(base, "bin")
			envLog := filepath.Join(base, "env.txt")
			writeExecutable(t, filepath.Join(bin, tc.harness), "#!/bin/sh\n"+tc.stub)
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
			traceDir := filepath.Join(base, "trace")
			cmd := exec.Command(adapter, tc.args...)
			cmd.Dir = worktree
			cmd.Env = testEnv(
				[]string{"TILLR_SEAT_BASH_ENV", "TILLR_REPO_ROOT", "BASH_ENV"},
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"STUB_ENV="+envLog,
				"TILLR_RUN_ID=run-trace2-env",
				"TILLR_TRACE_DIR="+traceDir,
				// What the loop's own environment might still carry from before the ruling.
				"GIT_TRACE2_EVENT="+filepath.Join(base, "inherited.jsonl"),
				"GIT_TRACE2_PARENT_SID=inherited",
				"GIT_TRACE2=1",
				"GIT_TRACE2_PERF=1",
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the adapter failed: %v: %s", err, out)
			}
			raw, err := os.ReadFile(envLog)
			if err != nil {
				t.Fatalf("the harness stub recorded no environment: %v", err)
			}
			env := string(raw)
			if !strings.Contains(env, "BASH_ENV=") {
				t.Fatalf("the shell-command seam was not exported, so this case proves nothing:\n%s", env)
			}
			for _, line := range strings.Split(env, "\n") {
				if strings.HasPrefix(line, "GIT_TRACE2") {
					t.Fatalf("the run's environment carries %q", line)
				}
			}
		})
	}
}

// TestNonLandingAdaptersNeverRunGitRevParseOrWriteEnclosingRepo verifies that when
// TILLR_NON_LANDING=1 is set, run-pi and run-claude (plus pi-agent-dir.sh and
// pi-harness.sh) never invoke `git rev-parse` to discover an enclosing repository
// and never write into an enclosing repository's .tillr/loop.
func TestNonLandingAdaptersNeverRunGitRevParseOrWriteEnclosingRepo(t *testing.T) {
	cases := []struct {
		name, adapter, harness string
		args                   []string
		stub                   string
	}{
		{"pi", filepath.Join("backends", "pi", "run-pi"), "pi",
			[]string{"--backend", "pi", "--model", "m", "--effort", "medium"}, "cat >/dev/null\nenv > \"$STUB_ENV\"\n"},
		{"claude", filepath.Join("backends", "claude", "run-claude"), "claude",
			[]string{"--backend", "claude", "--model", "m", "--effort", "medium"}, "env > \"$STUB_ENV\"\n"},
		{"agy", filepath.Join("backends", "agy", "run-agy"), "agy",
			[]string{"--backend", "agy", "--model", "m"}, "cat >/dev/null\nenv > \"$STUB_ENV\"\n"},
		{"muse", filepath.Join("backends", "muse", "run-muse"), "muse",
			[]string{"--backend", "muse", "--model", "m", "--effort", "medium"}, "if [ \"${1:-}\" = model-profile ]; then exit 0; fi\nenv > \"$STUB_ENV\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter, err := filepath.Abs(tc.adapter)
			if err != nil {
				t.Fatal(err)
			}
			outer := scratch(t, "nonlanding-outer-"+tc.name)
			if out, err := exec.Command("git", "init", "-q", outer).CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			outerTillr := filepath.Join(outer, ".tillr")
			if err := os.MkdirAll(outerTillr, 0o755); err != nil {
				t.Fatal(err)
			}
			plainRoot := filepath.Join(outer, "sub", "plain")
			workDir := filepath.Join(plainRoot, ".tillr", "lanes", "lane-1", "work")
			if err := os.MkdirAll(workDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(plainRoot, ".tillr", "lanes", "lane-1", "brief.md"), []byte(filledBrief(t, workDir)), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(plainRoot, ".tillr", "lanes", "lane-1", "brace-literals"), []byte("0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(plainRoot, ".tillr", "lanes", "lane-1", "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(plainRoot, ".tillr", "lanes", "lane-1", "ending-capability"), []byte("footer\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			bin := filepath.Join(scratch(t, "nonlanding-bin-"+tc.name), "bin")
			envLog := filepath.Join(plainRoot, "env.txt")
			gitLog := filepath.Join(plainRoot, "git-calls.log")
			writeExecutable(t, filepath.Join(bin, tc.harness), "#!/bin/sh\n"+tc.stub)
			writeExecutable(t, filepath.Join(bin, "git"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \""+gitLog+"\"\nexit 99\n")

			traceDir := filepath.Join(plainRoot, ".tillr", "loop", "run-nonlanding-1")
			cmd := exec.Command(adapter, tc.args...)
			cmd.Dir = workDir
			cmd.Env = testEnv(
				[]string{"TILLR_SEAT_BASH_ENV", "BASH_ENV"},
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"STUB_ENV="+envLog,
				"TILLR_RUN_ID=run-nonlanding-1",
				"TILLR_NON_LANDING=1",
				"TILLR_TRACE_DIR="+traceDir,
				"TILLR_REPO_ROOT="+plainRoot,
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("adapter failed: %v: %s", err, out)
			}
			if calls, err := os.ReadFile(gitLog); err == nil && strings.TrimSpace(string(calls)) != "" {
				t.Fatalf("git was invoked on non-landing path:\n%s", calls)
			}
			if _, err := os.Stat(filepath.Join(outerTillr, "loop")); !os.IsNotExist(err) {
				t.Fatalf("enclosing repo .tillr/loop was created or modified: err=%v", err)
			}
			raw, err := os.ReadFile(envLog)
			if err != nil {
				t.Fatalf("harness stub wrote no env: %v", err)
			}
			if !strings.Contains(string(raw), "TILLR_TRACE_DIR="+traceDir) {
				t.Fatalf("expected TILLR_TRACE_DIR=%s in env:\n%s", traceDir, raw)
			}
		})
	}
}

// TestAgyAndMuseRecordProcExecViaBashEnv verifies that fake agy and muse harnesses
// receive TILLR_TRACE_DIR and BASH_ENV (pointing to bash-shim.sh) and that a
// non-interactive bash command spawned by each records a proc.exec row in proc-exec.jsonl.
func TestAgyAndMuseRecordProcExecViaBashEnv(t *testing.T) {
	cases := []struct {
		name, adapter, harness string
		args                   []string
		stub                   string
	}{
		{
			"agy",
			filepath.Join("backends", "agy", "run-agy"),
			"agy",
			[]string{"--backend", "agy", "--model", "m"},
			"cat >/dev/null\nenv > \"$STUB_ENV\"\nbash -c 'env echo shim-agy >/dev/null'\n",
		},
		{
			"muse",
			filepath.Join("backends", "muse", "run-muse"),
			"muse",
			[]string{"--backend", "muse", "--model", "m", "--effort", "medium"},
			"if [ \"${1:-}\" = model-profile ]; then exit 0; fi\nenv > \"$STUB_ENV\"\nbash -c 'env echo shim-muse >/dev/null'\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter, err := filepath.Abs(tc.adapter)
			if err != nil {
				t.Fatal(err)
			}
			base := scratch(t, "shim-exec-"+tc.name)
			bin := filepath.Join(base, "bin")
			envLog := filepath.Join(base, "env.txt")
			writeExecutable(t, filepath.Join(bin, tc.harness), "#!/bin/sh\n"+tc.stub)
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

			traceDir := filepath.Join(base, "trace")
			cmd := exec.Command(adapter, tc.args...)
			cmd.Dir = worktree
			cmd.Env = testEnv(
				[]string{"TILLR_SEAT_BASH_ENV", "TILLR_REPO_ROOT", "BASH_ENV"},
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"STUB_ENV="+envLog,
				"TILLR_RUN_ID=run-shim-"+tc.name,
				"TILLR_TRACE_DIR="+traceDir,
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the adapter failed: %v: %s", err, out)
			}

			rawEnv, err := os.ReadFile(envLog)
			if err != nil {
				t.Fatalf("the harness stub recorded no environment: %v", err)
			}
			env := string(rawEnv)
			if !strings.Contains(env, "TILLR_TRACE_DIR="+traceDir) {
				t.Fatalf("expected TILLR_TRACE_DIR=%s in env:\n%s", traceDir, env)
			}
			if !strings.Contains(env, "BASH_ENV=") || !strings.Contains(env, "bash-shim.sh") {
				t.Fatalf("expected BASH_ENV pointing to bash-shim.sh in env:\n%s", env)
			}

			procExecPath := filepath.Join(traceDir, "proc-exec.jsonl")
			rawTrace, err := os.ReadFile(procExecPath)
			if err != nil {
				t.Fatalf("reading proc-exec.jsonl: %v", err)
			}
			lines := strings.Split(strings.TrimSpace(string(rawTrace)), "\n")
			if len(lines) == 0 || lines[0] == "" {
				t.Fatalf("expected at least one proc.exec row in %s, got empty file", procExecPath)
			}
			found := false
			for _, line := range lines {
				var row map[string]any
				if err := json.Unmarshal([]byte(line), &row); err != nil {
					t.Fatalf("invalid JSON in proc-exec.jsonl (%q): %v", line, err)
				}
				if row["kind"] == "proc.exec" {
					found = true
				}
			}
			if !found {
				t.Fatalf("no proc.exec event found in %s:\n%s", procExecPath, rawTrace)
			}
		})
	}
}

func TestRunAdaptersExportBoardDrainMarkers(t *testing.T) {
	cases := []struct {
		name, adapter, harness string
		args                   []string
		stub                   string
	}{
		{"pi", filepath.Join("backends", "pi", "run-pi"), "pi",
			[]string{"--backend", "pi", "--model", "m", "--effort", "medium"}, "cat >/dev/null\nenv > \"$STUB_ENV\"\n"},
		{"claude", filepath.Join("backends", "claude", "run-claude"), "claude",
			[]string{"--backend", "claude", "--model", "m", "--effort", "medium"}, "env > \"$STUB_ENV\"\n"},
		{"agy", filepath.Join("backends", "agy", "run-agy"), "agy",
			[]string{"--backend", "agy", "--model", "m"}, "cat >/dev/null\nenv > \"$STUB_ENV\"\n"},
		{"muse", filepath.Join("backends", "muse", "run-muse"), "muse",
			[]string{"--backend", "muse", "--model", "m", "--effort", "medium"}, "if [ \"${1:-}\" = model-profile ]; then exit 0; fi\nenv > \"$STUB_ENV\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter, err := filepath.Abs(tc.adapter)
			if err != nil {
				t.Fatal(err)
			}
			base := scratch(t, "board-drain-markers-"+tc.name)
			bin := filepath.Join(base, "bin")
			envLog := filepath.Join(base, "env.txt")
			writeExecutable(t, filepath.Join(bin, tc.harness), "#!/bin/sh\n"+tc.stub)
			laneDir := filepath.Join(base, "lane")
			worktree := filepath.Join(laneDir, "worktree")
			if err := os.MkdirAll(worktree, 0o755); err != nil {
				t.Fatal(err)
			}
			briefPath := filepath.Join(laneDir, "brief.md")
			if err := os.WriteFile(briefPath, []byte(filledBrief(t, worktree)), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(laneDir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(laneDir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(laneDir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(adapter, tc.args...)
			cmd.Dir = worktree
			cmd.Env = testEnv(
				[]string{"BOARD_DRAIN_BRIEF", "BOARD_DRAIN_RUN", "BOARD_DRAIN_SESSION", "TILLR_SEAT_BASH_ENV", "TILLR_REPO_ROOT", "BASH_ENV"},
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"STUB_ENV="+envLog,
				"TILLR_RUN_ID=run-markers-"+tc.name,
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("adapter %s failed: %v: %s", tc.name, err, out)
			}
			raw, err := os.ReadFile(envLog)
			if err != nil {
				t.Fatalf("reading stub env: %v", err)
			}
			wantBrief, err := filepath.EvalSymlinks(briefPath)
			if err != nil {
				t.Fatal(err)
			}
			env := string(raw)
			for _, want := range []string{
				"BOARD_DRAIN_BRIEF=" + wantBrief,
				"BOARD_DRAIN_RUN=run-markers-" + tc.name,
				"BOARD_DRAIN_SESSION=run-markers-" + tc.name,
			} {
				if !strings.Contains(env, want) {
					t.Errorf("adapter %s missing %q in env:\n%s", tc.name, want, env)
				}
			}
		})
	}
}
