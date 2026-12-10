//go:build linux

package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLaneNamespaceConfinesProcessesAndWrites(t *testing.T) {
	if laneNSUnavailable() != nil {
		t.Skipf("namespaces unavailable here: %v", laneNSUnavailable())
	}
	c, repo := laneFixture(t)
	if err := os.WriteFile(filepath.Join(repo, ".tillr", "state.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.ScratchDir, "shims", "config.env"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(repo, ".tillr", "lanes", "item-b")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.Join([]string{
		"echo pid=$$",
		"n=$(ls /proc | grep -c '^[0-9]')",
		"echo procs=$n",
		"kill -0 " + "1 2>/dev/null; echo init=$?",
		"for p in " + filepath.Join(c.CommonDir, "refs/tillr/x") + " " + filepath.Join(c.CommonDir, "tillr-gate/x") + " " + filepath.Join(repo, ".tillr/state.db") + " " + filepath.Join(sibling, "x") + " " + filepath.Join(c.ScratchDir, "shims/config.env") + "; do (: > \"$p\") 2>&1 | sed 's/^/denied:/'; done",
		": > " + filepath.Join(c.TargetDir, "ok") + " && echo wrote-target",
		": > " + filepath.Join(c.ScratchDir, "ok") + " && echo wrote-scratch",
	}, "\n")
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = c.TargetDir
	cmd.Env = os.Environ()
	if reason, err := prepareLaneConfinementCmd(cmd, c); reason != nil || err != nil {
		t.Fatalf("prepare: %v %v", reason, err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	got := string(out)
	if !strings.Contains(got, "wrote-target") || !strings.Contains(got, "wrote-scratch") {
		t.Fatalf("writable dirs not writable:\n%s", got)
	}
	if n := strings.Count(got, "denied:"); n != 5 || !strings.Contains(got, "Read-only file system") {
		t.Fatalf("want 5 EROFS denials, got %d:\n%s", n, got)
	}
	// The runner's own pid is not visible, and /proc lists only this namespace.
	if strings.Contains(got, "pid=1\n") || !strings.Contains(got, "init=0") {
		t.Fatalf("namespace pid view wrong:\n%s", got)
	}
	if strings.Contains(got, "procs=") {
		var n int
		for _, l := range strings.Split(got, "\n") {
			if v, ok := strings.CutPrefix(l, "procs="); ok {
				n, _ = strconv.Atoi(v)
			}
		}
		if n == 0 || n > 30 {
			t.Fatalf("/proc shows %d processes, want only the run's own:\n%s", n, got)
		}
	}
}

func TestLaneNamespaceAllowsWritesToSharedTier2Caches(t *testing.T) {
	if laneNSUnavailable() != nil {
		t.Skipf("namespaces unavailable here: %v", laneNSUnavailable())
	}
	c, repo := laneFixture(t)
	if err := os.WriteFile(filepath.Join(repo, ".tillr", "state.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	laneRoot := filepath.Join(repo, ".tillr", "lanes")
	sibling := filepath.Join(laneRoot, "item-b")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	uvCache := filepath.Join(laneRoot, ".caches", "uv")
	pipCache := filepath.Join(laneRoot, ".caches", "pip")
	npmCache := filepath.Join(laneRoot, ".caches", "npm")
	cargoHome := filepath.Join(laneRoot, ".caches", "cargo")
	env := append(os.Environ(),
		"UV_CACHE_DIR="+uvCache,
		"PIP_CACHE_DIR="+pipCache,
		"NPM_CONFIG_CACHE="+npmCache,
		"CARGO_HOME="+cargoHome,
	)
	c.CacheDirs = sharedCacheDirs(laneRoot, env)
	script := strings.Join([]string{
		": > " + filepath.Join(uvCache, "ok") + " && echo wrote-uv",
		": > " + filepath.Join(pipCache, "ok") + " && echo wrote-pip",
		": > " + filepath.Join(npmCache, "ok") + " && echo wrote-npm",
		": > " + filepath.Join(cargoHome, "ok") + " && echo wrote-cargo",
		"for p in " + filepath.Join(repo, ".tillr/state.db") + " " + filepath.Join(sibling, "x") + "; do (: > \"$p\") 2>&1 | sed 's/^/denied:/'; done",
	}, "\n")
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = c.TargetDir
	cmd.Env = env
	if reason, err := prepareLaneConfinementCmd(cmd, c); reason != nil || err != nil {
		t.Fatalf("prepare: %v %v", reason, err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	got := string(out)
	for _, marker := range []string{"wrote-uv", "wrote-pip", "wrote-npm", "wrote-cargo"} {
		if !strings.Contains(got, marker) {
			t.Fatalf("missing %s in output:\n%s", marker, got)
		}
	}
	if n := strings.Count(got, "denied:"); n != 2 || !strings.Contains(got, "Read-only file system") {
		t.Fatalf("want 2 EROFS denials for protected paths, got %d:\n%s", n, got)
	}
}

// A pid a confined child writes about itself is a number in the child's private PID namespace.
// The outer side must translate it before acting on it: this test pins that the translation
// names the child itself, and that the translated pid, not the raw one, is the test's own.
func TestConfinedChildPidTranslatesToOuterPid(t *testing.T) {
	if laneNSUnavailable() != nil {
		t.Skipf("namespaces unavailable here: %v", laneNSUnavailable())
	}
	c, _ := laneFixture(t)
	pidFile := filepath.Join(c.ScratchDir, "child.pid")
	const marker = "proctest-confined-child-marker"
	script := "echo $$ > " + pidFile + "; exec sleep 60 # " + marker
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = c.TargetDir
	cmd.Env = os.Environ()
	if reason, err := prepareLaneConfinementCmd(cmd, c); reason != nil || err != nil {
		t.Fatalf("prepare: %v %v", reason, err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	supervisor := cmd.Process.Pid
	// cmd.Process is a child this test started itself, not a pid read from a file.
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var inner int
	for deadline := time.Now().Add(hangGuard); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				inner = n
				break
			}
		}
	}
	if inner == 0 {
		t.Fatal("confined child never reported its pid")
	}
	outer := proctest.OuterPID(supervisor, inner)
	if outer == 0 {
		t.Fatalf("no descendant of %d has namespace pid %d", supervisor, inner)
	}
	if outer == inner {
		t.Fatalf("outer pid %d equals the inner pid: the child is not in a private PID namespace", outer)
	}
	cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(outer) + "/cmdline")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cmdline), "sleep") {
		t.Fatalf("outer pid %d is %q, want the confined child (sleep)", outer, cmdline)
	}
	if ok, _ := proctest.Owned(outer); !ok {
		t.Fatalf("outer pid %d must be this test's descendant", outer)
	}
}

func TestLaneConfinementShippedAdaptersWriteLaneFiles(t *testing.T) {
	if laneNSUnavailable() != nil {
		t.Skipf("namespaces unavailable here: %v", laneNSUnavailable())
	}

	ctx := context.Background()
	repo := canonicalPath(t.TempDir())
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit(repo, "init", "-b", "main")
	runGit(repo, "config", "user.name", "Test User")
	runGit(repo, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", "README.md")
	runGit(repo, "commit", "-m", "init")

	common := filepath.Join(repo, ".git")
	for _, d := range []string{"refs/tillr", "refs/heads/patch", "tillr-gate"} {
		if err := os.MkdirAll(filepath.Join(common, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	laneRoot := filepath.Join(repo, ".tillr", "lanes")
	laneDir := filepath.Join(laneRoot, "item-a")
	workDir := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "worktree", "add", "-b", "lane/item-a", workDir, "main")

	siblingLane := filepath.Join(laneRoot, "item-b")
	if err := os.MkdirAll(siblingLane, 0o755); err != nil {
		t.Fatal(err)
	}

	storePath := filepath.Join(repo, ".tillr", "state.db")
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	backendsDir, err := filepath.Abs(filepath.Join("..", "backends"))
	if err != nil {
		t.Fatal(err)
	}

	binDir := canonicalPath(t.TempDir())
	realTillrRun := ensureInternalRunBin(t)

	agentDir := canonicalPath(t.TempDir())
	if err := os.MkdirAll(filepath.Join(agentDir, "extensions"), 0o755); err != nil {
		t.Fatal(err)
	}

	briefBody := strings.Join([]string{
		"# item-a — test",
		"",
		"## Header",
		"- **Target:** " + workDir + " (lane worktree)",
		"",
		"## Task",
		"Test confinement.",
		"",
		"## Scope and boundaries",
		"Worktree only.",
		"",
		"## Seats",
		"- `build`",
		"",
		"## Settled decisions — do not redesign",
		"None.",
		"",
		"## Facts carried",
		"None.",
		"",
		"## Method",
		"Test.",
		"",
		"## Verification commands",
		"None.",
		"",
		"## Report shape",
		"RESULT: done",
		"",
		"## Stop conditions",
		"None.",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(laneDir, "brief.md"), []byte(briefBody), 0o644); err != nil {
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
	const sessionUUID = "11111111-1111-4111-8111-111111111111"
	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte(sessionUUID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	probeLines := fmt.Sprintf(`
probe_ro() {
  if (: > "$1") 2>/dev/null; then
    echo "UNEXPECTED_WRITE:$1" >&2
    exit 1
  else
    echo "DENIED:$1" >&2
  fi
}
probe_ro %q
probe_ro %q
probe_ro %q
probe_ro %q
probe_ro %q
probe_ro %q
`,
		filepath.Join(siblingLane, "probe"),
		storePath,
		filepath.Join(common, "refs", "tillr", "probe"),
		filepath.Join(common, "refs", "heads", "main"),
		filepath.Join(common, "refs", "heads", "patch", "probe"),
		filepath.Join(common, "tillr-gate", "probe"),
	)

	writeStub := func(name, body string) {
		t.Helper()
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nset -eu\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeStub("pi", `
case "${1:-}" in
  --features) printf '["parked-tool-calls"]\n'; exit 0 ;;
  --version) printf '0.0.0\n'; exit 0 ;;
esac
`+probeLines+`
echo "stub-stderr-pi" >&2
printf '%s\n' \
  '{"type":"session","version":3,"id":"11111111-1111-4111-8111-111111111111","timestamp":"2026-01-01T00:00:00.000Z","cwd":"."}' \
  '{"type":"agent_end","messages":[{"id":"m1","role":"assistant","content":[{"type":"text","text":"RESULT: done\n"}]}],"timestamp":1765000006000}'
`)
	writeStub("claude", probeLines+`
echo "stub-stderr-claude" >&2
printf '%s\n' \
  '{"type":"system","subtype":"init","session_id":"11111111-1111-4111-8111-111111111111","model":"fixture"}' \
  '{"type":"result","subtype":"success","is_error":false,"result":"RESULT: done","session_id":"11111111-1111-4111-8111-111111111111","total_cost_usd":0.001,"num_turns":1,"usage":{"input_tokens":1,"output_tokens":1}}'
`)
	writeStub("muse", `
if [ "${1:-}" = "model-profile" ] && [ "${2:-}" = "show" ]; then
  exit 0
fi
`+probeLines+`
echo "stub-stderr-muse" >&2
printf '%s\n' \
  '{"schema_version":1,"id":"018f0000-0000-7000-8000-000000000001","stream":{"kind":"session","id":"11111111-1111-4111-8111-111111111111"},"sequence":1,"recorded_at":1765000000000000,"record_type":"event","durability":"durable","causation_id":"018f0000-0000-7000-8000-0000000000ff","payload_type":"run.terminal.completed","payload_schema_version":1,"payload":{"command_id":"018f0000-0000-7000-8000-0000000000ff","kind":"run_terminal","terminal":"completed","reason":null,"text":"RESULT: done\n"}}'
`)
	writeStub("agy", probeLines+`
echo "stub-stderr-agy" >&2
printf '%s\n' '{"status":"SUCCESS","conversation_id":"11111111-1111-4111-8111-111111111111","duration_seconds":1,"num_turns":1,"usage":{"input_tokens":1,"output_tokens":1},"denied_actions":[],"response":"RESULT: done\n"}'
`)
	writeStub("tillr-run", `
if [ "${1:-}" = "native-agent" ]; then
  mkdir -p "`+filepath.Join(laneDir, "sessions")+`"
  printf '{"type":"session","id":"`+sessionUUID+`"}\n' > "`+filepath.Join(laneDir, "sessions", sessionUUID+".jsonl")+`"
`+probeLines+`
  echo "stub-stderr-native" >&2
  printf '%s\n' \
    '{"type":"session","id":"11111111-1111-4111-8111-111111111111","model":"mock/test","timestamp":1764201600000}' \
    '{"type":"message_end","timestamp":1764201602700,"message":{"role":"assistant","id":"t1","model":"mock/test","content":[{"type":"text","text":"RESULT: done\n"}],"stopReason":"end_turn","usage":{"input":10,"output":5,"totalTokens":15,"cost":{"total":0.001}}}}' \
    '{"type":"agent_settled","aborted":false,"timestamp":1764201602800}'
  exit 0
fi
exec "`+realTillrRun+`" "$@"
`)

	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("TILLR_RUN_BIN", filepath.Join(binDir, "tillr-run"))
	for _, pkg := range []string{"pi-subagents", "pi-background-tasks"} {
		if err := os.MkdirAll(filepath.Join(agentDir, "yolo-patched", pkg), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("TILLR_DEPLOYED_PI_AGENT_DIR", agentDir)
	t.Setenv("TILLR_PI_AGENT_DIRS_DIR", "")
	t.Setenv("TILLR_PI_BUILDS_DIR", t.TempDir())

	adapters := []struct {
		backend string
		command []string
		resume  bool
	}{
		{
			backend: "pi",
			command: []string{filepath.Join(backendsDir, "pi", "run-pi"), "--backend", "pi", "--model", "test/model", "--effort", "low", "--brief", "../brief.md", "--target", workDir},
		},
		{
			backend: "claude",
			command: []string{filepath.Join(backendsDir, "claude", "run-claude"), "--backend", "claude", "--model", "sonnet", "--effort", "low", "--brief", "../brief.md", "--target", workDir},
			resume:  true,
		},
		{
			backend: "muse",
			command: []string{filepath.Join(backendsDir, "muse", "run-muse"), "--backend", "muse", "--model", "test/model", "--effort", "low", "--brief", "../brief.md", "--target", workDir},
		},
		{
			backend: "agy",
			command: []string{filepath.Join(backendsDir, "agy", "run-agy"), "--backend", "agy", "--model", "test-model-low", "--brief", "../brief.md", "--target", workDir},
		},
		{
			backend: "native",
			command: []string{filepath.Join(backendsDir, "native", "run-native"), "--backend", "native", "--model", "test/model", "--effort", "low", "--brief", "../brief.md", "--target", workDir},
		},
	}

	for _, tc := range adapters {
		t.Run(tc.backend, func(t *testing.T) {
			runID := "run-confine-" + tc.backend
			_ = os.Remove(filepath.Join(laneDir, "stream.err"))
			_ = os.Remove(filepath.Join(laneDir, "report.md"))
			req := Request{
				ItemID:     "item-a",
				RunID:      runID,
				LaneID:     "item-a",
				Seat:       "build",
				Backend:    tc.backend,
				WorkingDir: "worktree",
				Command:    tc.command,
				Resume:     tc.resume,
				TimeoutMS:  15000,
			}
			env, err := Exec(ctx, s, req, ExecOptions{
				LaneRoot:    laneRoot,
				BackendsDir: backendsDir,
				Now:         time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC),
			})
			if err != nil {
				t.Fatalf("Exec(%s): %v", tc.backend, err)
			}
			var payload struct {
				ExitCode *int `json:"exit_code"`
			}
			if err := json.Unmarshal(env.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ExitCode == nil || *payload.ExitCode != 0 {
				errBytes, _ := os.ReadFile(filepath.Join(laneDir, "stream.err"))
				logBytes, _ := os.ReadFile(filepath.Join(laneDir, runID+".log"))
				t.Fatalf("exit_code = %v, want 0\nstream.err:\n%s\nlog:\n%s", payload.ExitCode, errBytes, logBytes)
			}
			if _, err := os.Stat(filepath.Join(laneDir, "scratch", runID, confinementDiagnosticName)); err == nil {
				t.Fatalf("unexpected confinement fallback diagnostic for %s", tc.backend)
			}

			errBytes, err := os.ReadFile(filepath.Join(laneDir, "stream.err"))
			if err != nil {
				t.Fatalf("reading stream.err: %v", err)
			}
			errText := string(errBytes)
			if !strings.Contains(errText, "stub-stderr-"+tc.backend) {
				t.Fatalf("stream.err missing stub stderr marker: %q", errText)
			}
			if got := strings.Count(errText, "DENIED:"); got != 6 {
				t.Fatalf("expected 6 protected-path write denials in stream.err, got %d:\n%s", got, errText)
			}
			if _, err := os.Stat(filepath.Join(laneDir, "report.md")); err != nil {
				t.Fatalf("missing report.md beside brief: %v", err)
			}
			if _, err := os.Stat(filepath.Join(laneDir, runID+".report.md")); err != nil {
				t.Fatalf("missing pinned report beside brief: %v", err)
			}
			if _, err := os.Stat(filepath.Join(laneDir, SessionIDFile)); err != nil {
				t.Fatalf("missing session-id beside brief: %v", err)
			}
			if tc.backend == "native" {
				if _, err := os.Stat(filepath.Join(laneDir, "sessions", sessionUUID+".jsonl")); err != nil {
					t.Fatalf("missing native session transcript beside brief: %v", err)
				}
			}
		})
	}

	t.Run("fails-when-lane-dir-read-only", func(t *testing.T) {
		c := LaneConfinement{
			RepoRoot:   repo,
			CommonDir:  common,
			TargetDir:  workDir,
			ScratchDir: filepath.Join(laneDir, "scratch", "run-ro-check"),
		}
		if err := os.MkdirAll(c.ScratchDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(filepath.Join(backendsDir, "pi", "run-pi"),
			"--backend", "pi", "--model", "test/model", "--effort", "low", "--brief", "../brief.md", "--target", workDir)
		cmd.Dir = workDir
		cmd.Env = append(os.Environ(),
			"YOLO_DURABLE_DIR="+c.ScratchDir,
			"TILLR_RUN_ID=run-ro-check",
		)
		if reason, err := prepareLaneConfinementCmd(cmd, c); reason != nil || err != nil {
			t.Fatalf("prepare: %v %v", reason, err)
		}
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected run-pi to fail when lane dir is read-only, got exit 0:\n%s", out)
		}
		if !strings.Contains(string(out), "Read-only file system") {
			t.Fatalf("expected Read-only file system error, got:\n%s", out)
		}
	})
}

// A status pipe that closes with no start status (the supervisor was killed between
// starting the target and reporting "ok") is reported as errNSStatusClosed, so Exec can
// tell it from a real start failure when the context has ended.
func TestNSStatusPipeClosedBeforeStartIsDistinguishable(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &linuxNSStatusPipe{r: r, w: w}
	defer p.close()
	// waitStart closes the parent's write end; closing the only other one is the EOF.
	err = p.waitStart()
	if !errors.Is(err, errNSStatusClosed) {
		t.Fatalf("waitStart = %v, want errNSStatusClosed", err)
	}
}

func TestNSStatusPipeErrStatusIsNotClosed(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &linuxNSStatusPipe{r: r}
	defer p.close()
	if _, err := fmt.Fprintln(w, "err:boom"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	err = p.waitStart()
	if err == nil || errors.Is(err, errNSStatusClosed) {
		t.Fatalf("waitStart = %v, want a plain start error", err)
	}
}
