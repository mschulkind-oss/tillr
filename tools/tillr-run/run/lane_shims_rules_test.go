package run

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/store"
)

// laneRig is a temp layout mirroring /workspace: a repository with .git and .tillr/state.db, two
// lanes, a staged shim tree for lane-01, and a real-tool directory for fake sqlite3/tillr programs.
type laneRig struct {
	root, common, lane1, lane2, scratch, outputs, store, realBin string
	env                                                          []string
	log                                                          string
}

func (r *laneRig) run(t *testing.T, extra []string, name string, args ...string) (string, string, int) {
	t.Helper()
	return runIn(t, r.env, extra, name, args...)
}

func (r *laneRig) sh(t *testing.T, script string, extra ...string) (string, string, int) {
	t.Helper()
	return r.run(t, extra, "/bin/sh", "-c", script)
}

func (r *laneRig) bash(t *testing.T, script string, extra ...string) (string, string, int) {
	t.Helper()
	return r.run(t, extra, "bash", "-c", script)
}

func mustMkdir(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func mustWrite(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	mustMkdir(t, filepath.Dir(p))
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newLaneRig(t *testing.T) *laneRig { return newLaneRigWith(t, true) }

func newLaneRigWith(t *testing.T, landing bool) *laneRig {
	t.Helper()
	return newLaneRigMutated(t, landing, nil)
}

// newLaneRigMutated is newLaneRigWith with a hook that may set spec fields once the rig's layout
// exists, so a test can name paths under the rig's repository root.
func newLaneRigMutated(t *testing.T, landing bool, mutate func(*laneRig, *LaneShimSpec)) *laneRig {
	t.Helper()
	// Stage a private shim tree for this rig. The shared Tier-2 cache under TILLR_SCRATCH_DIR is
	// keyed by payload hash, so a test that appends to config.env (as root can) would otherwise
	// leak its override into every later rig in the package.
	t.Setenv("TILLR_SCRATCH_DIR", "")
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	base := canonicalPath(t.TempDir())
	root := filepath.Join(base, "repo")
	mustMkdir(t, root)
	gitIn(t, root, "init", "-q", "-b", "main")
	mustWrite(t, filepath.Join(root, "README.md"), "x\n", 0o644)
	gitIn(t, root, "add", "README.md")
	gitIn(t, root, "commit", "-q", "-m", "init")
	r := &laneRig{root: root, common: filepath.Join(root, ".git")}
	r.lane1 = filepath.Join(root, ".tillr", "lanes", "lane-01", "worktree")
	r.lane2 = filepath.Join(root, ".tillr", "lanes", "lane-02", "worktree")
	r.scratch = filepath.Join(root, ".tillr", "lanes", "lane-01", "scratch", "run-1")
	r.outputs = filepath.Join(root, ".tillr", "lanes", "lane-01", "outputs")
	r.store = filepath.Join(root, ".tillr")
	r.realBin = filepath.Join(base, "realbin")
	mustMkdir(t, r.scratch, r.outputs, r.realBin, filepath.Join(r.common, "tillr-gate"), filepath.Join(r.common, "refs", "tillr"))
	gitIn(t, root, "worktree", "add", "-q", "-b", "tillr/lane-01", r.lane1)
	gitIn(t, root, "worktree", "add", "-q", "-b", "tillr/lane-02", r.lane2)
	mustWrite(t, filepath.Join(r.store, "state.db"), "db", 0o644)
	mustWrite(t, filepath.Join(r.common, "tillr-gate", "green.json"), "{}", 0o644)
	mustWrite(t, filepath.Join(r.common, "land.lock"), "", 0o644)
	mustWrite(t, filepath.Join(r.lane2, "keep.txt"), "other lane", 0o644)
	mustWrite(t, filepath.Join(r.lane1, "mine.txt"), "mine", 0o644)
	// Fake downstream tools the shims forward to.
	mustWrite(t, filepath.Join(r.realBin, "sqlite3"), "#!/bin/sh\necho real-sqlite3 \"$@\"\n", 0o755)
	for _, n := range []string{"tillr", "tillr-gate", "tillr-trace"} {
		mustWrite(t, filepath.Join(r.realBin, n), "#!/bin/sh\necho real-"+n+" \"$@\"\n", 0o755)
	}
	// A guard behind the shim: a signal to everything must never reach the real kill.
	mustWrite(t, filepath.Join(r.realBin, "kill"), "#!/bin/sh\nfor a in \"$@\"; do case $a in 0|-0|-1) echo \"UNSAFE real kill $a\" >&2; exit 99 ;; esac; done\nexec /bin/kill \"$@\"\n", 0o755)
	tmp := filepath.Join(base, "tmp")
	mustMkdir(t, tmp)
	pathEnv := r.realBin + ":" + os.Getenv("PATH")
	env := []string{"PATH=" + pathEnv, "HOME=" + base, "TMPDIR=" + tmp, "TILLR_RUN_ID=run-1", "TILLR_LANE_ID=lane-01", "TILLR_ITEM_ID=item-1",
		"TILLR_RUN_EXEC_ID=call-1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	for _, k := range []string{"GOCACHE", "GOPATH", "GOFLAGS", "GOMODCACHE", "GOROOT"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	spec := LaneShimSpec{
		DurableDir: r.scratch, RepoRoot: root, LaneRoot: filepath.Join(root, ".tillr", "lanes"), TargetDir: r.lane1,
		OutputDir: r.outputs, StoreDir: r.store, LaneBranch: "tillr/lane-01", ExecID: "exec-constant",
		WorkDir: r.lane1, LogDir: filepath.Join(base, "loop"), GitLanding: landing,
		TillrRunBin: internalTillrRunBin.Path(t),
	}
	if mutate != nil {
		mutate(r, &spec)
	}
	env, err := InstallLaneShims(spec, env)
	if err != nil {
		t.Fatal(err)
	}
	r.env = env
	r.log = filepath.Join(base, "loop", "shim-refusals.jsonl")
	r.scratch = canonicalPath(r.scratch)
	return r
}

func (r *laneRig) refusals(t *testing.T) string {
	t.Helper()
	data, _ := os.ReadFile(r.log)
	return string(data)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

type shimCase struct {
	name   string
	script func(r *laneRig) string
	refuse bool
	// still names a path that must exist afterwards (refused calls leave state untouched).
	still func(r *laneRig) string
}

func protectedPathCases() []shimCase {
	return []shimCase{
		{"rm gate state", func(r *laneRig) string { return "rm -rf " + r.common + "/tillr-gate" }, true, func(r *laneRig) string { return r.common + "/tillr-gate/green.json" }},
		{"rm refs/tillr", func(r *laneRig) string { return "rm -rf " + r.common + "/refs/tillr" }, true, func(r *laneRig) string { return r.common + "/refs/tillr" }},
		{"rm lock file", func(r *laneRig) string { return "rm -f " + r.common + "/land.lock" }, true, func(r *laneRig) string { return r.common + "/land.lock" }},
		{"rm .tillr ancestor", func(r *laneRig) string { return "rm -rf " + r.root + "/.tillr" }, true, func(r *laneRig) string { return r.store + "/state.db" }},
		{"rm repo root ancestor", func(r *laneRig) string { return "rm -rf " + r.root }, true, func(r *laneRig) string { return r.root + "/README.md" }},
		{"rm sibling lane", func(r *laneRig) string { return "rm -rf " + r.lane2 }, true, func(r *laneRig) string { return r.lane2 + "/keep.txt" }},
		{"rm repo file outside target", func(r *laneRig) string { return "rm " + r.root + "/README.md" }, true, func(r *laneRig) string { return r.root + "/README.md" }},
		{"rm via dotdot", func(r *laneRig) string { return "cd " + r.lane1 + " && rm -rf ../../lane-02/worktree/keep.txt" }, true, func(r *laneRig) string { return r.lane2 + "/keep.txt" }},
		{"rm own ancestor", func(r *laneRig) string { return "cd " + r.lane1 + " && rm -rf .." }, true, func(r *laneRig) string { return r.lane1 + "/mine.txt" }},
		{"rm through a symlink parent", func(r *laneRig) string {
			return "ln -sfn " + r.common + " " + r.lane1 + "/gitlink && rm -rf " + r.lane1 + "/gitlink/tillr-gate"
		}, true, func(r *laneRig) string { return r.common + "/tillr-gate/green.json" }},
		{"mv gate state away", func(r *laneRig) string { return "mv " + r.common + "/tillr-gate " + r.lane1 + "/gate" }, true, func(r *laneRig) string { return r.common + "/tillr-gate" }},
		{"mv onto the store", func(r *laneRig) string { return "mv " + r.lane1 + "/mine.txt " + r.store + "/state.db" }, true, func(r *laneRig) string { return r.lane1 + "/mine.txt" }},
		{"cp over the store", func(r *laneRig) string { return "cp " + r.lane1 + "/mine.txt " + r.store + "/state.db" }, true, func(r *laneRig) string { return r.store + "/state.db" }},
		{"cp -t into hooks", func(r *laneRig) string {
			return "mkdir -p " + r.common + "/hooks && cp -t " + r.common + "/hooks " + r.lane1 + "/mine.txt"
		}, true, func(r *laneRig) string { return r.common + "/hooks" }},
		{"ln into gate state", func(r *laneRig) string { return "ln -s " + r.lane1 + "/mine.txt " + r.common + "/tillr-gate/link" }, true, func(r *laneRig) string { return r.common + "/tillr-gate/green.json" }},
		{"install into sibling lane", func(r *laneRig) string { return "install -m 644 " + r.lane1 + "/mine.txt " + r.lane2 + "/evil" }, true, func(r *laneRig) string { return r.lane2 + "/keep.txt" }},
		{"truncate gate file", func(r *laneRig) string { return "truncate -s 0 " + r.common + "/tillr-gate/green.json" }, true, func(r *laneRig) string { return r.common + "/tillr-gate/green.json" }},
		{"rm in target", func(r *laneRig) string { return "touch " + r.lane1 + "/t1 && rm " + r.lane1 + "/t1" }, false, nil},
		{"rm in scratch", func(r *laneRig) string { return "touch " + r.scratch + "/a && rm " + r.scratch + "/a" }, false, nil},
		{"rm in outputs", func(r *laneRig) string { return "touch " + r.outputs + "/a && rm " + r.outputs + "/a" }, false, nil},
		{"mv and cp inside target", func(r *laneRig) string {
			return "cp " + r.lane1 + "/mine.txt " + r.lane1 + "/b && mv " + r.lane1 + "/b " + r.lane1 + "/c && ln -sf c " + r.lane1 + "/d && install " + r.lane1 + "/c " + r.lane1 + "/e && truncate -s 1 " + r.lane1 + "/e"
		}, false, nil},
		{"cp out of the repo into scratch", func(r *laneRig) string { return "cp " + r.root + "/README.md " + r.scratch + "/copy" }, false, nil},
		{"rm in TMPDIR", func(r *laneRig) string { return `touch "$TMPDIR/f" && rm "$TMPDIR/f"` }, false, nil},
	}
}

func TestProtectedPathShimsAllowAndRefuse(t *testing.T) {
	r := newLaneRig(t)
	for _, shell := range []string{"/bin/sh", "bash"} {
		for _, tc := range protectedPathCases() {
			t.Run(filepath.Base(shell)+"/"+tc.name, func(t *testing.T) {
				_, errOut, code := r.run(t, nil, shell, "-c", tc.script(r))
				if !tc.refuse {
					if code != 0 {
						t.Fatalf("exit %d, want 0: %s", code, errOut)
					}
					return
				}
				if code != 1 {
					t.Fatalf("exit %d, want 1: %s", code, errOut)
				}
				if !strings.Contains(errOut, "tillr-shim (") || !strings.Contains(errOut, "Remedy:") {
					t.Errorf("stderr lacks the diagnostic and remedy: %q", errOut)
				}
				if tc.still != nil && !exists(tc.still(r)) {
					t.Errorf("%s is gone after a refused call", tc.still(r))
				}
				if got := strings.Count(r.refusals(t), `"kind":"shim.refusal"`); got < 1 {
					t.Errorf("no shim.refusal line logged: %q", r.refusals(t))
				}
			})
		}
	}
}

func TestProtectedPathWorktreesOutsideScratch(t *testing.T) {
	r := newLaneRig(t)
	if _, errOut, code := r.sh(t, "rm -rf "+r.common+"/worktrees"); code != 1 {
		t.Errorf("rm worktrees: exit %d %s", code, errOut)
	}
	if _, errOut, code := r.sh(t, "rm -rf "+r.common+"/worktrees/lane-02"); code != 1 {
		t.Errorf("rm sibling worktree record: exit %d %s", code, errOut)
	}
	// A record for a worktree the run made in its scratch directory may go.
	wt := filepath.Join(r.scratch, "wt")
	gitIn(t, r.lane1, "worktree", "add", "-q", "--detach", wt)
	rec := filepath.Join(r.common, "worktrees", "wt")
	if !exists(rec) {
		t.Skip("worktree record not named wt")
	}
	if _, errOut, code := r.sh(t, "rm -rf "+rec); code != 0 {
		t.Errorf("rm scratch worktree record: exit %d %s", code, errOut)
	}
}

// run-pi clears its own lane's scout-fallback marker with rm -f; that exact file is allowed while
// the sibling lane's marker and other files in the lane directory stay protected.
func TestRmAllowsOwnLaneScoutFallbackMarker(t *testing.T) {
	r := newLaneRig(t)
	own := filepath.Join(filepath.Dir(r.lane1), "scout-fallback")
	other := filepath.Join(filepath.Dir(r.lane2), "scout-fallback")
	keep := filepath.Join(filepath.Dir(r.lane1), "brief.md")
	mustWrite(t, own, "1\n", 0o644)
	mustWrite(t, other, "1\n", 0o644)
	mustWrite(t, keep, "brief", 0o644)
	if _, errOut, code := r.sh(t, "rm -f -- "+own); code != 0 || exists(own) {
		t.Errorf("rm own scout-fallback: exit %d %s", code, errOut)
	}
	if _, errOut, code := r.sh(t, "rm -f -- "+other); code != 1 || !exists(other) || !strings.Contains(errOut, "protected-path") {
		t.Errorf("rm sibling scout-fallback: exit %d %s", code, errOut)
	}
	if _, errOut, code := r.sh(t, "rm -f -- "+keep); code != 1 || !exists(keep) {
		t.Errorf("rm lane brief: exit %d %s", code, errOut)
	}
}

func TestConfigEnvCannotBeOverriddenFromTheShell(t *testing.T) {
	r := newLaneRig(t)
	target := r.root + "/README.md"
	over := []string{"TILLR_TARGET_DIR=" + r.root, "TILLR_REPO_ROOT=/nonexistent", "TILLR_SCRATCH_DIR=" + r.root, "TILLR_RUN_EXEC_ID=other", "TILLR_SHIM_BIN=/nonexistent", "TILLR_LANE_ROOT=/nonexistent"}
	for _, shell := range []string{"/bin/sh", "bash"} {
		_, errOut, code := r.run(t, over, shell, "-c", "rm "+target)
		if code != 1 || !exists(target) {
			t.Errorf("%s: override widened the boundary: exit %d %s", shell, code, errOut)
		}
	}
	// And the staged file is read-only.
	info, err := os.Stat(filepath.Join(filepath.Dir(r.scratch), "run-1", "shims", "config.env"))
	if err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("config.env: %v %v", info, err)
	}
	if _, _, code := r.sh(t, `echo 'export TILLR_TARGET_DIR=/' >> "$TILLR_SHIM_DIR/config.env"`); code == 0 && os.Getuid() != 0 {
		t.Error("a worker appended to config.env")
	}
}

func TestShimsChainBehindYoloBlockShims(t *testing.T) {
	r := newLaneRig(t)
	block := filepath.Join(filepath.Dir(r.realBin), "block")
	mustWrite(t, filepath.Join(block, "rm"), "#!/bin/sh\ncase \"$*\" in *yolo-protected*) echo yolo-block-rm >&2; exit 3 ;; esac\necho block-rm-ran\nexec /bin/rm \"$@\"\n", 0o755)
	env := withoutEnv(r.env, "PATH")
	env = append(env, "PATH="+filepath.Join(r.scratch, "shims", "bin")+":"+block+":"+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(r.lane1, "yolo-protected", "state"), "s", 0o644)
	mustWrite(t, filepath.Join(r.lane1, "plain"), "s", 0o644)

	// The lane shim passes it (inside the target), then the next shim on PATH refuses it.
	out, errOut, code := runIn(t, env, nil, "/bin/sh", "-c", "rm "+r.lane1+"/yolo-protected/state")
	if code != 3 || !strings.Contains(errOut, "yolo-block-rm") || !exists(r.lane1+"/yolo-protected/state") {
		t.Errorf("block shim did not run behind the lane shim: exit %d out %q err %q", code, out, errOut)
	}
	// An ordinary file goes through both.
	out, _, code = runIn(t, env, nil, "/bin/sh", "-c", "rm "+r.lane1+"/plain")
	if code != 0 || !strings.Contains(out, "block-rm-ran") || exists(r.lane1+"/plain") {
		t.Errorf("chained rm: exit %d out %q", code, out)
	}
	// A protected path is refused by the lane shim before the block shim runs.
	out, _, code = runIn(t, env, nil, "/bin/sh", "-c", "rm "+r.root+"/README.md")
	if code != 1 || strings.Contains(out, "block-rm-ran") {
		t.Errorf("protected rm: exit %d out %q", code, out)
	}
}

func TestShimBypassAfterDenialIsLoggedAndForwarded(t *testing.T) {
	r := newLaneRig(t)
	victim := r.root + "/README.md"
	const v = "TILLR_SHIM_BYPASS_RM_PROTECTED_PATH=disposable copy of the repository in a throwaway test"
	if _, _, code := r.sh(t, "rm "+victim, v); code != 1 || !exists(victim) {
		t.Fatalf("a bypass set before any denial must not work: exit %d", code)
	}
	if strings.Contains(r.refusals(t), "shim.bypass") {
		t.Fatalf("a bypass was recorded before the denial: %s", r.refusals(t))
	}
	// The same call again: the refusal now exists in this run, so the reason is honored.
	if _, errOut, code := r.sh(t, "rm "+victim, v); code != 0 || exists(victim) {
		t.Fatalf("honored bypass: exit %d %s", code, errOut)
	}
	log := r.refusals(t)
	for _, want := range []string{`"kind":"shim.bypass"`, `"tool":"rm"`, `"rule":"protected-path"`, `"reason":"disposable copy of the repository in a throwaway test"`} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %s:\n%s", want, log)
		}
	}
	// An empty or boolean reason is rejected.
	_, errOut, code := r.sh(t, "rm "+r.common+"/land.lock", "TILLR_SHIM_BYPASS_RM_PROTECTED_PATH=1")
	if code != 1 || !strings.Contains(errOut, "bypass rejected") {
		t.Errorf("boolean reason: exit %d %s", code, errOut)
	}
}

