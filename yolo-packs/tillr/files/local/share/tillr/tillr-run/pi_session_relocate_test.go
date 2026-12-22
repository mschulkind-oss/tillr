package main_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	runner "github.com/mschulkind-oss/tillr-run/run"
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
	dir, agentDir, durableDir, worktree, argv, input, session string
	adapter                                                   string
}

func newRelocationFixture(t *testing.T, name string) relocationFixture {
	t.Helper()
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	dir := scratch(t, name)
	durableDir := filepath.Join(dir, "durable")
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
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
	return relocationFixture{dir: dir, agentDir: agentDir, durableDir: durableDir, worktree: worktree, argv: filepath.Join(dir, "argv"),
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
		"YOLO_DURABLE_DIR="+f.durableDir,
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

func TestPiResumeRelocationUpdatesLandingTranscript(t *testing.T) {
	for _, tc := range []struct {
		name       string
		transcript func(f relocationFixture, oldFile string) string
		wantUpdate bool
	}{
		{
			name: "exact-path",
			transcript: func(_ relocationFixture, oldFile string) string {
				return oldFile
			},
			wantUpdate: true,
		},
		{
			name: "older-session-root-prefix",
			transcript: func(f relocationFixture, oldFile string) string {
				movedRel := strings.TrimPrefix(oldFile, f.agentDir+"/sessions/")
				return "/older-agent/sessions/" + movedRel
			},
			wantUpdate: true,
		},
		{
			name: "unrelated-transcript",
			transcript: func(_ relocationFixture, _ string) string {
				return "/unrelated/landing/transcript.jsonl"
			},
			wantUpdate: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelocationFixture(t, "pi-relocate-transcript-"+tc.name)
			oldSlot := filepath.Join(f.dir, "slot-old")
			name := "2026-12-01T09-00-00-000Z_" + f.session + ".jsonl"
			oldFile := filepath.Join(f.agentDir, "sessions", piSessionDirName(oldSlot), name)
			writeSessionTranscript(t, oldFile, oldSlot, f.session)

			landingTranscript := filepath.Join(f.durableDir, "landing-transcript")
			before := tc.transcript(f, oldFile)
			if err := os.WriteFile(landingTranscript, []byte(before+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := f.run(t); err != nil {
				t.Fatalf("adapter: %v %s", err, out)
			}

			got, err := os.ReadFile(landingTranscript)
			if err != nil {
				t.Fatal(err)
			}
			got = bytes.TrimSpace(got)
			newFile := filepath.Join(f.agentDir, "sessions", piSessionDirName(f.worktree), name)
			if tc.wantUpdate {
				if string(got) != newFile {
					t.Fatalf("landing transcript = %q, want relocated path %q", got, newFile)
				}
			} else if string(got) != before {
				t.Fatalf("unrelated landing transcript changed: got %q, want %q", got, before)
			}
		})
	}
}

// The scenario fake and older transcripts store UUID.jsonl directly under sessions/;
// preserve those sessions by moving them into Pi's cwd-scoped layout before resuming.
func TestPiResumeRelocatesFlatSessionFile(t *testing.T) {
	f := newRelocationFixture(t, "pi-relocate-flat")
	oldSlot := filepath.Join(f.dir, "slot-old")
	oldFile := filepath.Join(f.agentDir, "sessions", f.session+".jsonl")
	writeSessionTranscript(t, oldFile, oldSlot, f.session)

	if out, err := f.run(t); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	newFile := filepath.Join(f.agentDir, "sessions", piSessionDirName(f.worktree), f.session+".jsonl")
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("flat transcript still in sessions root: %v", err)
	}
	raw, err := os.ReadFile(newFile)
	if err != nil {
		t.Fatalf("flat transcript not relocated: %v", err)
	}
	lines := strings.SplitN(string(raw), "\n", 2)
	var header map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
		t.Fatal(err)
	}
	if header["cwd"] != f.worktree {
		t.Fatalf("header cwd = %v, want %s", header["cwd"], f.worktree)
	}
	args, err := os.ReadFile(f.argv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--session\n"+f.session+"\n") {
		t.Fatalf("argv does not continue the session: %s", args)
	}
}

// A missing transcript must start a fresh session instead of passing Pi a stale resume id.
func TestPiResumeWithoutSessionFileStartsFresh(t *testing.T) {
	f := newRelocationFixture(t, "pi-relocate-missing")
	writeExecutable(t, filepath.Join(f.dir, "bin", "pi"), `#!/bin/sh
previous=
for arg in "$@"; do
  if [ "$previous" = --session ]; then
    echo "No session found matching '$arg'" >&2
    exit 1
  fi
  previous=$arg
done
printf '%s\n' "$@" > "$STUB_ARGV"
cat > "$STUB_INPUT"
`)
	if out, err := f.run(t); err != nil {
		t.Fatalf("adapter should start a fresh session instead of asking Pi to resume a missing one: %v %s", err, out)
	}
	args, err := os.ReadFile(f.argv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), "--session\n"+f.session+"\n") || !strings.Contains(string(args), "--session-id\n") {
		t.Fatalf("argv for a missing session should start fresh: %s", args)
	}
	session, err := runner.ReadSessionID(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if session == f.session || !runner.IsSessionID(session) {
		t.Fatalf("replacement session = %q, want a new UUID instead of %q", session, f.session)
	}
	input, err := os.ReadFile(f.input)
	if err != nil {
		t.Fatal(err)
	}
	brief, err := os.ReadFile(filepath.Join(f.dir, "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(input) != string(brief) {
		t.Fatalf("fresh session input = %q, want the complete staged brief", input)
	}
}

func TestPiResumeWithParkedEndingStartsFresh(t *testing.T) {
	f := newRelocationFixture(t, "pi-relocate-parked")
	oldFile := filepath.Join(f.agentDir, "sessions", piSessionDirName(f.worktree), "2026-12-01T09-00-00-000Z_"+f.session+".jsonl")
	writeSessionTranscript(t, oldFile, f.worktree, f.session)
	parked := `{"type":"message","id":"m2","parentId":"m1","message":{"role":"assistant","content":[{"type":"toolCall","id":"call-land","name":"land","arguments":{"left_undone":[]}}]}}` + "\n"
	file, err := os.OpenFile(oldFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(parked); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if out, err := f.run(t); err != nil {
		t.Fatalf("adapter: %v %s", err, out)
	}
	args, err := os.ReadFile(f.argv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(args), "--session\n"+f.session+"\n") || !strings.Contains(string(args), "--session-id\n") {
		t.Fatalf("parked session was resumed instead of replaced: %s", args)
	}
	session, err := runner.ReadSessionID(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if session == f.session || !runner.IsSessionID(session) {
		t.Fatalf("replacement session = %q, want a new UUID instead of %q", session, f.session)
	}
	if raw, err := os.ReadFile(oldFile); err != nil || !bytes.Contains(raw, []byte(`"name":"land"`)) {
		t.Fatalf("parked transcript was not preserved for evidence: %v %s", err, raw)
	}
}

// Regression test for item-request-30c6ab2292: when D-LS6 lane safety shims are active on
// PATH, the mv shim strictly refuses moving files under $TILLR_LANE_ROOT/.agent/sessions
// ("belongs to another lane"). run-pi relocates the Pi session and rewrites its header cwd
// in its node setup step without invoking mv or weakening D-LS6.
func TestPiResumeRelocatesSessionWithLaneShimsActive(t *testing.T) {
	adapter, err := filepath.Abs("backends/pi/run-pi")
	if err != nil {
		t.Fatal(err)
	}
	dir := scratch(t, "pi-relocate-shims")
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Join(dir, "repo")
	durableDir := filepath.Join(dir, "durable")
	laneRoot := filepath.Join(dir, "lanes")
	itemDir := filepath.Join(laneRoot, "item-request-30c6ab2292")
	worktree := filepath.Join(itemDir, "worktree")
	oldSlot := filepath.Join(laneRoot, "lane-01", "worktree")
	agentDir := filepath.Join(laneRoot, ".agent")
	binDir := filepath.Join(dir, "bin")
	for _, d := range []string{repoRoot, durableDir, worktree, oldSlot, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	seedPiAgentDir(t, agentDir)
	writeExecutable(t, filepath.Join(binDir, "pi"), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STUB_ARGV\"\ncat > \"$STUB_INPUT\"\n")

	session := "12345678-1234-1234-1234-123456789abc"
	for name, body := range map[string]string{
		"brief.md":          filledBrief(t, worktree),
		"brace-literals":    "0\n",
		"base_sha":          strings.Repeat("0", 40) + "\n",
		"ending-capability": "footer\n",
		"session-id":        session + "\n",
		"resume-prompt":     "Continue from the prior pool-lane session.\n",
	} {
		if err := os.WriteFile(filepath.Join(itemDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	name := "2026-12-01T09-00-00-000Z_" + session + ".jsonl"
	oldFile := filepath.Join(agentDir, "sessions", piSessionDirName(oldSlot), name)
	newFile := filepath.Join(agentDir, "sessions", piSessionDirName(worktree), name)
	writeSessionTranscript(t, oldFile, oldSlot, session)

	// Build a hermetic base environment (dropping any ambient TILLR_* / PATH) and install
	// the real D-LS6 lane shims at the front of PATH.
	var baseEnv []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TILLR_") || strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "BASH_ENV=") {
			continue
		}
		baseEnv = append(baseEnv, kv)
	}
	baseEnv = append(baseEnv,
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TILLR_RUN_ID=run-relocate-shim",
		"TILLR_LANE_ID=item-request-30c6ab2292",
		"TILLR_ITEM_ID=item-request-30c6ab2292",
		"TILLR_SCRATCH_DIR="+durableDir,
	)
	shimmedEnv, err := runner.InstallLaneShims(runner.LaneShimSpec{
		DurableDir: durableDir,
		RepoRoot:   repoRoot,
		LaneRoot:   laneRoot,
		TargetDir:  worktree,
		ExecID:     "exec-relocate-shim",
		Access:     "write",
	}, baseEnv)
	if err != nil {
		t.Fatalf("InstallLaneShims: %v", err)
	}

	// Prove D-LS6 remains strict: invoking mv on the session file under $TILLR_LANE_ROOT/.agent
	// is still refused with "belongs to another lane".
	mvCheck := exec.Command("/bin/sh", "-c", `mv -- "$1" "$2"`, "sh", oldFile, newFile)
	mvCheck.Dir = worktree
	mvCheck.Env = shimmedEnv
	mvOut, mvErr := mvCheck.CombinedOutput()
	if mvErr == nil {
		t.Fatalf("expected D-LS6 mv shim to refuse moving %s, but mv succeeded", oldFile)
	}
	if !strings.Contains(string(mvOut), "belongs to another lane") {
		t.Fatalf("expected D-LS6 mv shim refusal mentioning 'belongs to another lane', got: %s", mvOut)
	}
	if _, err := os.Stat(oldFile); err != nil {
		t.Fatalf("old session file missing after refused mv: %v", err)
	}

	// Now run-pi must relocate the session cleanly despite the active D-LS6 shims on PATH.
	argvFile := filepath.Join(dir, "argv")
	inputFile := filepath.Join(dir, "input")
	cmd := exec.Command(adapter, "--backend", "pi", "--model", "fixture-model", "--effort", "medium")
	cmd.Dir = worktree
	cmd.Env = append(append([]string(nil), shimmedEnv...),
		"PI_CODING_AGENT_DIR="+agentDir,
		"TILLR_DEPLOYED_PI_AGENT_DIR="+agentDir,
		"TILLR_PI_FEATURES=parked-tool-calls",
		"STUB_ARGV="+argvFile,
		"STUB_INPUT="+inputFile,
		"YOLO_DURABLE_DIR="+durableDir,
		"TILLR_SESSION_MODE=resume",
		"TILLR_RESUME_PROMPT_FILE="+filepath.Join(itemDir, "resume-prompt"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("adapter with D-LS6 shims active: %v\n%s", err, out)
	}

	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("transcript still in prior pool-lane session dir: %v", err)
	}
	raw, err := os.ReadFile(newFile)
	if err != nil {
		t.Fatalf("transcript not relocated to item-lane session dir: %v", err)
	}
	lines := strings.SplitN(string(raw), "\n", 2)
	var header map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
		t.Fatal(err)
	}
	if header["cwd"] != worktree {
		t.Fatalf("header cwd = %v, want %s", header["cwd"], worktree)
	}
	if len(lines) < 2 || !strings.Contains(lines[1], `"id":"m1"`) {
		t.Fatalf("transcript body not preserved: %q", raw)
	}
	args, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--session\n"+session+"\n") {
		t.Fatalf("argv does not continue the session: %s", args)
	}
	if bytes.Contains(args, []byte("--fork")) || bytes.Contains(args, []byte("--session-id")) {
		t.Fatalf("argv should continue with --session only, got: %s", args)
	}
}
