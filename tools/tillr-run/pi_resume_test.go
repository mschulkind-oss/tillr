package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiContinuationRequiresExistingSession(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	dir := scratch(t, "pi-resume")
	bin := filepath.Join(dir, "bin")
	argv := filepath.Join(dir, "argv")
	input := filepath.Join(dir, "input")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STUB_ARGV\"\ncat > \"$STUB_INPUT\"\n")
	worktree := filepath.Join(dir, "worktree")
	if err := os.MkdirAll(worktree, 0755); err != nil {
		t.Fatal(err)
	}
	brief := filledBrief(t, worktree)
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte(brief), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	session := "12345678-1234-1234-1234-123456789abc"
	if err := os.WriteFile(filepath.Join(dir, "session-id"), []byte(session+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(dir, "resume-prompt")
	notice := "The gate refused documents. Repair the anchor and commit.\n"
	if err := os.WriteFile(prompt, []byte(notice), 0644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"new", "resume"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium")
			cmd.Dir = worktree
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_ARGV="+argv, "STUB_INPUT="+input, "TILLR_SESSION_MODE="+mode, "TILLR_RESUME_PROMPT_FILE=")
			expected := brief
			if mode == "resume" {
				agentDir := filepath.Join(dir, "agent")
				seedPiAgentDir(t, agentDir)
				writeSessionTranscript(t, filepath.Join(agentDir, "sessions", piSessionDirName(worktree), "2026-12-01T09-00-00-000Z_"+session+".jsonl"), worktree, session)
				cmd.Env = append(cmd.Env, "PI_CODING_AGENT_DIR="+agentDir, "TILLR_DEPLOYED_PI_AGENT_DIR="+agentDir, "TILLR_RESUME_PROMPT_FILE="+prompt)
				expected = notice
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("adapter: %v %s", err, out)
			}
			args, err := os.ReadFile(argv)
			if err != nil {
				t.Fatal(err)
			}
			flag := "--session-id"
			if mode == "resume" {
				flag = "--session"
				if strings.Contains(string(args), "--session-id\n") {
					t.Fatal("a missing session would start cold")
				}
			}
			if !strings.Contains(string(args), flag+"\n"+session+"\n") {
				t.Fatalf("wrong session argv: %s", args)
			}
			raw, err := os.ReadFile(input)
			if err != nil || string(raw) != expected {
				t.Fatalf("prompt: %v %q", err, raw)
			}
		})
	}
}

func TestPiTriageSessionAndTraceDir(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	dir := scratch(t, "pi-triage-session")
	bin := filepath.Join(dir, "bin")
	argv := filepath.Join(dir, "argv")
	envLog := filepath.Join(dir, "env")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STUB_ARGV\"\nenv > \"$STUB_ENV\"\ncat >/dev/null\n")

	// Make worktree a real git repo with a read-only .tillr/loop directory so
	// fallback to $repo_root/.tillr/loop/$TILLR_RUN_ID would fail if TILLR_TRACE_DIR
	// were not respected.
	worktree := filepath.Join(dir, "work")
	if err := os.MkdirAll(worktree, 0755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", worktree).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	roLoopDir := filepath.Join(worktree, ".tillr", "loop")
	if err := os.MkdirAll(roLoopDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roLoopDir, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roLoopDir, 0755) })

	brief := strings.ReplaceAll(filledBrief(t, worktree), "(lane worktree)", "(read-only view)")
	if err := os.WriteFile(filepath.Join(dir, "brief.md"), []byte(brief), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	session := "12345678-1234-1234-1234-123456789abc"
	if err := os.WriteFile(filepath.Join(dir, "session-id"), []byte(session+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(dir, "resume-prompt")
	if err := os.WriteFile(prompt, []byte("continue triage\n"), 0644); err != nil {
		t.Fatal(err)
	}

	traceDir := filepath.Join(dir, "writable-trace")
	sideDutyDir := filepath.Join(dir, "side-duties")
	agentDir := filepath.Join(dir, "agent")
	seedPiAgentDir(t, agentDir)

	for _, tc := range []struct {
		name     string
		mode     string
		wantFlag string
		noFlag   string
	}{
		{name: "new", mode: "new", wantFlag: "--session-id\n" + session, noFlag: "--no-session"},
		{name: "unset", mode: "", wantFlag: "--session-id\n" + session, noFlag: "--no-session"},
		{name: "resume", mode: "resume", wantFlag: "--session\n" + session, noFlag: "--no-session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.RemoveAll(sideDutyDir); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium")
			cmd.Dir = worktree
			env := append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"STUB_ARGV="+argv,
				"STUB_ENV="+envLog,
				"PI_CODING_AGENT_DIR="+agentDir,
				"TILLR_SEAT=triage",
				"TILLR_RUN_ID=run-triage-test",
				"TILLR_TRACE_DIR="+traceDir,
				"TILLR_SIDE_DUTY_DIR="+sideDutyDir,
				"TILLR_RESUME_PROMPT_FILE=",
			)
			if tc.mode != "" {
				env = append(env, "TILLR_SESSION_MODE="+tc.mode)
			}
			if tc.mode == "resume" {
				writeSessionTranscript(t, filepath.Join(agentDir, "sessions", piSessionDirName(worktree), "2026-12-01T09-00-00-000Z_"+session+".jsonl"), worktree, session)
				env = append(env, "TILLR_RESUME_PROMPT_FILE="+prompt)
			}
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("adapter: %v %s", err, out)
			}
			argsBytes, err := os.ReadFile(argv)
			if err != nil {
				t.Fatal(err)
			}
			args := string(argsBytes)
			if !strings.Contains(args, tc.wantFlag+"\n") {
				t.Fatalf("expected %q in argv:\n%s", tc.wantFlag, args)
			}
			if strings.Contains(args, tc.noFlag+"\n") {
				t.Fatalf("did not expect %q in argv:\n%s", tc.noFlag, args)
			}
			envBytes, err := os.ReadFile(envLog)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(envBytes), "TILLR_TRACE_DIR="+traceDir+"\n") {
				t.Fatalf("expected TILLR_TRACE_DIR=%s in env", traceDir)
			}
			if !strings.Contains(string(envBytes), "BASH_ENV=") {
				t.Fatalf("expected BASH_ENV in env")
			}
			if entries, err := os.ReadDir(sideDutyDir); err == nil && len(entries) > 0 {
				t.Fatalf("unexpected side-duty failure recorded: %v", entries)
			}
		})
	}
}