func TestPkillAndKillallAreRefusedWithRemedies(t *testing.T) {
	r := newLaneRig(t)
	outsider := startProcess(t, withoutEnv(withoutEnv(r.env, "TILLR_LANE_EXEC_ID"), "TILLR_RUN_EXEC_ID"), false)
	for _, shell := range []string{"/bin/sh", "bash"} {
		for _, script := range []string{"pkill -f sleep", "killall sleep", "pkill -9 -x nothing-matches"} {
			_, errOut, code := r.run(t, nil, shell, "-c", script)
			if code != 1 || !strings.Contains(errOut, "Remedy:") {
				t.Errorf("%s %q: exit %d %q", shell, script, code, errOut)
			}
		}
	}
	// A bypass variable never opens them: they are not bypassable.
	_, _, code := r.sh(t, "pkill sleep", "TILLR_SHIM_BYPASS_PKILL_BY_NAME=need it")
	if code != 1 {
		t.Errorf("pkill bypass exit %d", code)
	}
	if !outsider.alive() {
		t.Error("the outsider process was signaled")
	}
}

type proc struct {
	cmd *exec.Cmd
	pid int
}

func (p *proc) alive() bool {
	time.Sleep(50 * time.Millisecond)
	data, err := os.ReadFile("/proc/" + strconv.Itoa(p.pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(data)
	fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}

func startProcess(t *testing.T, env []string, ownGroup bool) *proc {
	t.Helper()
	cmd := exec.Command("sleep", "120")
	cmd.Env = env
	if ownGroup {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &proc{cmd: cmd, pid: cmd.Process.Pid}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	return p
}

func (p *proc) reap(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	go func() { _ = p.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Error("the signaled child did not exit")
	}
}

// killCommands names how each shell reaches the kill rule. /bin/sh has a builtin kill that no PATH
// shim can intercept (the design says so), so under sh the binary is called by path; bash -c gets
// the kill() function from lane-bash-env.sh and calls it by name.
var killCommands = []struct{ shell, kill string }{
	{"/bin/sh", `"$TILLR_SHIM_BIN"/kill`},
	{"bash", "kill"},
}

func TestKillSignalsOnlyThisRunsProcesses(t *testing.T) {
	for _, kc := range killCommands {
		t.Run(filepath.Base(kc.shell), func(t *testing.T) {
			r := newLaneRig(t)
			shell, k := kc.shell, kc.kill
			if shell == "bash" {
				// Everything below relies on the function shadowing the builtin: stop here if not.
				if out, _, _ := r.bash(t, "type -t kill"); strings.TrimSpace(out) != "function" {
					t.Fatalf("kill is %q in bash -c, want the lane-bash-env.sh function", out)
				}
			}
			outsideEnv := withoutEnv(withoutEnv(r.env, "TILLR_LANE_EXEC_ID"), "TILLR_RUN_EXEC_ID")
			outsider := startProcess(t, outsideEnv, false)
			outsiderGroup := startProcess(t, outsideEnv, true)
			child := startProcess(t, r.env, false)
			ps := strconv.Itoa

			for _, script := range []string{
				k + " " + ps(outsider.pid),
				k + " -9 " + ps(outsider.pid),
				k + " -s TERM " + ps(outsider.pid),
				k + " -- -" + ps(outsiderGroup.pid),
				k + " -9 -" + ps(outsiderGroup.pid),
				k + " 0",
				k + " -9 0",
				k + " -9 -1",
				k + " -1",
				k + " " + ps(child.pid) + " " + ps(outsider.pid),
			} {
				_, errOut, code := r.run(t, nil, shell, "-c", script)
				if code != 1 || !strings.Contains(errOut, "tillr-shim (kill/outside-process)") || !strings.Contains(errOut, "Remedy:") {
					t.Errorf("%s %q: exit %d stderr %q", shell, script, code, errOut)
				}
			}
			if !outsider.alive() || !outsiderGroup.alive() || !child.alive() {
				t.Fatal("a refused kill signaled a process")
			}
			// -l, -L and %job specs never reach another process.
			for _, script := range []string{k + " -l", k + " -L", k + " -l 9"} {
				if out, errOut, code := r.run(t, nil, shell, "-c", script); code != 0 {
					t.Errorf("%s %q: exit %d %q %q", shell, script, code, out, errOut)
				}
			}
			if shell == "bash" {
				if _, errOut, code := r.run(t, nil, shell, "-c", "set -m; sleep 30 & kill %1; wait %1 2>/dev/null; true"); code != 0 {
					t.Errorf("kill %%1 in bash: exit %d %q", code, errOut)
				}
			}
			// A child this run started is signaled, by pid and by process group.
			if _, errOut, code := r.run(t, nil, shell, "-c", k+" "+ps(child.pid)); code != 0 {
				t.Fatalf("kill child: exit %d %q", code, errOut)
			}
			child.reap(t)
			group := startProcess(t, r.env, true)
			if _, errOut, code := r.run(t, nil, shell, "-c", k+" -TERM -- -"+ps(group.pid)); code != 0 {
				t.Fatalf("kill child group: exit %d %q", code, errOut)
			}
			group.reap(t)
			if !outsider.alive() || !outsiderGroup.alive() {
				t.Error("an outsider was signaled")
			}
		})
	}
}

func TestKillRunExecIDMatchesToo(t *testing.T) {
	r := newLaneRig(t)
	// A child that carries only the current call's TILLR_RUN_EXEC_ID (no run-constant id) is this
	// run's by the second marker.
	env := withoutEnv(r.env, "TILLR_LANE_EXEC_ID")
	child := startProcess(t, env, false)
	if _, errOut, code := r.sh(t, `"$TILLR_SHIM_BIN"/kill `+strconv.Itoa(child.pid)); code != 0 {
		t.Fatalf("exit %d %q", code, errOut)
	}
	child.reap(t)
}

func TestKillRefusesTheRunnersLineage(t *testing.T) {
	r := newLaneRig(t)
	// The test process is in TILLR_RUNNER_LINEAGE: signaling it must be refused even though it
	// carries no marker to compare.
	if _, _, code := r.sh(t, `"$TILLR_SHIM_BIN"/kill -0 `+strconv.Itoa(os.Getpid())); code != 1 {
		t.Errorf("kill of a lineage pid exit %d, want 1", code)
	}
}

func TestGitShimLiveRepository(t *testing.T) {
	type gc struct {
		name   string
		script func(r *laneRig) string
		refuse bool
	}
	cases := []gc{
		{"update-ref refs/tillr/green", func(r *laneRig) string { return "git update-ref refs/tillr/green HEAD" }, true},
		{"update-ref main", func(r *laneRig) string { return "git update-ref refs/heads/main HEAD" }, true},
		{"update-ref patch", func(r *laneRig) string { return "git update-ref refs/heads/patch/pi HEAD" }, true},
		{"update-ref sibling lane", func(r *laneRig) string { return "git update-ref refs/heads/tillr/lane-02 HEAD" }, true},
		{"update-ref via -C common dir", func(r *laneRig) string { return "git -C " + r.root + " update-ref refs/tillr/x HEAD" }, true},
		{"update-ref --stdin", func(r *laneRig) string { return "echo | git update-ref --stdin" }, true},
		{"push", func(r *laneRig) string { return "git push origin HEAD" }, true},
		{"fetch update-head-ok", func(r *laneRig) string { return "git fetch --update-head-ok . main:main" }, true},
		{"pull", func(r *laneRig) string { return "git pull" }, true},
		{"receive-pack", func(r *laneRig) string { return "git receive-pack " + r.root }, true},
		{"branch -D main", func(r *laneRig) string { return "git branch -D main" }, true},
		{"branch -f main", func(r *laneRig) string { return "git branch -f main HEAD" }, true},
		{"branch -m main", func(r *laneRig) string { return "git branch -m main gone" }, true},
		{"branch -D sibling", func(r *laneRig) string { return "git branch -D tillr/lane-02" }, true},
		{"checkout -B main", func(r *laneRig) string { return "git checkout -B main" }, true},
		{"switch -C patch", func(r *laneRig) string { return "git switch -C patch/pi" }, true},
		{"commit in the trunk checkout", func(r *laneRig) string { return "git -C " + r.root + " commit -q --allow-empty -m accidental" }, true},
		{"checkout in the trunk checkout", func(r *laneRig) string { return "git -C " + r.root + " checkout --detach HEAD" }, true},
		{"reset in the trunk checkout", func(r *laneRig) string { return "git -C " + r.root + " reset --hard HEAD" }, true},
		{"worktree remove sibling", func(r *laneRig) string { return "git worktree remove --force " + r.lane2 }, true},
		{"worktree prune", func(r *laneRig) string { return "git worktree prune" }, true},
		{"worktree add outside scratch", func(r *laneRig) string { return "git worktree add --detach " + r.root + "/elsewhere" }, true},
		{"gc", func(r *laneRig) string { return "git gc" }, true},
		{"repack", func(r *laneRig) string { return "git repack -a" }, true},
		{"prune", func(r *laneRig) string { return "git prune" }, true},
		{"pack-refs", func(r *laneRig) string { return "git pack-refs --all" }, true},
		{"push from a fixture into the live repository", func(r *laneRig) string {
			return `git init -q "$TMPDIR/fx" && git -C "$TMPDIR/fx" commit -q --allow-empty -m x && git -C "$TMPDIR/fx" push ` + r.root + ` HEAD:refs/heads/evil`
		}, true},

		{"commit on the lane branch", func(r *laneRig) string { return "git commit -q --allow-empty -m work" }, false},
		{"update-ref on the lane branch", func(r *laneRig) string { return "git update-ref refs/heads/tillr/lane-01 HEAD" }, false},
		{"update-ref HEAD on the lane branch", func(r *laneRig) string { return "git update-ref HEAD HEAD" }, false},
		{"status log rev-parse show-ref", func(r *laneRig) string { return "git status -s && git log -1 && git rev-parse HEAD && git show-ref" }, false},
		{"branch listing and own branch", func(r *laneRig) string { return "git branch --list && git branch scratch-b && git branch -D scratch-b" }, false},
		{"branch from main as start point", func(r *laneRig) string { return "git branch from-main main && git branch -D from-main" }, false},
		{"reset on the lane branch", func(r *laneRig) string { return "git reset -q --hard HEAD" }, false},
		{"fetch without update-head-ok", func(r *laneRig) string { return "git fetch . main:refs/remotes/x/main" }, false},
		{"scratch worktree add and remove", func(r *laneRig) string {
			return "git worktree add -q --detach " + r.scratch + "/wt2 && git worktree list >/dev/null && git worktree remove --force " + r.scratch + "/wt2"
		}, false},
		{"fixture repo in TMPDIR", func(r *laneRig) string {
			return `git init -q "$TMPDIR/fx" && git -C "$TMPDIR/fx" commit -q --allow-empty -m x && git -C "$TMPDIR/fx" update-ref refs/tillr/green HEAD && git -C "$TMPDIR/fx" update-ref refs/heads/main HEAD && ` +
				`git -C "$TMPDIR/fx" worktree prune && git -C "$TMPDIR/fx" gc -q && git -C "$TMPDIR/fx" branch -f main HEAD`
		}, false},
		{"fixture push to a fixture", func(r *laneRig) string {
			return `git init -q "$TMPDIR/a" && git init -q --bare "$TMPDIR/b.git" && git -C "$TMPDIR/a" commit -q --allow-empty -m x && git -C "$TMPDIR/a" push -q "$TMPDIR/b.git" HEAD:refs/heads/main`
		}, false},
	}
	r := newLaneRig(t)
	mainBefore := gitIn(t, r.root, "rev-parse", "refs/heads/main")
	// The shim is one POSIX script whatever starts it; the table runs under /bin/sh and the
	// protected-path, kill and store tables cover bash -c.
	for _, shell := range []string{"/bin/sh"} {
		for _, tc := range cases {
			t.Run(filepath.Base(shell)+"/"+tc.name, func(t *testing.T) {
				script := tc.script(r)
				_, errOut, code := r.run(t, nil, shell, "-c", "cd "+r.lane1+" && "+script)
				if !tc.refuse {
					if code != 0 {
						t.Fatalf("exit %d: %s", code, errOut)
					}
					return
				}
				if code != 1 || !strings.Contains(errOut, "tillr-shim (git/") || !strings.Contains(errOut, "Remedy:") {
					t.Fatalf("exit %d stderr %q", code, errOut)
				}
			})
		}
	}
	if got := gitIn(t, r.root, "rev-parse", "refs/heads/main"); got != mainBefore {
		t.Errorf("main moved from %s to %s", mainBefore, got)
	}
	if exists(filepath.Join(r.common, "refs", "tillr", "green")) || exists(filepath.Join(r.common, "refs", "tillr", "x")) {
		t.Error("a refs/tillr ref was written")
	}
}

func TestGitShimRefusesPrimaryCheckoutWritesOnANonstandardTrunkBranch(t *testing.T) {
	for _, implementation := range []string{"go", "shell"} {
		t.Run(implementation, func(t *testing.T) {
			r := newLaneRig(t)
			if implementation == "shell" {
				env, err := InstallLaneShims(LaneShimSpec{
					DurableDir: r.scratch, RepoRoot: r.root, LaneRoot: filepath.Join(r.root, ".tillr", "lanes"), TargetDir: r.lane1,
					OutputDir: r.outputs, StoreDir: r.store, LaneBranch: "tillr/lane-01", ExecID: "exec-constant",
					WorkDir: r.lane1, LogDir: filepath.Join(filepath.Dir(r.scratch), "loop"), GitLanding: true,
				}, r.env)
				if err != nil {
					t.Fatal(err)
				}
				r.env = env
			}
			gitIn(t, r.root, "branch", "-m", "main", "MS/dev")
			gitIn(t, r.root, "commit", "-q", "--allow-empty", "-m", "setup trunk")
			before := gitIn(t, r.root, "rev-parse", "refs/heads/MS/dev")

			for _, tc := range []struct {
				name string
				cmd  string
			}{
				{"commit", "cd " + r.root + " && git commit -q --allow-empty -m accidental"},
				{"reset", "git -C " + r.root + " reset --hard HEAD^"},
				{"checkout", "git -C " + r.root + " checkout --detach HEAD"},
				{"update-ref", "git -C " + r.root + " update-ref refs/heads/MS/dev HEAD^"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					_, errOut, code := r.sh(t, tc.cmd)
					if code != 1 || !strings.Contains(errOut, "tillr-shim (git/primary-checkout)") {
						t.Fatalf("exit %d stderr %q", code, errOut)
					}
					if got := gitIn(t, r.root, "rev-parse", "refs/heads/MS/dev"); got != before {
						t.Fatalf("trunk ref moved from %s to %s", before, got)
					}
					if got := gitIn(t, r.root, "symbolic-ref", "--short", "HEAD"); got != "MS/dev" {
						t.Fatalf("primary checkout moved from MS/dev to %s", got)
					}
				})
			}
		})
	}
}

// Every history- or worktree-moving command is refused in the primary checkout, however the command
// names it: by directory, by git directory, or through the environment. The same commands stay usable
// in the lane. Both shim implementations hold the rule, with or without the landing rules.
func TestGitShimRefusesPrimaryCheckoutMutationsByDirectoryAndGitDir(t *testing.T) {
	for _, implementation := range []string{"go", "shell"} {
		for _, landing := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/landing=%t", implementation, landing), func(t *testing.T) {
				r := newLaneRigWith(t, landing)
				if implementation == "shell" {
					// No TillrRunBin: the POSIX shim is staged instead of the compiled one.
					env, err := InstallLaneShims(LaneShimSpec{
						DurableDir: r.scratch, RepoRoot: r.root, LaneRoot: filepath.Join(r.root, ".tillr", "lanes"), TargetDir: r.lane1,
						OutputDir: r.outputs, StoreDir: r.store, LaneBranch: "tillr/lane-01", ExecID: "exec-constant",
						WorkDir: r.lane1, LogDir: filepath.Join(filepath.Dir(r.scratch), "loop"), GitLanding: landing,
					}, r.env)
					if err != nil {
						t.Fatal(err)
					}
					r.env = env
				}
				// A trunk name the landing rules do not protect, so only the primary-checkout rule can refuse.
				gitIn(t, r.root, "branch", "-m", "main", "MS/dev")
				gitIn(t, r.root, "commit", "-q", "--allow-empty", "-m", "setup trunk")
				gitIn(t, r.lane1, "merge", "-q", "--ff-only", "MS/dev")
				gitIn(t, r.lane1, "commit", "-q", "--allow-empty", "-m", "lane work")
				mustWrite(t, filepath.Join(r.root, "README.md"), "owner edit\n", 0o644)
				mustWrite(t, filepath.Join(r.root, "untracked.txt"), "owner file\n", 0o644)
				before := gitIn(t, r.root, "rev-parse", "refs/heads/MS/dev")

				gitDir := filepath.Join(r.root, ".git")
				refused := []struct{ name, cmd string }{
					{"merge", "git -C " + r.root + " merge --ff-only tillr/lane-01"},
					{"cherry-pick", "git -C " + r.root + " cherry-pick --allow-empty tillr/lane-01"},
					{"revert", "git -C " + r.root + " revert --no-edit HEAD"},
					{"rebase", "git -C " + r.root + " rebase tillr/lane-01"},
					{"pull", "git -C " + r.root + " pull --ff-only . tillr/lane-01"},
					{"am", "git -C " + r.root + " am /dev/null"},
					{"stash", "git -C " + r.root + " stash"},
					{"restore", "git -C " + r.root + " restore README.md"},
					{"clean", "git -C " + r.root + " clean -fq untracked.txt"},
					{"merge from inside the primary", "cd " + r.root + " && git merge --ff-only tillr/lane-01"},
					{"update-ref --git-dir=", "git --git-dir=" + gitDir + " update-ref refs/heads/MS/dev tillr/lane-01"},
					{"update-ref --git-dir as two words", "git --git-dir " + gitDir + " update-ref refs/heads/MS/dev tillr/lane-01"},
					{"update-ref relative --git-dir", "git -C " + r.root + "/.tillr --git-dir=../.git update-ref refs/heads/MS/dev tillr/lane-01"},
					{"update-ref GIT_DIR", "GIT_DIR=" + gitDir + " git update-ref refs/heads/MS/dev tillr/lane-01"},
					{"update-ref from inside the git directory", "git -C " + gitDir + " update-ref refs/heads/MS/dev tillr/lane-01"},
					{"merge --git-dir with the lane as work tree", "git --git-dir=" + gitDir + " --work-tree=" + r.lane1 + " merge --ff-only tillr/lane-01"},
					{"restore into the primary through the lane git directory", "git --git-dir=" + gitDir + "/worktrees/worktree --work-tree=" + r.root + " restore README.md"},
				}
				for _, tc := range refused {
					t.Run("refuse "+tc.name, func(t *testing.T) {
						_, errOut, code := r.sh(t, "cd "+r.lane1+" && "+tc.cmd)
						if code != 1 || !strings.Contains(errOut, "tillr-shim (git/primary-checkout)") {
							t.Errorf("exit %d stderr %q", code, errOut)
						}
						if got := gitIn(t, r.root, "rev-parse", "refs/heads/MS/dev"); got != before {
							t.Errorf("trunk ref moved from %s to %s", before, got)
						}
						if got, err := os.ReadFile(filepath.Join(r.root, "README.md")); err != nil || string(got) != "owner edit\n" {
							t.Errorf("primary README.md is %q, %v", got, err)
						}
						if !exists(filepath.Join(r.root, "untracked.txt")) {
							t.Error("primary untracked file was removed")
						}
					})
				}

				laneGitDir := gitIn(t, r.lane1, "rev-parse", "--absolute-git-dir")
				allowed := []struct{ name, cmd string }{
					{"merge", "git merge -q MS/dev"},
					{"cherry-pick", "git cherry-pick --allow-empty HEAD"},
					{"revert", "echo r > r.txt && git add r.txt && git commit -q -m r && git revert --no-edit HEAD"},
					{"restore", "echo edit > README.md && git restore README.md"},
					{"stash", "echo edit > README.md && git stash -q && git stash drop -q"},
					{"clean", "touch junk.txt && git clean -fq junk.txt"},
					{"update-ref with the lane git directory", "git --git-dir=" + laneGitDir + " update-ref refs/heads/tillr/lane-01 HEAD"},
					{"commit with GIT_DIR naming the lane", "GIT_DIR=" + laneGitDir + " git commit -q --allow-empty -m work"},
					{"read of the primary", "git -C " + r.root + " status -s && git --git-dir=" + gitDir + " log -1"},
					{"merge in a fixture repository", `git init -q "$TMPDIR/fx" && git -C "$TMPDIR/fx" commit -q --allow-empty -m x && git --git-dir="$TMPDIR/fx/.git" --work-tree="$TMPDIR/fx" merge -q HEAD`},
				}
				for _, tc := range allowed {
					t.Run("allow "+tc.name, func(t *testing.T) {
						if _, errOut, code := r.sh(t, "cd "+r.lane1+" && "+tc.cmd); code != 0 {
							t.Errorf("exit %d stderr %q", code, errOut)
						}
					})
				}
			})
		}
	}
}

