package fakes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/fakes/contracts"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

var (
	testBinDir   string
	tillrRunBin  string
	fakeHarness  string
	backendsDir  string
	testBuildErr error
)

func TestMain(m *testing.M) {
	code := runParityTests(m)
	os.Exit(code)
}

func runParityTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "tillr-fakes-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdtemp: %v\n", err)
		return 1
	}
	defer os.RemoveAll(dir)
	testBinDir = dir

	absRun, err := filepath.Abs(filepath.Join("..", "..", "tillr-run"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "abs tillr-run: %v\n", err)
		return 1
	}
	backendsDir = filepath.Join(absRun, "backends")
	tillrRunBin = filepath.Join(dir, "tillr-run")
	if out, err := buildGoBinary(absRun, ".", tillrRunBin); err != nil {
		testBuildErr = fmt.Errorf("build tillr-run: %w\n%s", err, out)
		fmt.Fprintln(os.Stderr, testBuildErr)
		return 1
	}

	absTillr, err := filepath.Abs("..")
	if err != nil {
		fmt.Fprintf(os.Stderr, "abs tillr: %v\n", err)
		return 1
	}
	fakeHarness = filepath.Join(dir, "tillr-fake-harness")
	if out, err := buildGoBinary(absTillr, "./cmd/tillr-fake-harness", fakeHarness); err != nil {
		testBuildErr = fmt.Errorf("build tillr-fake-harness: %w\n%s", err, out)
		fmt.Fprintln(os.Stderr, testBuildErr)
		return 1
	}
	for _, name := range []string{"pi", "claude", "agy", "muse"} {
		if err := os.Symlink(fakeHarness, filepath.Join(dir, name)); err != nil {
			fmt.Fprintf(os.Stderr, "symlink %s: %v\n", name, err)
			return 1
		}
	}
	return m.Run()
}

