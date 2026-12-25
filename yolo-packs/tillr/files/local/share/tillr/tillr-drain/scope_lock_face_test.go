package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/scopelock"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/store"
)

// loopToolArgs is the minimal loop invocation for setupMinimalLoopCheckRoot, with extra flags.
func loopToolArgs(root, storePath, itemStub string, extra ...string) []string {
	args := []string{"loop", "--root", root, "--store", storePath, "--item-bin", itemStub,
		"--brief-template", filepath.Join(root, "brief.md"),
		"--gate", "/bin/true", "--land", "/bin/true", "--verdict", "/bin/true"}
	return append(args, extra...)
}

func TestLoopToolUnknownProfileRefusesStartup(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
	writeLoopPolicyFile(t, filepath.Join(root, ".tillr.toml"), "[tools.alpha]\nowns = [\"tools/alpha/**\"]\n")

	code, out := invoke(t, loopToolArgs(root, storePath, itemStub, "--check", "--tool", "nope")...)
	if code != 2 {
		t.Fatalf("loop --tool nope exited %d, want 2 (usage): %s", code, out)
	}
	if !strings.Contains(string(out), "--tool: unknown tool \"nope\"") || !strings.Contains(string(out), "alpha") {
		t.Fatalf("loop --tool nope did not name the unknown profile and the declared ones: %s", out)
	}
}

func TestLoopToolConflictingFlagsRefuseStartup(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
	writeLoopPolicyFile(t, filepath.Join(root, ".tillr.toml"), "[tools.beta]\nowns = [\"tools/beta/**\"]\n")

	// --tool names a profile this repository does not declare.
	code, out := invoke(t, loopToolArgs(root, storePath, itemStub, "--check", "--tool", "alpha")...)
	if code != 2 || !strings.Contains(string(out), "--tool: unknown tool \"alpha\"") {
		t.Fatalf("loop --tool alpha exited %d, want 2 naming the undeclared profile: %s", code, out)
	}

	// --scope-owns is not a loop flag: owns come from [tools.<name>] in .tillr.toml only.
	code, out = invoke(t, loopToolArgs(root, storePath, itemStub, "--check", "--tool", "beta", "--scope-owns", "tools/beta/**")...)
	if code != 2 || !strings.Contains(string(out), "flag provided but not defined") || !strings.Contains(string(out), "scope-owns") {
		t.Fatalf("loop --scope-owns exited %d, want 2 refusing the flag by name: %s", code, out)
	}
}

func TestScopeLockDirConflictRefusesStartup(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
	writeLoopPolicyFile(t, filepath.Join(root, ".tillr.toml"), "[tools.alpha]\nowns = [\"tools/alpha/**\"]\n")
	lockDir := t.TempDir()
	beta, err := scopelock.Acquire(lockDir, "/work/beta", "beta", []string{"tools/alpha/cmd/**"})
	if err != nil {
		t.Fatal(err)
	}
	defer beta.Close()

	// A live drain of another tool holds an owns that overlaps alpha's, so this non-check start is refused.
	code, out := invoke(t, loopToolArgs(root, storePath, itemStub, "--exit-when-drained", "--tool", "alpha", "--scope-lock-dir", lockDir)...)
	if code == 0 {
		t.Fatalf("loop started beside an overlapping live lease: %s", out)
	}
	for _, want := range []string{"scope lock conflict", "tool \"beta\"", "/work/beta", "tools/alpha/cmd/**"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("scope lock refusal lacks %q: %s", want, out)
		}
	}
	if _, err := os.Stat(scopelock.LeasePath(lockDir, "/work/beta", "beta")); err != nil {
		t.Fatalf("the refused start reclaimed the live lease: %v", err)
	}
}

type scopeLoopProcess struct {
	cmd     *exec.Cmd
	output  bytes.Buffer
	done    chan struct{}
	waitErr error
	probe   *os.File
	stopped bool
}