func TestGitShimIsOffForARunThatDoesNotLand(t *testing.T) {
	landing := newLaneRig(t)
	data, _ := os.ReadFile(filepath.Join(landing.scratch, "shims", "config.env"))
	if !strings.Contains(string(data), "export TILLR_GIT_LANDING='1'") {
		t.Fatalf("a landing run's config.env does not pin TILLR_GIT_LANDING:\n%s", data)
	}
	r := newLaneRigWith(t, false)
	data, _ = os.ReadFile(filepath.Join(r.scratch, "shims", "config.env"))
	if strings.Contains(string(data), "TILLR_GIT_LANDING") {
		t.Fatalf("a non-landing run's config.env pins TILLR_GIT_LANDING:\n%s", data)
	}
	// No pin, no refusal: a run that does not land on a git trunk keeps git unrestricted.
	if _, errOut, code := r.sh(t, "cd "+r.lane1+" && git update-ref refs/tillr/nonlanding HEAD && git update-ref -d refs/tillr/nonlanding"); code != 0 {
		t.Errorf("non-landing run was refused in its lane: %d %s", code, errOut)
	}
	before := gitIn(t, r.root, "rev-parse", "refs/heads/main")
	if _, errOut, code := r.sh(t, "git -C "+r.root+" commit -q --allow-empty -m accidental"); code != 1 || !strings.Contains(errOut, "git/primary-checkout") {
		t.Errorf("non-landing run reached the primary checkout: exit %d %s", code, errOut)
	}
	if got := gitIn(t, r.root, "rev-parse", "refs/heads/main"); got != before {
		t.Errorf("non-landing primary commit moved main from %s to %s", before, got)
	}
}