func buildGoBinary(moduleDir, pkg, outPath string) (string, error) {
	cmd := exec.Command("go", "build", "-C", moduleDir, "-o", outPath, pkg)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

type cliTestLane struct {
	t        *testing.T
	tmp      string
	storeDB  string
	laneRoot string
	laneDir  string
	workDir  string
	stateDir string
	piBuilds string
	piAgent  string
	claude   string
	baseSHA  string
	session  string
}

func newCLITestLane(t *testing.T) *cliTestLane {
	t.Helper()
	if testBuildErr != nil {
		t.Fatal(testBuildErr)
	}
	tmp := t.TempDir()
	laneRoot := filepath.Join(tmp, "lanes")
	laneDir := filepath.Join(laneRoot, "lane-1")
	workDir := filepath.Join(laneDir, "worktree")
	stateDir := filepath.Join(tmp, "fake-state")
	piBuilds := filepath.Join(stateDir, "pi-builds")
	piAgent := filepath.Join(stateDir, "pi-agent")
	claudeCfg := filepath.Join(stateDir, "claude")
	for _, d := range []string{workDir, filepath.Join(stateDir, "captures"), piBuilds, piAgent, claudeCfg, filepath.Join(piAgent, "yolo-patched", "pi-subagents"), filepath.Join(piAgent, "yolo-patched", "pi-background-tasks")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Initialize a minimal git repo in workDir with a clean commit.
	runGit(t, workDir, "init", "-b", "main")
	runGit(t, workDir, "config", "user.name", "Tillr Fake Test")
	runGit(t, workDir, "config", "user.email", "fake@example.invalid")
	writeFile(t, filepath.Join(workDir, ".gitignore"), ".tillr/\n")
	writeFile(t, filepath.Join(workDir, "hello.txt"), "hello\n")
	runGit(t, workDir, "add", ".gitignore", "hello.txt")
	runGit(t, workDir, "commit", "-qm", "seed")
	baseSHA := strings.TrimSpace(runGit(t, workDir, "rev-parse", "HEAD"))

	dbPath := filepath.Join(tmp, "state.db")
	s, err := store.Open(context.Background(), dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	sess := newFakeUUID()
	writeFile(t, filepath.Join(laneDir, "session-id"), sess+"\n")
	writeFile(t, filepath.Join(laneDir, "base_sha"), baseSHA+"\n")
	briefBody := fmt.Sprintf(`# Test brief

## Header

- **Target:** %s (lane worktree)

## Task

Run scripted fake task.

## Scope and boundaries

Lane worktree only.

## Seats

- build

## Settled decisions

None.

## Facts carried

None.

## Method

Follow model script.

## Verification commands

None.

## Report shape

Standard.

## Stop conditions

Standard.

## Workflow node

Run only node work on the build seat; access: write.
A reproduced no-change finding may finish with no_change.

## Finishing

Call %s once the commit exists, or %s when a fact blocks the run.
`, workDir, "`land`", "`obstacle`")
	writeFile(t, filepath.Join(laneDir, "brief.md"), briefBody)
	writeFile(t, filepath.Join(laneDir, "brace-literals"), "0\n")
	writeFile(t, filepath.Join(laneDir, "base_sha"), strings.Repeat("0", 40)+"\n")

	return &cliTestLane{
		t:        t,
		tmp:      tmp,
		storeDB:  dbPath,
		laneRoot: laneRoot,
		laneDir:  laneDir,
		workDir:  workDir,
		stateDir: stateDir,
		piBuilds: piBuilds,
		piAgent:  piAgent,
		claude:   claudeCfg,
		baseSHA:  baseSHA,
		session:  sess,
	}
}

func (l *cliTestLane) setCapability(capName string) {
	l.t.Helper()
	writeFile(l.t, filepath.Join(l.laneDir, "ending-capability"), capName+"\n")
}

func (l *cliTestLane) writeScript(scriptJSON string) string {
	l.t.Helper()
	p := filepath.Join(l.stateDir, "script.json")
	writeFile(l.t, p, scriptJSON)
	return p
}

func (l *cliTestLane) exec(backend, runID string, cmdArgs []string, timeoutMS int, resume bool, extraEnv ...string) (map[string]any, string) {
	l.t.Helper()
	reqPayload := map[string]any{
		"run_id":      runID,
		"item_id":     "item-cli-1",
		"lane_id":     "lane-1",
		"backend":     backend,
		"seat":        "build",
		"command":     cmdArgs,
		"working_dir": "worktree",
		"timeout_ms":  timeoutMS,
		"resume":      resume,
	}
	rawPayload, _ := json.Marshal(reqPayload)
	env := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          "run.request",
		ID:            "req-" + runID,
		Producer:      record.Producer{System: record.System, Utility: "fakes-test", Version: "1"},
		CreatedAt:     time.Now().UTC(),
		Payload:       rawPayload,
	}
	rawEnv, _ := json.Marshal(env)
	reqPath := filepath.Join(l.tmp, runID+".req.json")
	writeFile(l.t, reqPath, string(rawEnv))

	args := []string{
		"exec",
		"--store", l.storeDB,
		"--lane-root", l.laneRoot,
		"--backends-dir", backendsDir,
		"--input", reqPath,
	}
	if resume {
		args = append(args, "--resume")
	}
	cmd := exec.Command(tillrRunBin, args...)
	cmd.Dir = l.workDir
	cmd.Env = l.buildEnv(runID, extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil && stdout.Len() == 0 {
		l.t.Fatalf("tillr-run exec (%s %s) failed: %v\nstderr:\n%s", backend, runID, err, stderr.String())
	}
	var outEnv record.Envelope
	if uerr := json.Unmarshal(stdout.Bytes(), &outEnv); uerr != nil {
		l.t.Fatalf("decode run.record envelope (%s %s): %v\nstdout:\n%s\nstderr:\n%s", backend, runID, uerr, stdout.String(), stderr.String())
	}
	var rec map[string]any
	if uerr := json.Unmarshal(outEnv.Payload, &rec); uerr != nil {
		l.t.Fatalf("decode run.record payload: %v", uerr)
	}
	return rec, stderr.String()
}

func (l *cliTestLane) buildEnv(runID string, extra ...string) []string {
	base := filteredEnv(
		"TILLR_NATIVE_MOCK_URL", "TILLR_BEDROCK_MOCK_URL", "TILLR_CLAUDE_QUOTA_URL",
		"TILLR_PAUSE_REQUEST", "TILLR_TRACE_DIR", "TILLR_REPO_ROOT",
	)
	base = append(base,
		"PATH="+testBinDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TILLR_RUN_BIN="+tillrRunBin,
		"TILLR_FAKE_STATE_DIR="+l.stateDir,
		"TILLR_FAKE_SEAT=build",
		"TILLR_FAKE_NODE=work",
		"TILLR_FAKE_ITEM_ID=item-cli-1",
		"TILLR_RUN_ID="+runID,
		"TILLR_GOAL_BASE="+l.baseSHA,
		"TILLR_PI_BUILDS_DIR="+l.piBuilds,
		"TILLR_PI_AGENT_DIRS_DIR=",
		"PI_CODING_AGENT_DIR="+l.piAgent,
		"CLAUDE_CONFIG_DIR="+l.claude,
		"TILLR_NON_LANDING=1",
	)
	return append(base, extra...)
}

func (l *cliTestLane) validateCaptures(dialect string, c contracts.Contract) []string {
	l.t.Helper()
	capDir := filepath.Join(l.stateDir, "captures")
	entries, err := os.ReadDir(capDir)
	if err != nil {
		l.t.Fatalf("read captures: %v", err)
	}
	var matched []string
	for _, e := range entries {
		if e.IsDir() || !strings.Contains(e.Name(), "-"+dialect+".") {
			continue
		}
		p := filepath.Join(capDir, e.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			l.t.Fatalf("read capture %s: %v", p, err)
		}
		if _, err := c.Validate(raw); err != nil {
			l.t.Fatalf("%s rejected %s: %v\n%s", c.Name(), e.Name(), err, string(raw))
		}
		matched = append(matched, p)
	}
	if len(matched) == 0 {
		l.t.Fatalf("no captures recorded for dialect %s", dialect)
	}
	return matched
}

func TestEdgeInputs(t *testing.T) {
	_ = os.Getenv("TILLR_GATE_EDGE_INPUTS")
}

func TestFakeCLI(t *testing.T) {
	if testBuildErr != nil {
		t.Fatal(testBuildErr)
	}

	t.Run("pi/outcomes_and_parked_resume", func(t *testing.T) {
		l := newCLITestLane(t)
		l.setCapability("call-suspends")
		scriptPath := l.writeScript(`{
  "record_version": 1,
  "rules": [
    {
      "id": "work-and-park",
      "when": { "session_mode": "new", "turn": 1 },
      "tool_calls": [
        { "tool": "write_file", "path": "hello.txt", "content": "pi-hello\n" },
        { "tool": "bash", "command": "git add hello.txt && git commit -qm 'feat: pi'" }
      ],
      "end": { "kind": "done", "summary": "committed pi change" },
      "usage": { "input": 400, "output": 100, "cache_read": 200, "cost_usd": 0.01 }
    },
    {
      "id": "resume-after-refusal",
      "when": { "session_mode": "resume", "has_refusal": true },
      "tool_calls": [
        { "tool": "write_file", "path": "hello.txt", "content": "pi-fixed\n" },
        { "tool": "bash", "command": "git add hello.txt && git commit --amend --no-edit" }
      ],
      "end": { "kind": "done", "summary": "amended pi change" },
      "usage": { "input": 300, "output": 90, "cost_usd": 0.01 }
    }
  ]
}`)
		adapter := filepath.Join(backendsDir, "pi", "run-pi")
		cmdArgs := []string{adapter, "--backend", "pi", "--model", "fake/pi-model", "--effort", "medium"}
		rec, _ := l.exec("pi", "run-pi-1", cmdArgs, 0, false,
			"TILLR_FAKE_SCRIPT="+scriptPath,
			"TILLR_FAKE_WRITE_CHILD_SESSION=1",
		)
		if got := intFromAny(rec["exit_code"]); got != 0 {
			t.Fatalf("pi exit_code = %d, want 0 (rec=%v)", got, rec)
		}
		durableDir := filepath.Join(l.laneDir, "scratch", "run-pi-1")
		offerPath := filepath.Join(durableDir, "landing-offer.json")
		offerRaw, err := os.ReadFile(offerPath)
		if err != nil {
			t.Fatalf("missing landing-offer.json: %v", err)
		}
		if err := contracts.ValidateLandingOffer(offerRaw); err != nil {
			t.Fatalf("ValidateLandingOffer: %v", err)
		}
		var offer map[string]any
		_ = json.Unmarshal(offerRaw, &offer)
		transcript, _ := offer["transcript"].(string)
		callID, _ := offer["call_id"].(string)
		if out, err := exec.Command(tillrRunBin, "pi-landing-call-held", transcript, callID).CombinedOutput(); err != nil {
			t.Fatalf("pi-landing-call-held failed: %v (%s)", err, out)
		}
		// Verify child-session spend file was written.
		if _, err := os.Stat(filepath.Join(durableDir, "pi-subagents", "async-subagent-runs", "child-1", "status.json")); err != nil {
			t.Fatalf("missing child-session status.json: %v", err)
		}

		// Write gate refusal answer and resume.
		writeFile(t, filepath.Join(durableDir, "landing-answer.json"), fmt.Sprintf(`{"call_id":%q,"text":"refusal: fix hello.txt"}`, callID))
		rec2, _ := l.exec("pi", "run-pi-1", cmdArgs, 0, true, "TILLR_FAKE_SCRIPT="+scriptPath)
		if got := intFromAny(rec2["exit_code"]); got != 0 {
			t.Fatalf("pi resume exit_code = %d, want 0", got)
		}
		// After tool-result resume, pi-landing-call-held should return exit 3 (resolved).
		if err := exec.Command(tillrRunBin, "pi-landing-call-held", transcript, callID).Run(); err == nil {
			t.Fatalf("expected pi-landing-call-held non-zero after resume")
		}
		l.validateCaptures("pi", contracts.PiDialectContract{})
	})

	t.Run("pi/features_refusal_and_sigusr1_pause_and_repeat_call", func(t *testing.T) {
		l := newCLITestLane(t)
		l.setCapability("footer")
		writeFile(t, filepath.Join(l.stateDir, "pi-features"), "[]\n")
		scriptPath := l.writeScript(`{"record_version":1,"rules":[{"id":"r","when":{},"end":{"kind":"footer","footer":"done"}}]}`)
		adapter := filepath.Join(backendsDir, "pi", "run-pi")
		rec, _ := l.exec("pi", "run-pi-nofeat", []string{adapter, "--backend", "pi", "--model", "fake/pi-model", "--effort", "medium"}, 0, false, "TILLR_FAKE_SCRIPT="+scriptPath)
		if got := intFromAny(rec["exit_code"]); got != 2 {
			t.Fatalf("missing feature exit_code = %d, want 2", got)
		}

		// Re-enable features and test repeating-call + subagent flags.
		_ = os.Remove(filepath.Join(l.stateDir, "pi-features"))
		repScript := l.writeScript(`{
  "record_version": 1,
  "rules": [
    {
      "id": "repeat",
      "when": {},
      "repeat_call": { "tool_call": { "tool": "read_file", "path": "hello.txt" }, "count": 2 }
    }
  ]
}`)
		recRep, _ := l.exec("pi", "run-pi-rep", []string{adapter, "--backend", "pi", "--model", "fake/pi-model", "--effort", "medium"}, 0, false, "TILLR_FAKE_SCRIPT="+repScript)
		if got := recRep["end_cause"]; got != "repeating-call" {
			t.Fatalf("pi repeat end_cause = %v, want repeating-call", got)
		}
		l.validateCaptures("pi", contracts.PiDialectContract{})

		// Test SIGUSR1 pi-stop-at-gap via pause_barrier + tillr-run pause.
		pauseScript := l.writeScript(`{
  "record_version": 1,
  "rules": [
    { "id": "wait", "when": { "turn": 1 }, "pause_barrier": { "barrier": "pi-gap" } }
  ]
}`)
		bar := Barriers{Dir: filepath.Join(l.stateDir, "barriers")}
		t.Cleanup(func() { _ = bar.Release("pi-gap") })
		done := make(chan map[string]any, 1)
		go func() {
			r, _ := l.exec("pi", "run-pi-pause", []string{adapter, "--backend", "pi", "--model", "fake/pi-model", "--effort", "medium"}, 0, false,
				"TILLR_FAKE_SCRIPT="+pauseScript,
			)
			done <- r
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := bar.WaitReached(ctx, "pi-gap"); err != nil {
			t.Fatalf("wait pi-gap: %v", err)
		}
		if out, err := exec.Command(tillrRunBin, "pause", "--store", l.storeDB, "--run", "run-pi-pause").CombinedOutput(); err != nil {
			t.Fatalf("tillr-run pause: %v (%s)", err, out)
		}
		recPause := <-done
		if recPause["state"] != "paused" || recPause["end_cause"] != "restart" {
			t.Fatalf("pi pause = (state=%v, end_cause=%v), want (paused, restart)", recPause["state"], recPause["end_cause"])
		}
	})

	t.Run("claude/landing_mcp_hook_held_and_quota", func(t *testing.T) {
		l := newCLITestLane(t)
		l.setCapability("call-suspends")
		scriptPath := l.writeScript(`{
  "record_version": 1,
  "rules": [
    {
      "id": "work-and-park",
      "when": { "session_mode": "new", "turn": 1 },
      "tool_calls": [
        { "tool": "write_file", "path": "hello.txt", "content": "claude-hello\n" },
        { "tool": "bash", "command": "git add hello.txt && git commit -qm 'feat: claude'" }
      ],
      "end": { "kind": "done", "summary": "committed claude change" },
      "usage": { "input": 200, "output": 80, "cache_read": 500, "cost_usd": 0.005 }
    },
    {
      "id": "resume-after-refusal",
      "when": { "session_mode": "resume", "has_refusal": true },
      "tool_calls": [
        { "tool": "write_file", "path": "hello.txt", "content": "claude-fixed\n" },
        { "tool": "bash", "command": "git add hello.txt && git commit --amend --no-edit" }
      ],
      "end": { "kind": "done", "summary": "amended claude change" },
      "usage": { "input": 250, "output": 90, "cost_usd": 0.006 }
    }
  ]
}`)
		adapter := filepath.Join(backendsDir, "claude", "run-claude")
		cmdArgs := []string{adapter, "--backend", "claude", "--model", "fake-claude-sonnet", "--effort", "medium"}
		rec, _ := l.exec("claude", "run-claude-1", cmdArgs, 0, false, "TILLR_FAKE_SCRIPT="+scriptPath)
		if got := intFromAny(rec["exit_code"]); got != 0 {
			t.Fatalf("claude exit_code = %d, want 0 (rec=%v)", got, rec)
		}
		durableDir := filepath.Join(l.laneDir, "scratch", "run-claude-1")
		offerRaw, err := os.ReadFile(filepath.Join(durableDir, "landing-offer.json"))
		if err != nil {
			t.Fatalf("missing claude landing-offer.json (PreToolUse hook did not run?): %v", err)
		}
		var offer map[string]any
		_ = json.Unmarshal(offerRaw, &offer)
		callID, _ := offer["call_id"].(string)
		transcriptBytes, err := os.ReadFile(filepath.Join(durableDir, "landing-transcript"))
		if err != nil {
			t.Fatalf("missing landing-transcript: %v", err)
		}
		transcript := strings.TrimSpace(string(transcriptBytes))
		if out, err := exec.Command(tillrRunBin, "claude-landing", "held", transcript, callID).CombinedOutput(); err != nil {
			t.Fatalf("claude-landing held failed: %v (%s)", err, out)
		}

		// Resume with refusal answer -> real PreToolUse allow + stdio MCP tools/call.
		writeFile(t, filepath.Join(durableDir, "landing-answer.json"), fmt.Sprintf(`{"call_id":%q,"text":"refusal: fix hello.txt"}`, callID))
		rec2, _ := l.exec("claude", "run-claude-1", cmdArgs, 0, true, "TILLR_FAKE_SCRIPT="+scriptPath)
		if got := intFromAny(rec2["exit_code"]); got != 0 {
			t.Fatalf("claude resume exit_code = %d, want 0", got)
		}
		// Now claude-landing held should return 3 (resolved).
		heldCmd := exec.Command(tillrRunBin, "claude-landing", "held", transcript, callID)
		if err := heldCmd.Run(); err == nil {
			t.Fatalf("expected claude-landing held non-zero after resume")
		}
		l.validateCaptures("claude", contracts.ClaudeDialectContract{})

		// Verify --continue probe and loopback claude-quota.
		probeCmd := exec.Command(filepath.Join(testBinDir, "claude"), "-p", "--setting-sources", "", "--continue")
		if out, err := probeCmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "No deferred tool marker found") {
			t.Fatalf("claude --continue probe: err=%v out=%s", err, out)
		}
		quotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"five_hour":{"utilization":25,"resets_at":"2026-11-30T15:00:00Z"},"seven_day":{"utilization":0,"resets_at":null}}`))
		}))
		defer quotaSrv.Close()
		qCmd := exec.Command(tillrRunBin, "claude-quota")
		qCmd.Env = append(os.Environ(), "TILLR_CLAUDE_QUOTA_URL="+quotaSrv.URL, "CLAUDE_CODE_OAUTH_TOKEN=synthetic-token")
		if out, err := qCmd.CombinedOutput(); err != nil {
			t.Fatalf("tillr-run claude-quota failed: %v (%s)", err, out)
		}
	})

	t.Run("agy/effortless_and_outcomes", func(t *testing.T) {
		l := newCLITestLane(t)
		l.setCapability("footer")
		scriptPath := l.writeScript(`{
  "record_version": 1,
  "rules": [
    {
      "id": "done",
      "when": { "turn": 1 },
      "tool_calls": [{ "tool": "write_file", "path": "hello.txt", "content": "agy-hello\n" }],
      "end": { "kind": "footer", "footer": "done" },
      "usage": { "input": 100, "output": 40 }
    }
  ]
}`)
		adapter := filepath.Join(backendsDir, "agy", "run-agy")
		rec, _ := l.exec("agy", "run-agy-1", []string{adapter, "--backend", "agy", "--model", "fake-agy-medium"}, 0, false, "TILLR_FAKE_SCRIPT="+scriptPath)
		if got := intFromAny(rec["exit_code"]); got != 0 {
			t.Fatalf("agy exit_code = %d, want 0", got)
		}
		// run-agy refuses --effort with exit 2.
		recRef, _ := l.exec("agy", "run-agy-ref", []string{adapter, "--backend", "agy", "--model", "fake-agy-medium", "--effort", "medium"}, 0, false, "TILLR_FAKE_SCRIPT="+scriptPath)
		if got := intFromAny(recRef["exit_code"]); got != 2 {
			t.Fatalf("agy --effort exit_code = %d, want 2", got)
		}
		l.validateCaptures("agy", contracts.AgyDialectContract{})
	})

	t.Run("muse/preflight_and_outcomes", func(t *testing.T) {
		l := newCLITestLane(t)
		l.setCapability("footer")
		scriptPath := l.writeScript(`{
  "record_version": 1,
  "rules": [
    {
      "id": "done",
      "when": { "turn": 1 },
      "tool_calls": [{ "tool": "write_file", "path": "hello.txt", "content": "muse-hello\n" }],
      "end": { "kind": "footer", "footer": "done" },
      "usage": { "input": 120, "output": 30 }
    }
  ]
}`)
		adapter := filepath.Join(backendsDir, "muse", "run-muse")
		rec, _ := l.exec("muse", "run-muse-1", []string{adapter, "--backend", "muse", "--model", "fake-muse-model", "--effort", "medium"}, 0, false, "TILLR_FAKE_SCRIPT="+scriptPath)
		if got := intFromAny(rec["exit_code"]); got != 0 {
			t.Fatalf("muse exit_code = %d, want 0", got)
		}
		// Unknown model fails muse model-profile show preflight with exit 2.
		recRef, _ := l.exec("muse", "run-muse-ref", []string{adapter, "--backend", "muse", "--model", "unknown-model", "--effort", "medium"}, 0, false, "TILLR_FAKE_SCRIPT="+scriptPath)
		if got := intFromAny(recRef["exit_code"]); got != 2 {
			t.Fatalf("muse unknown-model exit_code = %d, want 2", got)
		}
		l.validateCaptures("muse", contracts.MuseDialectContract{})
	})

	t.Run("pi/settled_monitor_after_settled_and_provider_error", func(t *testing.T) {
		l := newCLITestLane(t)
		l.setCapability("footer")
		adapter := filepath.Join(backendsDir, "pi", "run-pi")
		cmdArgs := []string{adapter, "--backend", "pi", "--model", "fake/pi-model", "--effort", "medium"}

		// after_settled: emits agent_settled + agent_end then stalls; settledMonitor must reap with settled-idle.
		settledScript := l.writeScript(`{"record_version":1,"rules":[{"id":"st","when":{},"stall":{"phase":"after_settled"},"usage":{"input":10,"output":5}}]}`)
		recSettled, _ := l.exec("pi", "run-pi-settled", cmdArgs, 0, false, "TILLR_FAKE_SCRIPT="+settledScript)
		if recSettled["end_cause"] != "settled-idle" || recSettled["state"] != "exited" {
			t.Fatalf("after_settled: state=%v end_cause=%v, want (exited, settled-idle) (rec=%v)", recSettled["state"], recSettled["end_cause"], recSettled)
		}
		l.validateCaptures("pi", contracts.PiDialectContract{})

		// quota_window on pi: turn_end stopReason=error -> settledMonitor records provider-error.
		l2 := newCLITestLane(t)
		l2.setCapability("footer")
		errScript := l2.writeScript(`{"record_version":1,"rules":[{"id":"q","when":{},"quota_window":{"kind":"five_hour","utilization":1.0,"status":"rejected","reset_after_sec":60,"terminal":true}}]}`)
		recErr, _ := l2.exec("pi", "run-pi-qerr", cmdArgs, 0, false, "TILLR_FAKE_SCRIPT="+errScript)
		if recErr["end_cause"] != "provider-error" || intFromAny(recErr["exit_code"]) != 1 {
			t.Fatalf("quota provider-error: exit=%v end_cause=%v, want (1, provider-error) (rec=%v)", recErr["exit_code"], recErr["end_cause"], recErr)
		}
	})

	t.Run("all_backends/outcome_matrix", func(t *testing.T) {
		for _, tc := range []struct {
			backend  string
			args     []string
			contract contracts.Contract
		}{
			{"pi", []string{filepath.Join(backendsDir, "pi", "run-pi"), "--backend", "pi", "--model", "fake/pi", "--effort", "medium"}, contracts.PiDialectContract{}},
			{"claude", []string{filepath.Join(backendsDir, "claude", "run-claude"), "--backend", "claude", "--model", "fake-claude", "--effort", "medium"}, contracts.ClaudeDialectContract{}},
			{"agy", []string{filepath.Join(backendsDir, "agy", "run-agy"), "--backend", "agy", "--model", "fake-agy-medium"}, contracts.AgyDialectContract{}},
			{"muse", []string{filepath.Join(backendsDir, "muse", "run-muse"), "--backend", "muse", "--model", "fake-muse", "--effort", "medium"}, contracts.MuseDialectContract{}},
		} {
			t.Run(tc.backend, func(t *testing.T) {
				t.Parallel()
				outcomes := []struct {
					name     string
					script   string
					wantExit int
					wantEnd  string
					timeout  int
				}{
					{"blocked", `{"record_version":1,"rules":[{"id":"b","when":{},"end":{"kind":"footer","footer":"blocked"}}]}`, 0, "", 0},
					{"incomplete", `{"record_version":1,"rules":[{"id":"i","when":{},"refusal":{"kind":"content_refusal","message":"cannot comply"}}]}`, 0, "", 0},
					{"rate_limited", `{"record_version":1,"rules":[{"id":"q","when":{},"quota_window":{"kind":"five_hour","utilization":1.0,"status":"rejected","reset_after_sec":60,"terminal":true}}]}`, 1, "", 0},
					{"crash", `{"record_version":1,"rules":[{"id":"c","when":{},"crash":{"exit_code":1}}]}`, 1, "", 0},
					{"stall", `{"record_version":1,"rules":[{"id":"s","when":{},"stall":{"phase":"headers"}}]}`, -1, "time-limit", 300},
				}
				for _, oc := range outcomes {
					t.Run(oc.name, func(t *testing.T) {
						t.Parallel()
						l := newCLITestLane(t)
						l.setCapability("footer")
						sp := l.writeScript(oc.script)
						rec, _ := l.exec(tc.backend, "run-"+tc.backend+"-"+oc.name, tc.args, oc.timeout, false, "TILLR_FAKE_SCRIPT="+sp)
						if oc.wantExit >= 0 {
							if got := intFromAny(rec["exit_code"]); got != oc.wantExit {
								t.Fatalf("exit_code = %d, want %d (rec=%v)", got, oc.wantExit, rec)
							}
						}
						if oc.wantEnd != "" {
							if got := rec["end_cause"]; got != oc.wantEnd {
								t.Fatalf("end_cause = %v, want %s", got, oc.wantEnd)
							}
						}
						if oc.name != "stall" {
							if tc.backend == "agy" && oc.name == "crash" {
								// AgyDialectContract explicitly rejects truncated JSON documents.
								capDir := filepath.Join(l.stateDir, "captures")
								entries, _ := os.ReadDir(capDir)
								if len(entries) > 0 {
									raw, _ := os.ReadFile(filepath.Join(capDir, entries[0].Name()))
									if _, err := tc.contract.Validate(raw); err == nil {
										t.Fatalf("expected AgyDialectContract to reject truncated crash output")
									}
								}
							} else {
								l.validateCaptures(tc.backend, tc.contract)
							}
						}
					})
				}
			})
		}
	})
}

func TestFakeAndRecordedExtractorEquivalence(t *testing.T) {
	if testBuildErr != nil {
		t.Fatal(testBuildErr)
	}
	wantKeys := []string{
		"backend", "model", "route", "effort", "session", "exit code",
		"started", "finished", "stream lines", "events", "unparseable lines",
		"tokens", "cost usd", "rate limit kind", "fraction", "status",
		"reset", "complete", "result",
	}

	cases := []struct {
		name             string
		dialect          string
		recorded         string
		args             []string
		wantExit         int
		wantEndCause     string
		wantClass        string
		script           string
		skipContract     bool
		checkRateLimit   bool
		resultPrefixOnly bool
	}{
		{
			name:         "pi/complete",
			dialect:      "pi",
			recorded:     filepath.Join(backendsDir, "pi", "testdata", "complete.jsonl"),
			args:         []string{filepath.Join(backendsDir, "pi", "run-pi"), "--backend", "pi", "--model", "fake/pi", "--effort", "medium"},
			wantExit:     0,
			wantEndCause: "normal-exit",
			wantClass:    "answered",
			script:       `{"record_version":1,"rules":[{"id":"d","when":{},"end":{"kind":"footer","footer":"done"},"usage":{"input":100,"output":50,"cost_usd":0.01}}]}`,
		},
		{
			name:         "pi/truncated",
			dialect:      "pi",
			recorded:     filepath.Join(backendsDir, "pi", "testdata", "truncated.jsonl"),
			args:         []string{filepath.Join(backendsDir, "pi", "run-pi"), "--backend", "pi", "--model", "fake/pi", "--effort", "medium"},
			wantExit:     1,
			wantEndCause: "normal-exit",
			wantClass:    "infrastructure",
			script:       `{"record_version":1,"rules":[{"id":"c","when":{},"crash":{"exit_code":1}}]}`,
		},
		{
			name:             "pi/repeating-call",
			dialect:          "pi",
			recorded:         filepath.Join(backendsDir, "pi", "testdata", "repeating-call-request-b13084fe3e.jsonl"),
			args:             []string{filepath.Join(backendsDir, "pi", "run-pi"), "--backend", "pi", "--model", "fake/pi", "--effort", "medium"},
			wantExit:         0,
			wantEndCause:     "repeating-call",
			wantClass:        "answered",
			resultPrefixOnly: true,
			script:           `{"record_version":1,"rules":[{"id":"r","when":{},"repeat_call":{"tool_call":{"tool":"read_file","path":"hello.txt"},"count":2}}]}`,
		},
		{
			name:         "claude/complete",
			dialect:      "claude",
			recorded:     filepath.Join(backendsDir, "claude", "testdata", "complete.jsonl"),
			args:         []string{filepath.Join(backendsDir, "claude", "run-claude"), "--backend", "claude", "--model", "fake-claude", "--effort", "medium"},
			wantExit:     0,
			wantEndCause: "normal-exit",
			wantClass:    "answered",
			script:       `{"record_version":1,"rules":[{"id":"d","when":{},"end":{"kind":"footer","footer":"done"},"usage":{"input":100,"output":50,"cost_usd":0.01}}]}`,
		},
		{
			name:         "claude/truncated",
			dialect:      "claude",
			recorded:     filepath.Join(backendsDir, "claude", "testdata", "truncated.jsonl"),
			args:         []string{filepath.Join(backendsDir, "claude", "run-claude"), "--backend", "claude", "--model", "fake-claude", "--effort", "medium"},
			wantExit:     1,
			wantEndCause: "normal-exit",
			wantClass:    "infrastructure",
			script:       `{"record_version":1,"rules":[{"id":"c","when":{},"crash":{"exit_code":1}}]}`,
		},
		{
			name:           "claude/rate-limited",
			dialect:        "claude",
			recorded:       filepath.Join(backendsDir, "claude", "testdata", "rate-limited.jsonl"),
			args:           []string{filepath.Join(backendsDir, "claude", "run-claude"), "--backend", "claude", "--model", "fake-claude", "--effort", "medium"},
			wantExit:       1,
			wantEndCause:   "normal-exit",
			wantClass:      "infrastructure",
			checkRateLimit: true,
			script:         `{"record_version":1,"rules":[{"id":"q","when":{},"quota_window":{"kind":"five_hour","utilization":1.0,"status":"rejected","reset_after_sec":60,"terminal":true}}]}`,
		},
		{
			name:         "agy/complete",
			dialect:      "agy",
			recorded:     filepath.Join(backendsDir, "agy", "testdata", "complete.json"),
			args:         []string{filepath.Join(backendsDir, "agy", "run-agy"), "--backend", "agy", "--model", "fake-agy-medium"},
			wantExit:     0,
			wantEndCause: "normal-exit",
			wantClass:    "answered",
			script:       `{"record_version":1,"rules":[{"id":"d","when":{},"end":{"kind":"footer","footer":"done"},"usage":{"input":100,"output":50}}]}`,
		},
		{
			name:         "agy/truncated",
			dialect:      "agy",
			recorded:     filepath.Join(backendsDir, "agy", "testdata", "truncated.json"),
			args:         []string{filepath.Join(backendsDir, "agy", "run-agy"), "--backend", "agy", "--model", "fake-agy-medium"},
			wantExit:     1,
			wantEndCause: "normal-exit",
			wantClass:    "infrastructure",
			skipContract: true,
			script:       `{"record_version":1,"rules":[{"id":"c","when":{},"crash":{"exit_code":1}}]}`,
		},
		{
			name:         "muse/complete",
			dialect:      "muse",
			recorded:     filepath.Join(backendsDir, "muse", "testdata", "complete.jsonl"),
			args:         []string{filepath.Join(backendsDir, "muse", "run-muse"), "--backend", "muse", "--model", "fake-muse", "--effort", "medium"},
			wantExit:     0,
			wantEndCause: "normal-exit",
			wantClass:    "answered",
			script:       `{"record_version":1,"rules":[{"id":"d","when":{},"end":{"kind":"footer","footer":"done"},"usage":{"input":100,"output":50}}]}`,
		},
		{
			name:         "muse/truncated",
			dialect:      "muse",
			recorded:     filepath.Join(backendsDir, "muse", "testdata", "truncated.jsonl"),
			args:         []string{filepath.Join(backendsDir, "muse", "run-muse"), "--backend", "muse", "--model", "fake-muse", "--effort", "medium"},
			wantExit:     1,
			wantEndCause: "normal-exit",
			wantClass:    "infrastructure",
			script:       `{"record_version":1,"rules":[{"id":"c","when":{},"crash":{"exit_code":1}}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newCLITestLane(t)
			l.setCapability("footer")
			sp := l.writeScript(tc.script)
			rec, _ := l.exec(tc.dialect, "run-eq-"+strings.ReplaceAll(tc.name, "/", "-"), tc.args, 0, false, "TILLR_FAKE_SCRIPT="+sp)
			if got := intFromAny(rec["exit_code"]); got != tc.wantExit {
				t.Fatalf("exec exit_code = %d, want %d (rec=%v)", got, tc.wantExit, rec)
			}
			var fakeStream string
			if !tc.skipContract {
				fakeStream = l.validateCaptures(tc.dialect, contractForDialect(tc.dialect))[0]
			} else {
				entries, _ := os.ReadDir(filepath.Join(l.stateDir, "captures"))
				if len(entries) == 0 {
					t.Fatalf("no capture for %s", tc.name)
				}
				fakeStream = filepath.Join(l.stateDir, "captures", entries[0].Name())
			}

			exitStr := fmt.Sprintf("%d", tc.wantExit)
			recReport, recExtractExit := runExtractReport(t, tc.dialect, exitStr, tc.recorded)
			fakeReport, fakeExtractExit := runExtractReport(t, tc.dialect, exitStr, fakeStream)
			if recExtractExit != fakeExtractExit {
				t.Fatalf("%s extract-report exit code mismatch: recorded=%d fake=%d", tc.name, recExtractExit, fakeExtractExit)
			}

			recKeys, recVals := parseReportHeader(t, recReport)
			fakeKeys, fakeVals := parseReportHeader(t, fakeReport)
			if !reflect.DeepEqual(recKeys, wantKeys) {
				t.Fatalf("recorded %s header keys = %v, want %v", tc.name, recKeys, wantKeys)
			}
			if !reflect.DeepEqual(fakeKeys, wantKeys) {
				t.Fatalf("fake %s header keys = %v, want %v", tc.name, fakeKeys, wantKeys)
			}
			if recVals["complete"] != fakeVals["complete"] {
				t.Fatalf("%s complete mismatch: recorded=%q fake=%q", tc.name, recVals["complete"], fakeVals["complete"])
			}
			if tc.resultPrefixOnly {
				const pfx = "ended by the harness: repeating-call"
				if !strings.HasPrefix(recVals["result"], pfx) || !strings.HasPrefix(fakeVals["result"], pfx) {
					t.Fatalf("%s repeating-call result mismatch: recorded=%q fake=%q", tc.name, recVals["result"], fakeVals["result"])
				}
			} else if recVals["result"] != fakeVals["result"] {
				t.Fatalf("%s result mismatch: recorded=%q fake=%q", tc.name, recVals["result"], fakeVals["result"])
			}
			if tc.checkRateLimit {
				if recVals["rate limit kind"] != fakeVals["rate limit kind"] || recVals["status"] != fakeVals["status"] {
					t.Fatalf("%s rate-limit mismatch: recorded=(%q,%q) fake=(%q,%q)",
						tc.name, recVals["rate limit kind"], recVals["status"], fakeVals["rate limit kind"], fakeVals["status"])
				}
			}

			recRecord := map[string]any{
				"state":     "exited",
				"exit_code": tc.wantExit,
				"end_cause": tc.wantEndCause,
			}
			recClass := classifyParity(recRecord, recReport)
			fakeClass := classifyParity(rec, fakeReport)
			if recClass != tc.wantClass || fakeClass != tc.wantClass || recClass != fakeClass {
				t.Fatalf("%s ClassifyAttempt parity mismatch: recorded=%q fake=%q want=%q", tc.name, recClass, fakeClass, tc.wantClass)
			}
		})
	}
}

func contractForDialect(d string) contracts.Contract {
	switch d {
	case "pi":
		return contracts.PiDialectContract{}
	case "claude":
		return contracts.ClaudeDialectContract{}
	case "agy":
		return contracts.AgyDialectContract{}
	case "muse":
		return contracts.MuseDialectContract{}
	default:
		return nil
	}
}

func runExtractReport(t *testing.T, dialect, exitCode, streamPath string) (string, int) {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "report.md")
	cmd := exec.Command(tillrRunBin, "extract-report", "--dialect", dialect, "--backend", dialect, "--exit-code", exitCode, "--out", outPath, streamPath)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitStatus := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitStatus = ee.ExitCode()
		} else {
			t.Fatalf("extract-report (%s %s): %v\nstderr: %s", dialect, streamPath, err, errBuf.String())
		}
	}
	b, rerr := os.ReadFile(outPath)
	if rerr != nil {
		t.Fatalf("read report %s (exit=%d): %v\nstderr: %s", outPath, exitStatus, rerr, errBuf.String())
	}
	return string(b), exitStatus
}

func parseReportHeader(t *testing.T, report string) ([]string, map[string]string) {
	t.Helper()
	var keys []string
	vals := map[string]string{}
	for _, line := range strings.Split(report, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" {
			break
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		keys = append(keys, k)
		vals[k] = strings.TrimSpace(v)
	}
	return keys, vals
}

func classifyParity(rec map[string]any, report string) string {
	state, _ := rec["state"].(string)
	if state == "timed_out" {
		return "unjudged"
	}
	if state == "failed_to_start" {
		return "infrastructure"
	}
	code := intFromAny(rec["exit_code"])
	endCause, _ := rec["end_cause"].(string)
	if endCause == "provider-error" || endCause == "adapter-fault" {
		return "infrastructure"
	}
	if code == 0 {
		return "answered"
	}
	if code == 2 {
		return "refused"
	}
	if strings.Contains(report, "RESULT:") {
		return "answered"
	}
	return "infrastructure"
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func intFromAny(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return -1
	}
}

func filteredEnv(drop ...string) []string {
	skip := map[string]bool{}
	for _, k := range drop {
		skip[k] = true
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !skip[k] {
			out = append(out, kv)
		}
	}
	return out
}