func startScopeLoop(t *testing.T, root, storePath, itemStub, lockDir, tool string) *scopeLoopProcess {
	t.Helper()
	// The CLI probes the gate after acquiring its scope lease. Hold it at that
	// probe so unrelated loop work cannot release the lease during the assertions.
	gate := filepath.Join(t.TempDir(), "gate")
	fifo := gate + ".fifo"
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gate, []byte("#!/bin/sh\nread -r release < \"$0.fifo\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := &scopeLoopProcess{done: make(chan struct{})}
	p.cmd = exec.Command(drainBin(t), loopToolArgs(root, storePath, itemStub, "--tool", tool, "--scope-lock-dir", lockDir, "--gate", gate)...)
	p.cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+t.TempDir())
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.Stdout = &p.output
	p.cmd.Stderr = &p.output
	if err := p.cmd.Start(); err != nil {
		t.Fatalf("starting %s drain in %s: %v", tool, root, err)
	}
	go func() {
		p.waitErr = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() { stopScopeLoop(t, p) })

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-p.done:
			t.Fatalf("%s drain in %s exited before reaching the gate probe: %v\n%s", tool, root, p.waitErr, p.output.String())
		default:
		}
		// A nonblocking writer can open only after the probe opens the read end.
		// Keep the writer open and send nothing, so the probe cannot return.
		probe, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			p.probe = probe
			return p
		}
		if !errors.Is(err, syscall.ENXIO) {
			t.Fatalf("opening gate probe FIFO: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	stopScopeLoop(t, p)
	t.Fatalf("timed out waiting for %s drain in %s to reach the gate probe\n%s", tool, root, p.output.String())
	return nil
}

func stopScopeLoop(t *testing.T, p *scopeLoopProcess) {
	t.Helper()
	if p.stopped {
		return
	}
	p.stopped = true
	// Stop both the drain and its blocked probe before closing the FIFO.
	_ = procgroup.Kill(p.cmd.Process.Pid)
	if p.probe != nil {
		_ = p.probe.Close()
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatalf("drain %d did not stop after kill", p.cmd.Process.Pid)
	}
}

func scopeGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func initScopeStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	def := `{"definition":"scope","version":1,"states":["in-queue","confirmed"],"ready":"in-queue","blocked":"in-queue","closed":"confirmed","finished":["confirmed"],"transitions":[{"from":"in-queue","to":"confirmed"}],"prerequisites":[],"completes":"landing","brief_template":"brief.md"}`
	if _, err := definition.Set(context.Background(), s, []byte(def)); err != nil {
		t.Fatal(err)
	}
	return path
}