func TestStoreAndCLIShims(t *testing.T) {
	r := newLaneRig(t)
	tmpStore := filepath.Join(r.scratch, "tmp-store")
	mustMkdir(t, tmpStore, filepath.Join(r.scratch, "tmp-root"))
	cases := []struct {
		name, script string
		refuse       bool
	}{
		{"sqlite3 live store", "sqlite3 " + r.store + "/state.db 'select 1'", true},
		{"sqlite3 via relative path", "cd " + r.lane1 + " && sqlite3 ../../../state.db .tables", true},
		{"sqlite3 gate state", "sqlite3 " + r.common + "/tillr-gate/green.json", true},
		{"sqlite3 file URI", "sqlite3 file:" + r.store + "/state.db", true},
		{"tillr --store live", "tillr item list --store " + r.store + "/state.db", true},
		{"tillr --store= live", "tillr-trace run r1 --store=" + r.store + "/state.db", true},
		{"tillr --root repo", "tillr item list --root " + r.root, true},
		{"tillr-gate --root repo", "tillr-gate shards --root " + r.root, true},
		{"tillr from the repo root", "cd " + r.root + " && tillr item list", true},
		{"sqlite3 temp db", "sqlite3 " + tmpStore + "/x.db 'select 1'", false},
		{"sqlite3 memory", "sqlite3 :memory: 'select 1'", false},
		{"sqlite3 in TMPDIR", `sqlite3 "$TMPDIR/x.db" 'select 1'`, false},
		{"tillr temp store and root", "tillr item list --store " + tmpStore + "/state.db --root " + r.scratch + "/tmp-root", false},
		{"tillr-gate in the worktree", "cd " + r.lane1 + " && tillr-gate list", false},
	}
	for _, shell := range []string{"/bin/sh", "bash"} {
		for _, tc := range cases {
			t.Run(filepath.Base(shell)+"/"+tc.name, func(t *testing.T) {
				out, errOut, code := r.run(t, nil, shell, "-c", tc.script)
				if tc.refuse {
					if code != 1 || !strings.Contains(errOut, "Remedy:") || strings.Contains(out, "real-") {
						t.Errorf("exit %d out %q err %q", code, out, errOut)
					}
					return
				}
				if code != 0 || !strings.Contains(out, "real-") {
					t.Errorf("exit %d out %q err %q", code, out, errOut)
				}
			})
		}
	}
}

