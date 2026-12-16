package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// seedPiAgentDir makes the agent directory a trimmed worker's pi-subagents and
// pi-background-tasks packages resolve from, with an empty sessions root.
func seedPiAgentDir(t *testing.T, agentDir string) {
	t.Helper()
	for _, pkg := range []string{"sessions", "yolo-patched/pi-subagents", "yolo-patched/pi-background-tasks"} {
		if err := os.MkdirAll(filepath.Join(agentDir, pkg), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// piSessionDirName is Pi's encoding of a cwd into its sessions directory name.
func piSessionDirName(cwd string) string {
	return "--" + strings.ReplaceAll(strings.TrimPrefix(cwd, "/"), "/", "-") + "--"
}

// relocationFixture stages a resumed Pi lane whose worktree is a fresh slot and whose
// session transcript was written under an older slot's sessions directory.
type relocationFixture struct {
	dir, agentDir, worktree, argv, input, session string
	adapter                                       string
}

func newRelocationFixture(t *testing.T, name string) relocationFixture {
	t.Helper()
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	dir := scratch(t, name)
	bin := filepath.Join(dir, "bin")
	writeExecutable(t, filepath.Join(bin, "pi"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STUB_ARGV\"\ncat > \"$STUB_INPUT\"\n")
	worktree := filepath.Join(dir, "slot-new")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	worktree, err = filepath.EvalSymlinks(worktree)
	if err != nil {
		t.Fatal(err)
	}
	agentDir := filepath.Join(dir, "agent")
	seedPiAgentDir(t, agentDir)
	for name, body := range map[string]string{
		"brief.md":          filledBrief(t, worktree),
		"brace-literals":    "0\n",
		"base_sha":          strings.Repeat("0", 40) + "\n",
		"ending-capability": "footer\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	session := "12345678-1234-1234-1234-123456789abc"
	if err := os.WriteFile(filepath.Join(dir, "session-id"), []byte(session+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(dir, "resume-prompt")
	if err := os.WriteFile(prompt, []byte("The gate refused documents. Repair the anchor and commit.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return relocationFixture{dir: dir, agentDir: agentDir, worktree: worktree, argv: filepath.Join(dir, "argv"),
		input: filepath.Join(dir, "input"), session: session, adapter: adapter}
}

func (f relocationFixture) run(t *testing.T) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(f.adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium")
	cmd.Dir = f.worktree
	cmd.Env = append(os.Environ(),
		"PATH="+filepath.Join(f.dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"PI_CODING_AGENT_DIR="+f.agentDir, "TILLR_DEPLOYED_PI_AGENT_DIR="+f.agentDir,
		"STUB_ARGV="+f.argv, "STUB_INPUT="+f.input,
		"TILLR_SESSION_MODE=resume", "TILLR_RESUME_PROMPT_FILE="+filepath.Join(f.dir, "resume-prompt"))
	return cmd.CombinedOutput()
}

func writeSessionTranscript(t *testing.T, path, cwd, session string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	header := map[string]any{"type": "session", "version": 3, "id": session, "timestamp": "2026-12-02T10:00:00.000Z", "cwd": cwd}
	line, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	body := string(line) + "\n" + `{"type":"message","id":"m1"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A transcript left in a prior slot's sessions directory is moved into this worktree's
// directory, its line-1 cwd names this worktree, and pi continues it with --session.
func TestPiResumeRelocatesSessionFromPriorSlot(t *testing.T) {
	f := newRelocationFixture(t, "pi-relocate")
	oldSlot := filepath.Join(f.dir, "slot-old")
	name := "2026-12-01T09-00-00-000Z_" + f.session + ".jsonl"
	oldFile := filepath.Join(f.agentDir, "sessions", piSessionDirName(oldSlot), name)
	writeSessionTranscript(t, oldFile, oldSlot, f.session)

	if out, err := f.run(t); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	newFile := filepath.Join(f.agentDir, "sessions", piSessionDirName(f.worktree), name)
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("transcript still in the prior slot: %v", err)
	}
	raw, err := os.ReadFile(newFile)
	if err != nil {
		t.Fatalf("transcript not relocated: %v", err)
	}
	lines := strings.SplitN(string(raw), "\n", 2)
	var header map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
		t.Fatal(err)
	}
	if header["cwd"] != f.worktree {
		t.Fatalf("header cwd = %v, want %s", header["cwd"], f.worktree)
	}
	if len(lines) < 2 || !strings.Contains(lines[1], `"id":"m1"`) {
		t.Fatalf("transcript body not preserved: %q", raw)
	}
	args, err := os.ReadFile(f.argv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--session\n"+f.session+"\n") {
		t.Fatalf("argv does not continue the session: %s", args)
	}
	if bytes.Contains(args, []byte("--fork")) {
		t.Fatalf("argv forks the session: %s", args)
	}
}

// A resumed session that exists in no slot is not moved: pi gets --session for that id and
// refuses it itself, and it is never started as a cold session with --session-id.
func TestPiResumeWithoutSessionFileLeavesRefusalToPi(t *testing.T) {
	f := newRelocationFixture(t, "pi-relocate-missing")
	if out, err := f.run(t); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	args, err := os.ReadFile(f.argv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--session\n"+f.session+"\n") || strings.Contains(string(args), "--session-id") {
		t.Fatalf("argv for a missing session: %s", args)
	}
	if entries, _ := os.ReadDir(filepath.Join(f.agentDir, "sessions")); len(entries) != 0 {
		t.Fatalf("a session directory was created for a missing session: %v", entries)
	}
}