func cloneScopeFixture(t *testing.T) (alphaRoot, betaRoot, itemStub, alphaStore, betaStore, lockDir string) {
	t.Helper()
	source, _, itemStub := setupMinimalLoopCheckRoot(t)
	writeLoopPolicyFile(t, filepath.Join(source, ".tillr.toml"), `[tools.alpha]
owns = ["tools/alpha/**"]

[tools.beta]
owns = ["tools/beta/**"]

[tools.overlap]
owns = ["tools/alpha/cmd/**"]
`)
	scopeGit(t, source, "init", "-b", "main")
	scopeGit(t, source, "add", ".")
	scopeGit(t, source, "commit", "-m", "scope fixture")

	root := t.TempDir()
	alphaRoot = filepath.Join(root, "alpha-clone")
	betaRoot = filepath.Join(root, "beta-clone")
	if out, err := exec.Command("git", "clone", "--no-local", source, alphaRoot).CombinedOutput(); err != nil {
		t.Fatalf("cloning alpha root: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "clone", "--no-local", source, betaRoot).CombinedOutput(); err != nil {
		t.Fatalf("cloning beta root: %v\n%s", err, out)
	}
	return alphaRoot, betaRoot, itemStub, initScopeStore(t), initScopeStore(t), t.TempDir()
}

func scopeCandidate(t *testing.T, root, path string) (base, head, tree string) {
	t.Helper()
	base = scopeGit(t, root, "rev-parse", "HEAD")
	scopeGit(t, root, "checkout", "-b", "candidate-"+strings.NewReplacer("/", "-", ".", "-").Replace(path))
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("candidate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scopeGit(t, root, "add", path)
	scopeGit(t, root, "commit", "-m", "candidate "+path)
	head = scopeGit(t, root, "rev-parse", "HEAD")
	tree = scopeGit(t, root, "rev-parse", "HEAD^{tree}")
	scopeGit(t, root, "checkout", "main")
	return base, head, tree
}

func scopeVerdict(t *testing.T, base, tree string) string {
	t.Helper()
	payload := map[string]any{
		"verdict_id": "verdict-scope", "plan_id": "plan-scope",
		"registry_digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
		"base_sha":        base, "tree_sha": tree, "result": "pass", "checks": []any{},
	}
	path := filepath.Join(t.TempDir(), "verdict.json")
	if err := os.WriteFile(path, []byte(envelope("gate.verdict", "verdict-scope", payload)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func landScopeCandidate(t *testing.T, root, store, base, head, verdict string, shared ...string) (int, []byte) {
	t.Helper()
	args := []string{"pass", "--store", store, "--repo", root, "--item", "item-scope", "--run", "run-scope",
		"--base", base, "--head", head, "--verdict", verdict, "--now", "2026-12-23T00:00:00Z",
		"--scope-owns", "tools/alpha/**"}
	for _, path := range shared {
		args = append(args, "--shared-path", path)
	}
	cmd := exec.Command(siblingBinaries["land"].Path(t), args...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, out
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), out
	}
	t.Fatalf("running land: %v", err)
	return -1, out
}

func TestTwoFullClonesScopeOwnershipAcrossSharedLockDir(t *testing.T) {
	alphaRoot, betaRoot, itemStub, alphaStore, betaStore, lockDir := cloneScopeFixture(t)
	alpha := startScopeLoop(t, alphaRoot, alphaStore, itemStub, lockDir, "alpha")
	beta := startScopeLoop(t, betaRoot, betaStore, itemStub, lockDir, "beta")

	for _, lease := range []struct{ root, tool string }{{alphaRoot, "alpha"}, {betaRoot, "beta"}} {
		if _, err := os.Stat(scopelock.LeasePath(lockDir, lease.root, lease.tool)); err != nil {
			t.Fatalf("disjoint live %s lease in %s is missing: %v", lease.tool, lease.root, err)
		}
	}

	stopScopeLoop(t, beta)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, drainBin(t), loopToolArgs(betaRoot, betaStore, itemStub, "--tool", "overlap", "--scope-lock-dir", lockDir)...)
	cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("overlapping clone start did not refuse promptly: %v", ctx.Err())
	}
	if err == nil || !strings.Contains(string(out), "scope lock conflict") || !strings.Contains(string(out), alphaRoot) {
		t.Fatalf("overlapping clone start error=%v, want scope lock conflict naming %s:\n%s", err, alphaRoot, out)
	}

	stopScopeLoop(t, alpha)

	base, head, tree := scopeCandidate(t, alphaRoot, "docs/shared.txt")
	verdict := scopeVerdict(t, base, tree)
	code, body := landScopeCandidate(t, alphaRoot, filepath.Join(t.TempDir(), "land-outside.db"), base, head, verdict)
	if code == 0 {
		t.Fatalf("out-of-scope landing succeeded: %s", body)
	}
	var refused struct {
		Payload struct {
			Result        string   `json:"result"`
			Reason        string   `json:"reason"`
			ConflictPaths []string `json:"conflict_paths"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(body, &refused); err != nil {
		t.Fatalf("decoding out-of-scope landing: %v\n%s", err, body)
	}
	if refused.Payload.Result != "refused" || refused.Payload.Reason != "scope-violation" || len(refused.Payload.ConflictPaths) != 1 || refused.Payload.ConflictPaths[0] != "docs/shared.txt" {
		t.Fatalf("out-of-scope landing = %+v\n%s", refused.Payload, body)
	}
	if got := scopeGit(t, alphaRoot, "rev-parse", "main"); got != base {
		t.Fatalf("out-of-scope refusal moved alpha trunk to %s, want %s", got, base)
	}

	base, head, tree = scopeCandidate(t, betaRoot, "docs/shared.txt")
	verdict = scopeVerdict(t, base, tree)
	code, body = landScopeCandidate(t, betaRoot, filepath.Join(t.TempDir(), "land-shared.db"), base, head, verdict, "docs/shared.txt")
	if code != 0 {
		t.Fatalf("shared-path landing exited %d: %s", code, body)
	}
	var landed struct {
		Payload struct {
			Result string `json:"result"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(body, &landed); err != nil || landed.Payload.Result != "landed" {
		t.Fatalf("shared-path landing did not land: err=%v result=%q\n%s", err, landed.Payload.Result, body)
	}
}