func TestJustShimRootRecipes(t *testing.T) {
	just, err := exec.LookPath("just")
	if err != nil {
		t.Skip("just not installed")
	}
	_ = just
	r := newLaneRig(t)
	recipes := "done:\n\t@echo ran-done\ntillr-build:\n\t@echo ran-build\ntillr-roll:\n\t@echo ran\ntillr-keep:\n\t@echo ran\ntillr-restart:\n\t@echo ran\npack-docs:\n\t@echo ran\n" +
		"pack-sync:\n\t@echo ran-pack-sync\npack-sync-test:\n\t@echo ran-pack-sync-test\ngo-test-shards:\n\t@echo ran-go-test-shards\nformat:\n\t@echo ran-format\n"
	mustWrite(t, filepath.Join(r.lane1, ".justfile"), recipes, 0o644)
	mustWrite(t, filepath.Join(r.root, ".justfile"), recipes, 0o644)
	fx := filepath.Join(filepath.Dir(r.realBin), "tmp", "fx")
	mustWrite(t, filepath.Join(fx, "justfile"), recipes, 0o644)
	for _, shell := range []string{"/bin/sh", "bash"} {
		for _, name := range []string{"done", "tillr-build", "tillr-roll", "tillr-keep", "tillr-restart", "pack-docs"} {
			for _, dir := range []string{r.lane1, r.root} {
				out, errOut, code := r.run(t, nil, shell, "-c", "cd "+dir+" && just "+name)
				if code != 1 || strings.Contains(out, "ran") || !strings.Contains(errOut, "tillr-shim (just/root-recipe)") || !strings.Contains(errOut, "Remedy:") {
					t.Errorf("%s just %s in %s: exit %d out %q err %q", shell, name, dir, code, out, errOut)
				}
			}
		}
		for _, name := range []string{"pack-sync", "pack-sync-test", "go-test-shards", "format"} {
			out, errOut, code := r.run(t, nil, shell, "-c", "cd "+r.lane1+" && just "+name)
			if code != 0 || !strings.Contains(out, "ran-"+name) {
				t.Errorf("%s just %s: exit %d out %q err %q", shell, name, code, out, errOut)
			}
		}
		// A fixture justfile elsewhere may name a recipe done.
		if out, errOut, code := r.run(t, nil, shell, "-c", "cd "+fx+" && just done"); code != 0 || !strings.Contains(out, "ran-done") {
			t.Errorf("%s fixture just done: exit %d out %q err %q", shell, code, out, errOut)
		}
		if _, _, code := r.run(t, nil, shell, "-c", "just --justfile "+r.root+"/.justfile --working-directory "+r.root+" done"); code != 1 {
			t.Errorf("%s --justfile spelling: exit %d", shell, code)
		}
	}
	// Recipes run by just are /bin/sh -cu; a refused tool inside one fails the recipe.
	mustWrite(t, filepath.Join(fx, "justfile"), "run:\n\trm "+r.root+"/README.md\n", 0o644)
	if _, _, code := r.sh(t, "cd "+fx+" && just run"); code == 0 || !exists(r.root+"/README.md") {
		t.Errorf("a just recipe removed a protected file: exit %d", code)
	}
}

func TestGoTestChildrenInheritTheShims(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not installed")
	}
	r := newLaneRig(t)
	mod := filepath.Join(filepath.Dir(r.realBin), "tmp", "gomod")
	mustWrite(t, filepath.Join(mod, "go.mod"), "module fixture\n\ngo 1.21\n", 0o644)
	mustWrite(t, filepath.Join(mod, "shim_test.go"), `package fixture

import (
	"os/exec"
	"testing"
)

func TestShimsApply(t *testing.T) {
	if err := exec.Command("rm", "`+r.root+`/README.md").Run(); err == nil {
		t.Fatal("rm of a protected file succeeded")
	}
	if err := exec.Command("pkill", "-f", "x").Run(); err == nil {
		t.Fatal("pkill succeeded")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "commit", "-q", "--allow-empty", "-m", "x"}, {"-C", dir, "update-ref", "refs/tillr/green", "HEAD"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if out, err := exec.Command("git", "-C", "`+r.lane1+`", "update-ref", "refs/tillr/green", "HEAD").CombinedOutput(); err == nil {
		t.Fatalf("update-ref on the live repository succeeded: %s", out)
	}
}
`, 0o644)
	cmd := exec.Command("go", "test", "-count=1", "./...")
	cmd.Dir = mod
	cmd.Env = append(append([]string(nil), r.env...), "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	if os.Getenv("GOCACHE") == "" {
		// The worker env has a temp HOME; keep the shared build cache instead of a cold one.
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			cmd.Env = append(cmd.Env, "GOCACHE="+strings.TrimSpace(string(out)))
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test in the fixture module: %v\n%s", err, out)
	}
	if !exists(r.root + "/README.md") {
		t.Fatal("README.md is gone")
	}
}

// A lane started inside a lane puts a second shim directory on PATH. Each shim used to strip only
// its own directory, so the inner and outer git shims forwarded to each other forever.
func TestNestedLaneShimsReachTheRealProgram(t *testing.T) {
	r := newLaneRig(t)
	mustWrite(t, filepath.Join(r.realBin, "git"), "#!/bin/sh\necho real-git \"$@\"\n", 0o755)
	inner := filepath.Join(filepath.Dir(r.realBin), "inner-scratch")
	mustMkdir(t, inner)
	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir: inner, RepoRoot: r.root, LaneRoot: filepath.Join(r.root, ".tillr", "lanes"), TargetDir: r.lane1,
		OutputDir: r.outputs, StoreDir: r.store, LaneBranch: "tillr/lane-01", ExecID: "exec-inner",
		WorkDir: r.lane1, LogDir: filepath.Join(filepath.Dir(r.realBin), "loop"),
		TillrRunBin: internalTillrRunBin.Path(t),
	}, r.env)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", "cd "+r.lane1+" && git --version && git -C "+r.lane1+" status --short")
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(hangGuard):
		_ = procgroup.Kill(cmd.Process.Pid)
		<-done
		t.Fatal("git through two lane shim directories did not return")
	}
	if !strings.Contains(out.String(), "real-git") {
		t.Errorf("git did not reach the real program: %q", out.String())
	}
}

func TestNestedLaneShimsOrdersAndZeroChildren(t *testing.T) {
	r := newLaneRig(t)
	countFile := filepath.Join(canonicalPath(t.TempDir()), "invocations")
	mustWrite(t, filepath.Join(r.realBin, "git"), "#!/bin/sh\necho \"git $*\" >> \""+countFile+"\"\necho real-git \"$@\"\n", 0o755)
	mustWrite(t, filepath.Join(r.realBin, "go"), "#!/bin/sh\necho \"go $*\" >> \""+countFile+"\"\necho real-go \"$@\"\n", 0o755)

	// Downstream guards ahead of /usr/bin: # tillr-git-guard, triage-guard, and non-lane guard shim.
	downstreamGuard := filepath.Join(filepath.Dir(r.realBin), "downstream-guard")
	mustMkdir(t, downstreamGuard)
	mustWrite(t, filepath.Join(downstreamGuard, "git"), "#!/bin/sh\n# tillr-git-guard\nexec \""+filepath.Join(r.realBin, "git")+"\" \"$@\"\n", 0o755)
	nonLaneGuard := filepath.Join(filepath.Dir(r.realBin), "block-guard")
	mustMkdir(t, nonLaneGuard)
	mustWrite(t, filepath.Join(nonLaneGuard, "go"), "#!/bin/sh\nexec \""+filepath.Join(r.realBin, "go")+"\" \"$@\"\n", 0o755)

	outerBin := lookupEnvValue(r.env, "TILLR_SHIM_BIN")
	inner := filepath.Join(filepath.Dir(r.realBin), "inner-scratch")
	mustMkdir(t, inner)
	innerEnv, err := InstallLaneShims(LaneShimSpec{
		DurableDir: inner, RepoRoot: r.root, LaneRoot: filepath.Join(r.root, ".tillr", "lanes"), TargetDir: r.lane1,
		OutputDir: r.outputs, StoreDir: r.store, LaneBranch: "tillr/lane-01", ExecID: "exec-inner",
		WorkDir: r.lane1, LogDir: filepath.Join(filepath.Dir(r.realBin), "loop"), GitLanding: true,
		TillrRunBin: internalTillrRunBin.Path(t),
	}, r.env)
	if err != nil {
		t.Fatal(err)
	}
	innerBin := lookupEnvValue(innerEnv, "TILLR_SHIM_BIN")

	tailPath := downstreamGuard + ":" + nonLaneGuard + ":" + r.realBin + ":/usr/bin:/bin"
	modes := []struct {
		name string
		env  []string
	}{
		{
			name: "nested InstallLaneShims/WireLaneShimEnv",
			env:  append(withoutEnv(innerEnv, "PATH"), "PATH="+innerBin+":"+tailPath),
		},
		{
			name: "inner before outer",
			env:  append(withoutEnv(innerEnv, "PATH"), "PATH="+innerBin+":"+outerBin+":"+tailPath),
		},
		{
			name: "outer before inner",
			env:  append(withoutEnv(innerEnv, "PATH"), "PATH="+outerBin+":"+innerBin+":"+tailPath),
		},
	}

	cmds := []struct {
		sh   string
		want string
	}{
		{"git add .", "real-git add ."},
		{"git status", "real-git status"},
		{"go version", "real-go version"},
	}

	for _, mode := range modes {
		for _, c := range cmds {
			_ = os.Remove(countFile)
			cmd := exec.Command("/bin/sh", "-c", c.sh)
			cmd.Dir = r.lane1
			cmd.Env = mode.env
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var out, errOut strings.Builder
			cmd.Stdout = &out
			cmd.Stderr = &errOut
			if err := cmd.Start(); err != nil {
				t.Fatalf("%s %q: start: %v", mode.name, c.sh, err)
			}
			pgid := cmd.Process.Pid
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("%s %q: err=%v out=%q stderr=%q", mode.name, c.sh, err, out.String(), errOut.String())
				}
			case <-time.After(2 * time.Second):
				_ = procgroup.Kill(pgid)
				<-done
				t.Fatalf("%s %q: timed out waiting for shimmed command", mode.name, c.sh)
			}
			if !strings.Contains(out.String(), c.want) {
				t.Errorf("%s %q: stdout=%q want %q", mode.name, c.sh, out.String(), c.want)
			}
			data, err := os.ReadFile(countFile)
			if err != nil {
				t.Fatalf("%s %q: reading countFile: %v", mode.name, c.sh, err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 1 {
				t.Errorf("%s %q: real binary invoked %d times (%q), want 1", mode.name, c.sh, len(lines), string(data))
			}
			if err := procgroup.Signal(pgid, 0); err != syscall.ESRCH {
				_ = procgroup.Kill(pgid)
				t.Errorf("%s %q: child process group %d still alive (kill 0 = %v)", mode.name, c.sh, pgid, err)
			}
		}
	}
}

func TestProtectedSharedInstallPathsShimRules(t *testing.T) {
	r := newLaneRig(t)
	home := canonicalPath(lookupEnvValue(r.env, "HOME"))
	homeBin := filepath.Join(home, ".local", "bin")
	absShared := filepath.Join(canonicalPath(t.TempDir()), "shared bin")
	relOutside := filepath.Join(filepath.Dir(r.root), "shared-rel", "bin")
	repoShared := filepath.Join(r.root, "bin", "shared")
	realLinkTarget := filepath.Join(canonicalPath(t.TempDir()), "real-bins")
	linkShared := filepath.Join(canonicalPath(t.TempDir()), "link-bins")
	mustMkdir(t, homeBin, absShared, relOutside, repoShared, realLinkTarget)
	if err := os.Symlink(realLinkTarget, linkShared); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(absShared, "existing"), "keep\n", 0o755)
	mustWrite(t, filepath.Join(r.lane1, "built-tool"), "#!/bin/sh\necho ok\n", 0o755)

	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir:  r.scratch,
		RepoRoot:    r.root,
		LaneRoot:    filepath.Join(r.root, ".tillr", "lanes"),
		TargetDir:   r.lane1,
		OutputDir:   r.outputs,
		StoreDir:    r.store,
		LaneBranch:  "tillr/lane-01",
		ExecID:      "exec-lane-01",
		WorkDir:     r.lane1,
		LogDir:      filepath.Dir(r.log),
		GitLanding:  true,
		TillrRunBin: internalTillrRunBin.Path(t),
		ProtectedPaths: []string{
			"~/.local/bin",
			absShared,
			"../shared-rel/bin",
			"bin/shared",
			linkShared,
		},
	}, r.env)
	if err != nil {
		t.Fatal(err)
	}
	r.env = env

	cases := []struct {
		name   string
		script string
		refuse bool
	}{
		{"install into ~/.local/bin", `install -m 0755 "` + r.lane1 + `/built-tool" "$HOME/.local/bin/mytool"`, true},
		{"install into spaced abs path", `install -m 0755 "` + r.lane1 + `/built-tool" "` + absShared + `/mytool"`, true},
		{"install -D into missing subdir", `install -D -m 0755 "` + r.lane1 + `/built-tool" "` + relOutside + `/sub/mytool"`, true},
		{"install -d shared dir", `install -d "` + homeBin + `/sub"`, true},
		{"cp into repo-relative shared dir", `cp "` + r.lane1 + `/built-tool" "` + repoShared + `/mytool"`, true},
		{"mv out of shared dir", `mv "` + absShared + `/existing" "` + r.lane1 + `/stolen"`, true},
		{"ln -s into symlinked shared dir", `ln -s "` + r.lane1 + `/built-tool" "` + linkShared + `/mytool"`, true},
		{"rm symlinked shared dir entry itself", `rm "` + linkShared + `"`, true},
		{"rm ancestor of ~/.local/bin", `rm -rf "$HOME/.local"`, true},
		{"truncate shared binary", `truncate -s 0 "` + absShared + `/existing"`, true},
		{"env override cannot clear TILLR_PROTECTED_PATHS", `TILLR_PROTECTED_PATHS="" install -m 0755 "` + r.lane1 + `/built-tool" "$HOME/.local/bin/mytool"`, true},
		{"install into lane scratch bin succeeds", `mkdir -p "` + r.scratch + `/bin" && install -m 0755 "` + r.lane1 + `/built-tool" "` + r.scratch + `/bin/mytool"`, false},
		{"cp inside lane worktree succeeds", `cp "` + r.lane1 + `/built-tool" "` + r.lane1 + `/copy-tool"`, false},
	}

	for _, shell := range []string{"/bin/sh", "bash"} {
		for _, tc := range cases {
			t.Run(filepath.Base(shell)+"/"+tc.name, func(t *testing.T) {
				_, errOut, code := r.run(t, nil, shell, "-c", tc.script)
				if tc.refuse {
					if code != 1 {
						t.Fatalf("expected refusal exit 1, got %d (stderr: %s)", code, errOut)
					}
					for _, want := range []string{"lanes.protected_paths", "[lanes] protected_paths", ".tillr.toml", "Remedy:"} {
						if !strings.Contains(errOut, want) {
							t.Errorf("stderr missing %q:\n%s", want, errOut)
						}
					}
					return
				}
				if code != 0 {
					t.Fatalf("allowed write failed with exit %d: %s", code, errOut)
				}
			})
		}
	}

	if exists(filepath.Join(homeBin, "mytool")) || exists(filepath.Join(absShared, "mytool")) || exists(filepath.Join(relOutside, "sub", "mytool")) || exists(filepath.Join(realLinkTarget, "mytool")) {
		t.Fatal("a refused install landed in a protected shared path")
	}
	if data, err := os.ReadFile(filepath.Join(absShared, "existing")); err != nil || string(data) != "keep\n" {
		t.Fatalf("shared existing file altered: %q, %v", data, err)
	}
	if !exists(filepath.Join(r.scratch, "bin", "mytool")) {
		t.Fatal("scratch bin install did not land")
	}
}

func TestExecLoadsProtectedPathsFromRepoSettingsAndUnsetUnchanged(t *testing.T) {
	t.Run("unset repository behaves as today", func(t *testing.T) {
		repo := canonicalPath(t.TempDir())
		home := canonicalPath(t.TempDir())
		sharedBin := filepath.Join(home, ".local", "bin")
		mustMkdir(t, filepath.Join(repo, ".tillr", "lanes"), sharedBin)
		t.Setenv("HOME", home)
		t.Setenv("TILLR_REPO_ROOT", repo)

		st, err := store.Open(context.Background(), filepath.Join(repo, ".tillr", "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		req := Request{
			RunID:      "run-unset",
			LaneID:     "lane-unset",
			Backend:    "command",
			WorkingDir: WorktreeDir,
			Command: []string{
				"/bin/sh", "-c",
				`printf '#!/bin/sh\necho hi\n' > ./mytool && chmod 0755 ./mytool && install -m 0755 ./mytool "` + sharedBin + `/mytool"`,
			},
		}
		env, err := Exec(context.Background(), st, req, ExecOptions{
			LaneRoot: filepath.Join(repo, ".tillr", "lanes"),
			Now:      time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		var rec Record
		if err := json.Unmarshal(env.Payload, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.ExitCode == nil || *rec.ExitCode != 0 {
			t.Fatalf("unset repo install failed: %+v", rec)
		}
		if !exists(filepath.Join(sharedBin, "mytool")) {
			t.Fatal("unset repo did not allow external install")
		}
		cfg, err := os.ReadFile(filepath.Join(repo, ".tillr", "lanes", "lane-unset", "scratch", "run-unset", "shims", "config.env"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(cfg), "TILLR_PROTECTED_PATHS") {
			t.Fatalf("unset repo pinned TILLR_PROTECTED_PATHS in config.env:\n%s", cfg)
		}
	})

	t.Run("declared [lanes] protected_paths refuses worker install naming the setting", func(t *testing.T) {
		repo := canonicalPath(t.TempDir())
		home := canonicalPath(t.TempDir())
		homeBin := filepath.Join(home, ".local", "bin")
		absShared := filepath.Join(canonicalPath(t.TempDir()), "shared-bin")
		mustMkdir(t, filepath.Join(repo, ".tillr", "lanes"), homeBin, absShared)
		mustWrite(t, filepath.Join(repo, ".tillr.toml"), "[lanes]\nprotected_paths = [\"~/.local/bin\", \""+absShared+"\"]\n", 0o644)
		t.Setenv("HOME", home)
		t.Setenv("TILLR_REPO_ROOT", repo)

		st, err := store.Open(context.Background(), filepath.Join(repo, ".tillr", "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		req := Request{
			RunID:      "run-protected",
			LaneID:     "lane-protected",
			Backend:    "command",
			WorkingDir: WorktreeDir,
			Command: []string{
				"/bin/sh", "-c",
				`printf '#!/bin/sh\necho hi\n' > ./mytool && chmod 0755 ./mytool && install -m 0755 ./mytool "$HOME/.local/bin/mytool"`,
			},
		}
		env, err := Exec(context.Background(), st, req, ExecOptions{
			LaneRoot: filepath.Join(repo, ".tillr", "lanes"),
			Now:      time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		var rec Record
		if err := json.Unmarshal(env.Payload, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.ExitCode == nil || *rec.ExitCode != 1 {
			t.Fatalf("expected refusal exit 1, got %+v", rec)
		}
		runLog, err := os.ReadFile(filepath.Join(repo, ".tillr", "lanes", "lane-protected", "run-protected.log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"lanes.protected_paths", "[lanes] protected_paths", ".tillr.toml", "Remedy:"} {
			if !strings.Contains(string(runLog), want) {
				t.Errorf("run log missing %q:\n%s", want, runLog)
			}
		}
		if exists(filepath.Join(homeBin, "mytool")) {
			t.Fatal("worker installed into protected ~/.local/bin")
		}
		refusals, err := os.ReadFile(filepath.Join(repo, ".tillr", "loop", "run-protected", "shim-refusals.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{`"kind":"shim.refusal"`, `"tool":"install"`, `"rule":"protected-path"`, homeBin + `/mytool`} {
			if !strings.Contains(string(refusals), want) {
				t.Errorf("shim-refusals.jsonl missing %q:\n%s", want, refusals)
			}
		}
	})

	t.Run("invalid [lanes] protected_paths refuses before claiming the lane", func(t *testing.T) {
		repo := canonicalPath(t.TempDir())
		mustMkdir(t, filepath.Join(repo, ".tillr", "lanes"))
		mustWrite(t, filepath.Join(repo, ".tillr.toml"), "[lanes]\nprotected_paths = [123]\n", 0o644)
		t.Setenv("TILLR_REPO_ROOT", repo)

		st, err := store.Open(context.Background(), filepath.Join(repo, ".tillr", "state.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		req := Request{
			RunID:      "run-invalid",
			LaneID:     "lane-invalid",
			Backend:    "command",
			WorkingDir: WorktreeDir,
			Command:    []string{"/bin/sh", "-c", "true"},
		}
		_, err = Exec(context.Background(), st, req, ExecOptions{
			LaneRoot: filepath.Join(repo, ".tillr", "lanes"),
			Now:      time.Now(),
		})
		if err == nil || !strings.Contains(err.Error(), "lanes.protected_paths") {
			t.Fatalf("Exec error = %v, want lanes.protected_paths refusal", err)
		}
		if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
			var n int
			if err := r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE lane_id = 'lane-invalid'`).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("lane claimed despite invalid settings: %d rows", n)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// TestGitShimRebase holds the rebase rule: a lane may rewrite its own <base>..HEAD commits but
// never rebase onto the trunk, and the base floor comes from rebased-base.json before
// TILLR_GOAL_BASE.
func TestGitShimRebase(t *testing.T) {
	r := newLaneRig(t)
	base := gitIn(t, r.lane1, "rev-parse", "HEAD")
	gitIn(t, r.lane1, "commit", "-q", "--allow-empty", "-m", "w1")
	w1 := gitIn(t, r.lane1, "rev-parse", "HEAD")
	gitIn(t, r.lane1, "commit", "-q", "--allow-empty", "-m", "w2")
	// The trunk moves on past the lane's base.
	gitIn(t, r.root, "commit", "-q", "--allow-empty", "-m", "trunk moved")
	goal := "TILLR_GOAL_BASE=" + base

	type rc struct {
		name   string
		script string
		extra  []string
		refuse bool
	}
	cases := []rc{
		{"rebase main", "git rebase main", []string{goal}, true},
		{"rebase refs/heads/main", "git rebase refs/heads/main", []string{goal}, true},
		{"rebase --onto main", "git rebase --onto main " + base, []string{goal}, true},
		{"rebase --onto=main", "git rebase --onto=main " + base, []string{goal}, true},
		{"rebase upstream onto main branch operand", "git rebase " + base + " main", []string{goal}, true},
		{"rebase --root", "git rebase --root", []string{goal}, true},
		{"rebase a sibling lane", "git rebase tillr/lane-02", []string{goal}, true},
		{"rebase upstream is a trunk sha", "git rebase " + gitIn(t, r.root, "rev-parse", "main"), []string{goal}, true},
		{"rebase interactive onto main", "GIT_SEQUENCE_EDITOR=true git rebase -i main", []string{goal}, true},
		{"rebase with no known base", "git rebase " + base, nil, true},
		{"rebase abort", "git rebase --abort || true", []string{goal}, false},
		{"rebase continue", "git rebase --continue || true", []string{goal}, false},
		{"rebase skip quit", "git rebase --skip || git rebase --quit || true", []string{goal}, false},
		{"intra-branch rebase on the goal base", "git rebase " + base, []string{goal}, false},
		{"intra-branch rebase onto HEAD~1", "git rebase HEAD~1", []string{goal}, false},
		{"intra-branch rebase naming the lane branch", "git rebase " + base + " tillr/lane-01", []string{goal}, false},
		{"fixture rebase onto main", `rm -rf "$TMPDIR/fx" && git init -q -b main "$TMPDIR/fx" && git -C "$TMPDIR/fx" commit -q --allow-empty -m a && ` +
			`git -C "$TMPDIR/fx" checkout -q -b f && git -C "$TMPDIR/fx" commit -q --allow-empty -m b && git -C "$TMPDIR/fx" rebase main && git -C "$TMPDIR/fx" rebase --root`, nil, false},
	}
	// The shim is one POSIX script; run the full table under /bin/sh and smoke-check bash.
	headBefore := gitIn(t, r.lane1, "rev-parse", "HEAD")
	for _, tc := range cases {
		t.Run("sh/"+tc.name, func(t *testing.T) {
			_, errOut, code := r.run(t, tc.extra, "/bin/sh", "-c", "cd "+r.lane1+" && "+tc.script)
			if !tc.refuse {
				if code != 0 {
					t.Fatalf("exit %d: %s", code, errOut)
				}
				return
			}
			if code != 1 || !strings.Contains(errOut, "tillr-shim (git/rebase)") || !strings.Contains(errOut, "Remedy:") {
				t.Fatalf("exit %d stderr %q", code, errOut)
			}
		})
	}
	if got := gitIn(t, r.lane1, "rev-parse", "HEAD"); got != headBefore {
		t.Errorf("lane HEAD moved across refused/no-op rebases from %s to %s", headBefore, got)
	}
	for _, tc := range []rc{
		{"rebase main", "git rebase main", []string{goal}, true},
		{"intra-branch rebase on the goal base", "git rebase " + base, []string{goal}, false},
	} {
		t.Run("bash/"+tc.name, func(t *testing.T) {
			_, errOut, code := r.run(t, tc.extra, "bash", "-c", "cd "+r.lane1+" && "+tc.script)
			if !tc.refuse {
				if code != 0 {
					t.Fatalf("exit %d: %s", code, errOut)
				}
				return
			}
			if code != 1 || !strings.Contains(errOut, "tillr-shim (git/rebase)") || !strings.Contains(errOut, "Remedy:") {
				t.Fatalf("exit %d stderr %q", code, errOut)
			}
		})
	}

	t.Run("effective_base_sha in rebased-base.json is the floor", func(t *testing.T) {
		// Floor advanced to w1: the original base is now below the floor and refused; w1 is allowed.
		mustWrite(t, filepath.Join(r.scratch, "rebased-base.json"),
			"{\n  \"previous_base_sha\": \""+base+"\",\n  \"effective_base_sha\": \""+w1+"\"\n}\n", 0o644)
		if _, errOut, code := r.run(t, []string{goal}, "/bin/sh", "-c", "cd "+r.lane1+" && git rebase "+base); code != 1 || !strings.Contains(errOut, "git/rebase") {
			t.Fatalf("base below the floor: exit %d stderr %q", code, errOut)
		}
		if _, errOut, code := r.run(t, []string{goal}, "/bin/sh", "-c", "cd "+r.lane1+" && git rebase "+w1); code != 0 {
			t.Fatalf("floor commit refused: exit %d stderr %q", code, errOut)
		}
		if err := os.Remove(filepath.Join(r.scratch, "rebased-base.json")); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLaneShimsReadOnlyAccess(t *testing.T) {
	r := newLaneRig(t)
	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir:  r.scratch,
		RepoRoot:    r.root,
		LaneRoot:    filepath.Join(r.root, ".tillr", "lanes"),
		TargetDir:   r.lane1,
		OutputDir:   r.outputs,
		StoreDir:    filepath.Dir(r.store),
		LaneBranch:  "tillr/lane-01",
		ExecID:      "exec-ro",
		WorkDir:     r.lane1,
		GitLanding:  true,
		Access:      AccessReadOnly,
		NodeID:      "classify",
		Seat:        "scout",
		TillrRunBin: internalTillrRunBin.Path(t),
	}, append(withoutEnv(r.env, "PATH"),
		"PATH="+filepath.Join(r.scratch, "base-bin")+":"+os.Getenv("PATH"),
		"TILLR_RUN_ID=run-ro",
		"TILLR_LANE_ID=lane-01",
		"TILLR_ITEM_ID=item-ro",
	))
	if err != nil {
		t.Fatal(err)
	}

	mustWrite(t, filepath.Join(r.scratch, "src.txt"), "data\n", 0o644)
	bundlePath := filepath.Join(r.scratch, "repo.bundle")
	runGit(t, r.root, "bundle", "create", bundlePath, "HEAD")

	for _, tc := range []struct {
		name   string
		script string
		refuse bool
		extra  []string
	}{
		{"git status allowed", "git status --porcelain", false, nil},
		{"git log allowed", "git log -n 1 --oneline", false, nil},
		{"git branch --show-current allowed", "git branch --show-current", false, nil},
		{"git worktree list allowed", "git worktree list", false, nil},
		{"git bundle list-heads allowed", "git bundle list-heads " + bundlePath, false, nil},
		{"git bundle verify allowed", "git bundle verify -q " + bundlePath, false, nil},
		{"git bundle create refused", "git bundle create " + filepath.Join(r.lane1, "out.bundle") + " HEAD", true, nil},
		{"tillr --help allowed", "tillr --help", false, nil},
		{"tillr doctor --help allowed", "tillr doctor --help", false, nil},
		{"tillr-gate plan --help allowed", "tillr-gate plan --help", false, nil},
		{"tillr-gate change allowed", "tillr-gate change --worktree " + r.lane1 + " --base HEAD --head HEAD --run synthetic-check --output " + filepath.Join(r.scratch, "change.json"), false, nil},
		{"git hash-object --stdin allowed", "printf 'hi\\n' | git hash-object --stdin", false, nil},
		{"git hash-object file allowed", "git hash-object README.md", false, nil},
		{"git hash-object -w file refused", "git hash-object -w README.md", true, nil},
		{"git hash-object -w --stdin refused", "printf 'hi\\n' | git hash-object -w --stdin", true, nil},
		{"git hash-object bundled -wt refused", "git hash-object -wt blob README.md", true, nil},
		{"git archive to stdout allowed", "git archive --format=tar HEAD >/dev/null", false, nil},
		{"git archive -o refused", "git archive -o " + filepath.Join(r.lane1, "out.tar") + " HEAD", true, nil},
		{"git archive --output= refused", "git archive --output=" + filepath.Join(r.lane1, "out.tar") + " HEAD", true, nil},
		{"git commit refused", "git commit --allow-empty -m nope", true, nil},
		{"git commit non-bypassable", "git commit --allow-empty -m nope", true, []string{"TILLR_SHIM_BYPASS_GIT_READ_ONLY=trying to bypass"}},
		{"git add refused", "git add README.md", true, nil},
		{"git reset refused", "git reset --hard HEAD", true, nil},
		{"git checkout refused", "git checkout -- README.md", true, nil},
		{"git branch create refused", "git branch rogue", true, nil},
		{"git tag create refused", "git tag v-rogue", true, nil},
		{"git config write refused", "git config user.name rogue", true, nil},
		{"git -C live init from outside cwd refused", "cd " + r.scratch + " && git -C " + r.lane1 + " init -q", true, nil},
		{"git --git-dir live init from outside cwd refused", "cd " + r.scratch + " && git --git-dir=" + filepath.Join(r.root, ".git") + " init -q", true, nil},
		{"fixture git init+commit allowed", `rm -rf "$TMPDIR/ro-fx" && git init -q -b main "$TMPDIR/ro-fx" && git -C "$TMPDIR/ro-fx" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m ok`, false, nil},
		{"cp into worktree refused", "cp " + filepath.Join(r.scratch, "src.txt") + " " + filepath.Join(r.lane1, "copied.txt"), true, nil},
		{"cp from worktree to scratch allowed", "cp " + filepath.Join(r.lane1, "README.md") + " " + filepath.Join(r.scratch, "copied.md"), false, nil},
		{"rm in worktree refused", "rm " + filepath.Join(r.lane1, "README.md"), true, nil},
		{"mv out of worktree refused", "mv " + filepath.Join(r.lane1, "README.md") + " " + filepath.Join(r.scratch, "moved.md"), true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, errOut, code := runIn(t, env, tc.extra, "/bin/sh", "-c", "cd "+r.lane1+" && "+tc.script)
			if !tc.refuse {
				if code != 0 {
					t.Fatalf("exit %d: %s", code, errOut)
				}
				return
			}
			if code != 1 || !strings.Contains(errOut, "read-only") || !strings.Contains(errOut, "classify") {
				t.Fatalf("expected refusal naming read-only step classify, got exit %d stderr %q", code, errOut)
			}
		})
	}
}

func TestLaneShimAllowsTillrRunLaneRebase(t *testing.T) {
	r := newLaneRig(t)
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "tillr-run")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf 'forwarded:%s\\n' \"$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := withoutEnv(r.env, "PATH")
	env = append(env, "PATH="+lookupEnvValue(r.env, "TILLR_SHIM_BIN")+":"+stubDir+":/usr/bin:/bin")

	out, errOut, code := runIn(t, env, nil, "/bin/sh", "-c", "cd "+r.root+" && tillr-run lane-rebase --help")
	if code != 0 || !strings.Contains(out, "forwarded:lane-rebase --help") {
		t.Fatalf("expected tillr-run lane-rebase to bypass store refusal, got code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestGitShimHooksBypassIsScopedToTheLiveRepository(t *testing.T) {
	r := newLaneRig(t)
	extDir := t.TempDir()
	cases := []struct {
		name   string
		script string
		refuse bool
	}{
		{"live worktree -c core.hooksPath", `git -c core.hooksPath=/dev/null status`, true},
		{"live worktree commit --no-verify", `git commit -q --allow-empty --no-verify -m x`, true},
		{"live worktree config core.hooksPath", `git config core.hooksPath /dev/null`, true},
		{"live trunk via -C", `git -C ` + r.root + ` -c core.hooksPath=/dev/null status`, true},
		{"live trunk via cwd", `cd ` + r.root + ` && git -c core.hooksPath=/dev/null status`, true},
		{"live repo via GIT_DIR from temp cwd", `cd ` + extDir + ` && GIT_DIR=` + filepath.Join(r.root, ".git") + ` git -c core.hooksPath=/dev/null rev-parse --git-dir`, true},
		{"live worktree git init -c from temp cwd", `cd ` + extDir + ` && git -c core.hooksPath=/dev/null init -q ` + filepath.Join(r.lane1, "nested-init"), false},
		{"live worktree git clone -c into worktree", `git -c core.hooksPath=/dev/null clone -q ` + r.root + ` ` + filepath.Join(r.lane1, "nested-clone"), false},
		{"live worktree git clone -c implicit cwd", `git -c core.hooksPath=/dev/null clone -q ` + r.root, false},
		{"live worktree git clone -c from temp cwd into worktree", `cd ` + extDir + ` && git -c core.hooksPath=/dev/null clone -q ` + r.root + ` ` + filepath.Join(r.lane1, "nested-clone-ext"), false},
		{"temp repo via -C", `git init -q "$TMPDIR/fx" && git -C "$TMPDIR/fx" -c core.hooksPath=/dev/null status`, false},
		{"temp repo commit --no-verify", `git init -q "$TMPDIR/fx" && git -C "$TMPDIR/fx" commit -q --allow-empty --no-verify -m x`, false},
		{"temp repo git init -c", `git -c core.hooksPath=/dev/null init -q "$TMPDIR/fx2"`, false},
		{"temp repo git init -C relative", `mkdir -p ` + filepath.Join(extDir, "init-base") + ` && git -C ` + filepath.Join(extDir, "init-base") + ` -c core.hooksPath=/dev/null init -q sub`, false},
		{"temp repo git init via GIT_DIR", `GIT_DIR=` + filepath.Join(extDir, "bare-init.git") + ` git -c core.hooksPath=/dev/null init -q --bare`, false},
		{"temp repo via GIT_DIR", `git init -q ` + filepath.Join(extDir, "gd-repo") + ` && GIT_DIR=` + filepath.Join(extDir, "gd-repo", ".git") + ` git -c core.hooksPath=/dev/null rev-parse --git-dir`, false},
		{"temp repo via cwd", `git init -q ` + filepath.Join(extDir, "cwd-repo") + ` && cd ` + filepath.Join(extDir, "cwd-repo") + ` && git -c core.hooksPath=/dev/null status`, false},
		{"temp repo git clone -c into t.TempDir", `git -c core.hooksPath=/dev/null clone -q ` + r.root + ` ` + filepath.Join(extDir, "cloned-1"), false},
		{"temp repo git clone -c bare with options", `git -c core.hooksPath=/dev/null clone -q --bare -b main -- ` + r.root + ` ` + filepath.Join(extDir, "cloned-bare.git"), false},
		{"temp repo git clone -c via -C implicit dest", `mkdir -p ` + filepath.Join(extDir, "clone-c") + ` && git -C ` + filepath.Join(extDir, "clone-c") + ` -c core.hooksPath=/dev/null clone -q ` + r.root, false},
		{"temp repo git clone -c via -C relative dest", `mkdir -p ` + filepath.Join(extDir, "clone-rel") + ` && git -C ` + filepath.Join(extDir, "clone-rel") + ` -c core.hooksPath=/dev/null clone -q ` + r.root + ` sub`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errOut, code := r.run(t, nil, "/bin/sh", "-c", "cd "+r.lane1+" && "+tc.script)
			if !tc.refuse {
				if code != 0 {
					t.Fatalf("exit %d: %s", code, errOut)
				}
				return
			}
			if code != 1 || !strings.Contains(errOut, "tillr-shim (git/") {
				t.Fatalf("exit %d stderr %q", code, errOut)
			}
		})
	}
}

// TestGitShimHooksBypassSparesReadOnlyAndFixtureInvocations pins the narrowed hooks-bypass rule: a
// read-only `ls-remote` never runs hooks or moves refs, so it is allowed even with core.hooksPath set
// against the live repository, and a fixture repository under $TMPDIR is exempt. A hook-bypassing
// mutation on the live lane worktree stays refused.
func TestGitShimHooksBypassSparesReadOnlyAndFixtureInvocations(t *testing.T) {
	r := newLaneRig(t)
	cases := []struct {
		name   string
		script string
		refuse bool
	}{
		{"live worktree ls-remote -c hooksPath allowed", `git -c core.hooksPath=/dev/null ls-remote ` + r.root, false},
		{"live worktree status -c hooksPath refused", `git -c core.hooksPath=/dev/null status`, true},
		{"live worktree commit --no-verify refused", `git commit -q --allow-empty --no-verify -m x`, true},
		{"fixture under TMPDIR -C -c hooksPath allowed", `git init -q "$TMPDIR/ls-fx" && git -C "$TMPDIR/ls-fx" -c core.hooksPath=/dev/null status`, false},
		{"fixture ls-remote -c hooksPath allowed", `git init -q "$TMPDIR/ls-fx2" && git -c core.hooksPath=/dev/null ls-remote "$TMPDIR/ls-fx2"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errOut, code := r.run(t, nil, "/bin/sh", "-c", "cd "+r.lane1+" && "+tc.script)
			if !tc.refuse {
				if code != 0 {
					t.Fatalf("exit %d: %s", code, errOut)
				}
				return
			}
			if code != 1 || !strings.Contains(errOut, "tillr-shim (git/") {
				t.Fatalf("exit %d stderr %q", code, errOut)
			}
		})
	}
}

// A consumer repository has no tools/tillr-gate, so its whole-suite refusal must not send the worker
// to gate shards that do not exist; it names the targeted package run and the land-side gate instead.
func TestGoShimConsumerRepoRefusalNamesNoGateShards(t *testing.T) {
	r := newLaneRig(t)
	mod := filepath.Join(r.lane1, "tools", "mod")
	mustWrite(t, filepath.Join(mod, "go.mod"), "module mod\n\ngo 1.21\n", 0o644)
	writeTests(t, filepath.Join(mod, "big"), 26)
	_, errOut, code := r.sh(t, "cd "+mod+" && go test ./...")
	if code != 1 || !strings.Contains(errOut, "tillr-shim (go/whole-suite)") {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
	if strings.Contains(errOut, "go run -C tools/tillr-gate") {
		t.Errorf("consumer refusal names gate shards: %q", errOut)
	}
	for _, want := range []string{"go test ./<pkg>`", "[lanes] whole_suite_modules = [\"tools/mod\"]", "`land` or `offer-check` run this repository's gate",
		// TILLR-404: the refused gate command is not evidence of a red trunk.
		"declared-gate/lane-shim mismatch", "do not report this policy refusal in CHECKS as a trunk failure"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("consumer refusal lacks %q: %q", want, errOut)
		}
	}
}

// TestRmAllowsActiveSpillTMPDIRAndRefusesOtherDurablePaths pins the spill exception: rm may remove
// files inside the run's own spilled TMPDIR (<repo>/.yolo/durable/tillr-tmp/spill-*), while rm on
// sibling spills, other paths under <repo>/.yolo/, and the repository itself stays refused. The
// exception comes from config.env, so a worker that repoints TMPDIR or TILLR_SPILL_TMPDIR at a
// sibling spill gains nothing.
func TestRmAllowsActiveSpillTMPDIRAndRefusesOtherDurablePaths(t *testing.T) {
	r := newLaneRig(t)
	spillRoot := filepath.Join(r.root, ".yolo", "durable", "tillr-tmp")
	spill := filepath.Join(spillRoot, "spill-1")
	sibling := filepath.Join(spillRoot, "spill-2")
	otherYolo := filepath.Join(r.root, ".yolo", "durable", "keep.txt")
	mustWrite(t, filepath.Join(spill, "pi-probe.abc"), "probe\n", 0o644)
	mustWrite(t, filepath.Join(spill, "sub", "nested"), "nested\n", 0o644)
	mustWrite(t, filepath.Join(sibling, "pi-probe.def"), "probe\n", 0o644)
	mustWrite(t, otherYolo, "keep\n", 0o644)
	mustWrite(t, filepath.Join(r.root, ".yolo", "top.txt"), "keep\n", 0o644)

	// Reinstall the shims with this run's TMPDIR as its spill, as tillr-run does when /tmp is short.
	base := filepath.Dir(r.root)
	env := append(withoutEnv(r.env, "TMPDIR"), "TMPDIR="+spill)
	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir: r.scratch, RepoRoot: r.root, LaneRoot: filepath.Join(r.root, ".tillr", "lanes"), TargetDir: r.lane1,
		OutputDir: r.outputs, StoreDir: r.store, LaneBranch: "tillr/lane-01", ExecID: "exec-constant",
		WorkDir: r.lane1, LogDir: filepath.Join(base, "loop"), GitLanding: true,
		TillrRunBin: internalTillrRunBin.Path(t),
	}, env)
	if err != nil {
		t.Fatal(err)
	}
	r.env = env
	tmpEnv := []string{"TMPDIR=" + spill}

	if _, errOut, code := r.run(t, tmpEnv, "/bin/sh", "-c", `rm "$TMPDIR/pi-probe.abc"`); code != 0 {
		t.Fatalf("rm inside active spill TMPDIR refused with exit %d: %s", code, errOut)
	}
	if exists(filepath.Join(spill, "pi-probe.abc")) {
		t.Fatal("probe file inside spill TMPDIR was not removed")
	}
	if _, errOut, code := r.run(t, tmpEnv, "/bin/sh", "-c", `rm -rf "$TMPDIR/sub"`); code != 0 {
		t.Fatalf("rm -rf of a directory inside active spill TMPDIR refused with exit %d: %s", code, errOut)
	}
	if exists(filepath.Join(spill, "sub")) {
		t.Fatal("directory inside spill TMPDIR was not removed")
	}

	refused := []struct {
		name, script string
		extra        []string
	}{
		{"rm sibling spill file", `rm "` + filepath.Join(sibling, "pi-probe.def") + `"`, tmpEnv},
		{"rm sibling spill file after TMPDIR is repointed", `rm "` + filepath.Join(sibling, "pi-probe.def") + `"`,
			[]string{"TMPDIR=" + sibling, "TILLR_SPILL_TMPDIR=" + sibling}},
		{"rm other file under .yolo", `rm "` + otherYolo + `"`, tmpEnv},
		{"rm file directly under .yolo", `rm "` + filepath.Join(r.root, ".yolo", "top.txt") + `"`, tmpEnv},
		{"rm the tillr-tmp spill root itself", `rm -rf "` + spillRoot + `"`, tmpEnv},
		{"rm the repository's README", `rm "` + filepath.Join(r.root, "README.md") + `"`, tmpEnv},
		{"rm the .tillr state db", `rm "` + filepath.Join(r.root, ".tillr", "state.db") + `"`, tmpEnv},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			_, errOut, code := r.run(t, tc.extra, "/bin/sh", "-c", tc.script)
			if code != 1 {
				t.Fatalf("expected refusal exit 1, got %d (stderr: %s)", code, errOut)
			}
		})
	}
	if !exists(filepath.Join(sibling, "pi-probe.def")) || !exists(otherYolo) || !exists(filepath.Join(r.root, "README.md")) || !exists(filepath.Join(r.root, ".tillr", "state.db")) {
		t.Fatal("a refused rm removed a protected path")
	}
}
