package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
)

const testShimTool = `#!/bin/sh
. "$(cd "$(dirname "$0")/.." && pwd -P)/lib/shim-lib.sh"
case "$1" in
    --guarded) shift; shim_guard probe rule-one "probe refused" "run the real thing" "/some/target" "$@" ;;
    --plain) shift; shim_refuse probe plain-rule "never bypassable" "do something else" "" "$@" ;;
esac
shim_forward probe "$@"
`

// stagedShims stages a shim tree with one probe shim and answers the env a worker sees.
func stagedShims(t *testing.T) (shimDir, logPath string, env []string) {
	t.Helper()
	root := t.TempDir()
	durable := filepath.Join(root, "scratch")
	logDir := filepath.Join(root, "loop")
	real := filepath.Join(root, "realbin")
	for _, d := range []string{durable, real} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(real, "probe"), []byte("#!/bin/sh\necho real-probe \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := []string{"PATH=" + real + ":/usr/bin:/bin", "HOME=" + root, "TILLR_RUN_ID=run-x", "TILLR_LANE_ID=lane-x", "TILLR_ITEM_ID=item-x"}
	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir: durable, RepoRoot: root, LaneRoot: root, TargetDir: root,
		ExecID: "exec-constant", LogDir: logDir,
	}, base)
	if err != nil {
		t.Fatal(err)
	}
	shimDir = filepath.Join(canonicalPath(durable), "shims")
	bin := filepath.Join(shimDir, "bin")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "probe"), []byte(testShimTool), 0o755); err != nil {
		t.Fatal(err)
	}
	return shimDir, filepath.Join(canonicalPath(logDir), "shim-refusals.jsonl"), env
}

func runIn(t *testing.T, env []string, extra []string, name string, args ...string) (string, string, int) {
	t.Helper()
	if name == "probe" {
		// Resolve through the worker's PATH, not the test's.
		args = append([]string{"-c", `probe "$@"`, "sh"}, args...)
		name = "/bin/sh"
	}
	cmd := exec.Command(name, args...)
	cmd.Env = append(append([]string(nil), env...), extra...)
	// Its own process group, so a signal aimed at group 0 cannot reach the test process.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func TestInstallLaneShimsStagesReadOnlyTree(t *testing.T) {
	shimDir, _, env := stagedShims(t)
	// stagedShims opened bin for the probe; the staging itself must have left it 0555.
	cfg := filepath.Join(shimDir, "config.env")
	info, err := os.Stat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o444 {
		t.Errorf("config.env mode = %v, want 0444", info.Mode().Perm())
	}
	data, _ := os.ReadFile(cfg)
	for _, want := range []string{"export TILLR_LANE_EXEC_ID='exec-constant'", "export TILLR_SHIM_BIN='" + filepath.Join(shimDir, "bin") + "'"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("config.env lacks %q:\n%s", want, data)
		}
	}
	if _, err := os.Stat(filepath.Join(shimDir, "lane-bash-env.sh")); err != nil {
		t.Error(err)
	}
	if got := lookupEnvValue(env, "TILLR_LANE_EXEC_ID"); got != "exec-constant" {
		t.Errorf("TILLR_LANE_EXEC_ID = %q", got)
	}
}

func TestInstallLaneShimsExportsCanonicalRepositoryAndLanePins(t *testing.T) {
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	if err := os.MkdirAll(gitDir, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	laneRoot := filepath.Join(root, "lane")
	if err := os.MkdirAll(laneRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	durable := filepath.Join(root, "scratch")
	base := []string{
		"PATH=/usr/bin:/bin",
		"TILLR_REPO_COMMON_DIR=/stale/common",
		"TILLR_LANE_ROOT=/stale/lane",
	}
	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir: durable,
		RepoRoot:   root,
		LaneRoot:   laneRoot,
		WorkDir:    root,
		ExecID:     "e",
	}, base)
	if err != nil {
		t.Fatal(err)
	}
	out, stderr, code := runIn(t, env, nil, "bash", "-c", `printf '%s|%s' "$TILLR_REPO_COMMON_DIR" "$TILLR_LANE_ROOT"`)
	if code != 0 {
		t.Fatalf("bash exit %d: %s", code, stderr)
	}
	want := canonicalPath(gitDir) + "|" + canonicalPath(laneRoot)
	if out != want {
		t.Fatalf("native child pins = %q, want %q", out, want)
	}
}

func TestInstallLaneShimsBinMode(t *testing.T) {
	root := t.TempDir()
	if _, err := InstallLaneShims(LaneShimSpec{DurableDir: root, ExecID: "e"}, []string{"PATH=/usr/bin"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "shims", "bin"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o555 {
		t.Errorf("bin mode = %v, want 0555", info.Mode().Perm())
	}
	// Staging twice (a resume) must work over the read-only tree.
	if _, err := InstallLaneShims(LaneShimSpec{DurableDir: root, ExecID: "e"}, []string{"PATH=/usr/bin"}); err != nil {
		t.Fatalf("restaging: %v", err)
	}
}

func TestWireLaneShimEnvPathOrder(t *testing.T) {
	root := t.TempDir()
	durable := canonicalPath(root)
	env, err := InstallLaneShims(LaneShimSpec{DurableDir: durable, ExecID: "e"}, []string{"PATH=/usr/bin"})
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(durable, "shims", "bin")
	guard := filepath.Join(durable, "git-guard")
	triage := filepath.Join(durable, triageBinDirName)

	// Guards prepend themselves after staging (native tool calls); wiring restores the order.
	env = withoutEnv(env, "PATH")
	env = append(env, "PATH="+guard+":"+bin+":/usr/bin")
	got := lookupEnvValue(WireLaneShimEnv(durable, env), "PATH")
	if want := bin + ":" + guard + ":/usr/bin"; got != want {
		t.Errorf("PATH = %q, want %q", got, want)
	}
	env = withoutEnv(env, "PATH")
	env = append(env, "PATH="+triage+":"+guard+":/usr/bin")
	got = lookupEnvValue(WireLaneShimEnv(durable, env), "PATH")
	if want := triage + ":" + bin + ":" + guard + ":/usr/bin"; got != want {
		t.Errorf("PATH = %q, want %q", got, want)
	}
}

func TestShimRefusalFormatLogAndExit(t *testing.T) {
	_, logPath, env := stagedShims(t)
	_, errOut, code := runIn(t, env, nil, "probe", "--plain", "a b", `q"uote`)
	if code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	lines := strings.Split(strings.TrimSpace(errOut), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "tillr-shim (probe/plain-rule): refused in lane worker (lane-x, run-x): never bypassable") ||
		lines[1] != "  Remedy: do something else" {
		t.Errorf("stderr = %q", errOut)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind":"shim.refusal"`, `"tool":"probe"`, `"rule":"plain-rule"`, `"argv":["a b","q\"uote"]`, `"run_id":"run-x"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("log lacks %s: %s", want, data)
		}
	}
}

func TestShimRefusalFailsOpenOnLogIO(t *testing.T) {
	_, logPath, env := stagedShims(t)
	if err := os.RemoveAll(filepath.Dir(logPath)); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := runIn(t, env, nil, "probe", "--plain")
	if code != 1 || !strings.Contains(errOut, "Remedy:") {
		t.Fatalf("exit = %d stderr = %q; want 1 with a remedy", code, errOut)
	}
}

func TestShimBypassRequiresPriorRefusalAndReason(t *testing.T) {
	_, logPath, env := stagedShims(t)
	const bypass = "TILLR_SHIM_BYPASS_PROBE_RULE_ONE="
	reason := bypass + "reproducing a lock diagnostic"

	// Pre-exported before any denial: still refused, and no bypass is recorded.
	_, _, code := runIn(t, env, []string{reason}, "probe", "--guarded", "x")
	if code != 1 {
		t.Fatalf("pre-denial bypass exit = %d, want 1", code)
	}
	data, _ := os.ReadFile(logPath)
	if strings.Contains(string(data), "shim.bypass") || !strings.Contains(string(data), "shim.refusal") {
		t.Fatalf("log after first call: %s", data)
	}

	// Now a refusal for this (tool, rule) exists, so the reason is honored and forwarded.
	out, _, code := runIn(t, env, []string{reason}, "probe", "--guarded", "x")
	if code != 0 || strings.TrimSpace(out) != "real-probe x" {
		t.Fatalf("honored bypass: exit %d stdout %q", code, out)
	}
	data, _ = os.ReadFile(logPath)
	if !strings.Contains(string(data), `"kind":"shim.bypass"`) || !strings.Contains(string(data), `"reason":"reproducing a lock diagnostic"`) {
		t.Errorf("no bypass record: %s", data)
	}

	// A bypass for another rule is not honored by this refusal.
	_, _, code = runIn(t, env, []string{"TILLR_SHIM_BYPASS_PROBE_PLAIN_RULE=because I said so"}, "probe", "--plain")
	if code != 1 {
		t.Errorf("exit = %d", code)
	}
	before, _ := os.ReadFile(logPath)
	for _, bad := range []string{"", "   ", "1", "true", "YES", "yes"} {
		_, errOut, code := runIn(t, env, []string{bypass + bad}, "probe", "--guarded", "x")
		if code != 1 || !strings.Contains(errOut, "bypass rejected") {
			t.Errorf("reason %q: exit %d stderr %q", bad, code, errOut)
		}
	}
	after, _ := os.ReadFile(logPath)
	if strings.Count(string(after), "shim.bypass") != strings.Count(string(before), "shim.bypass") {
		t.Errorf("a rejected reason was recorded as a bypass")
	}
}

func TestShimBypassFailsClosedWhenAuditCannotBeWritten(t *testing.T) {
	_, logPath, env := stagedShims(t)
	if _, _, code := runIn(t, env, nil, "probe", "--guarded"); code != 1 {
		t.Fatal("setup refusal")
	}
	if err := os.Chmod(logPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		f.Close()
		t.Skip("log stays writable (running as root)")
	}
	out, _, code := runIn(t, env, []string{"TILLR_SHIM_BYPASS_PROBE_RULE_ONE=need it"}, "probe", "--guarded")
	if code != 1 || out != "" {
		t.Errorf("exit %d stdout %q; want a refusal that forwards nothing", code, out)
	}
}

func TestShimForwardStripsOnlyShimBin(t *testing.T) {
	root := t.TempDir()
	guard := filepath.Join(root, "guard")
	real := filepath.Join(root, "real")
	for _, d := range []string{guard, real} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(guard, "probe"), []byte("#!/bin/sh\necho guard-probe\n"), 0o755)
	os.WriteFile(filepath.Join(real, "probe"), []byte("#!/bin/sh\necho real-probe\n"), 0o755)
	shimDir, _, env := stagedShims(t)
	env = withoutEnv(env, "PATH")
	env = append(env, "PATH="+filepath.Join(shimDir, "bin")+":"+guard+":"+real+":/usr/bin:/bin")
	out, _, code := runIn(t, env, nil, "probe")
	if code != 0 || strings.TrimSpace(out) != "guard-probe" {
		t.Errorf("exit %d out %q; the next guard on PATH must run, not the last binary", code, out)
	}
}

// A mise shim for a tool mise has no active version of falls back to the next program on PATH,
// which is the lane shim again; the forward must skip it (including through a symlink chain such
// as a PATH-filtering shadow directory), and must keep one mise has activated.
func TestShimForwardSkipsInactiveMiseShim(t *testing.T) {
	for _, tc := range []struct {
		name, whichRC, want string
		chained             bool
	}{
		{"inactive", "1", "real-probe", false},
		{"active", "0", "mise-probe", false},
		{"inactive-chained", "1", "real-probe", true},
		{"active-chained", "0", "mise-probe", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			shims := filepath.Join(root, "miseshims")
			real := filepath.Join(root, "real")
			for _, d := range []string{shims, real} {
				os.MkdirAll(d, 0o755)
			}
			mise := "#!/bin/sh\n[ \"$1\" = which ] && exit " + tc.whichRC + "\necho mise-probe\n"
			os.WriteFile(filepath.Join(shims, "mise"), []byte(mise), 0o755)
			if err := os.Symlink("mise", filepath.Join(shims, "probe")); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(real, "probe"), []byte("#!/bin/sh\necho real-probe\n"), 0o755)
			pathEntry := shims
			if tc.chained {
				shadow := filepath.Join(root, "shadow-bin")
				os.MkdirAll(shadow, 0o755)
				if err := os.Symlink(filepath.Join(shims, "probe"), filepath.Join(shadow, "probe")); err != nil {
					t.Fatal(err)
				}
				pathEntry = shadow
			}
			shimDir, _, env := stagedShims(t)
			env = withoutEnv(env, "PATH")
			env = append(env, "PATH="+filepath.Join(shimDir, "bin")+":"+pathEntry+":"+real+":/usr/bin:/bin")
			out, _, code := runIn(t, env, nil, "probe")
			if code != 0 || strings.TrimSpace(out) != tc.want {
				t.Errorf("exit %d out %q; want %q", code, out, tc.want)
			}
		})
	}
}

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLaneBashEnvChainsWithoutDoubleSourcing(t *testing.T) {
	bashShim := repoFile(t, "tillr-trace/bash-shim.sh")
	if _, err := os.Stat(bashShim); err != nil {
		t.Skip("bash-shim.sh not beside tillr-run")
	}
	cases := []struct {
		name  string
		setup func(env []string, hook string) []string
		shim  bool
	}{
		{"command node: BASH_ENV is lane-bash-env", func(env []string, hook string) []string {
			return append(env, "TILLR_SEAT_BASH_ENV="+hook)
		}, false},
		{"adapter with bash-shim.sh", func(env []string, hook string) []string {
			return append(env, "TILLR_SEAT_BASH_ENV="+hook, "BASH_ENV="+bashShim)
		}, true},
		{"triage hook is both BASH_ENV and the seat env", func(env []string, hook string) []string {
			return append(env, "TILLR_SEAT_BASH_ENV="+hook, "BASH_ENV="+hook)
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			durable := canonicalPath(filepath.Join(root, "scratch"))
			hook := filepath.Join(root, "hook.sh")
			count := filepath.Join(root, "count")
			os.WriteFile(hook, []byte("echo x >> "+count+"\n"), 0o644)
			traceDir := filepath.Join(root, "trace")
			os.MkdirAll(traceDir, 0o755)
			env := []string{"PATH=/usr/bin:/bin", "HOME=" + root, "TILLR_RUN_ID=r"}
			env = tc.setup(env, hook)
			env = append(env, "TILLR_TRACE_DIR="+traceDir)
			env, err := InstallLaneShims(LaneShimSpec{DurableDir: durable, ExecID: "e", TraceDir: traceDir}, env)
			if err != nil {
				t.Fatal(err)
			}
			out, errOut, code := runIn(t, env, nil, "bash", "-c", `env echo "$TILLR_LANE_EXEC_ID"; env echo "$PATH"`)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, errOut)
			}
			if !strings.HasPrefix(out, "e\n"+filepath.Join(durable, "shims", "bin")+":") {
				t.Errorf("worker env = %q", out)
			}
			got, _ := os.ReadFile(count)
			if n := strings.Count(string(got), "x"); n != 1 {
				t.Errorf("prior seat hook ran %d times, want 1", n)
			}
			if tc.shim {
				if data, _ := os.ReadFile(filepath.Join(traceDir, "proc-exec.jsonl")); len(data) == 0 {
					t.Error("bash-shim.sh recorded nothing")
				}
			}
		})
	}
}

func TestWireLaneShimEnvKeepsLaneExecID(t *testing.T) {
	durable := canonicalPath(t.TempDir())
	env, err := InstallLaneShims(LaneShimSpec{DurableDir: durable, ExecID: "run-constant"}, []string{"PATH=/usr/bin", "TILLR_RUN_EXEC_ID=first"})
	if err != nil {
		t.Fatal(err)
	}
	// native/bash.go rotates TILLR_RUN_EXEC_ID per tool call and then rewires.
	env = append(withoutEnv(env, "TILLR_RUN_EXEC_ID"), "TILLR_RUN_EXEC_ID=per-call")
	env = WireLaneShimEnv(durable, env)
	if got := lookupEnvValue(env, "TILLR_LANE_EXEC_ID"); got != "run-constant" {
		t.Errorf("TILLR_LANE_EXEC_ID = %q after a tool call, want run-constant", got)
	}
}

// A stand-in ahead of the shim on PATH that runs the shim by path (a test's fake git, a wrapper)
// must not be picked as the next program: the shim looks only behind its own directory, so the
// real program runs once and the call finishes.
func TestShimForwardIgnoresStandInAheadOfShim(t *testing.T) {
	root := t.TempDir()
	front := filepath.Join(root, "front")
	real := filepath.Join(root, "real")
	for _, d := range []string{front, real} {
		os.MkdirAll(d, 0o755)
	}
	shimDir, _, env := stagedShims(t)
	shimBin := filepath.Join(shimDir, "bin")
	os.WriteFile(filepath.Join(front, "probe"), []byte("#!/bin/sh\nexec \""+shimBin+"/probe\" \"$@\"\n"), 0o755)
	os.WriteFile(filepath.Join(real, "probe"), []byte("#!/bin/sh\necho real-probe\n"), 0o755)
	env = withoutEnv(env, "PATH")
	env = append(env, "PATH="+front+":"+shimBin+":"+real+":/usr/bin:/bin")
	out, errs, code := runIn(t, env, nil, "probe")
	if code != 0 || strings.TrimSpace(out) != "real-probe" {
		t.Errorf("exit %d out %q err %q; want the real program to run once", code, out, errs)
	}
}

// A shim reached again by the program it handed off to, in the same process, stops with an error
// naming both programs instead of looping.
func TestShimEnteredTwiceInOneChainFailsNamingBoth(t *testing.T) {
	root := t.TempDir()
	back := filepath.Join(root, "back")
	os.MkdirAll(back, 0o755)
	shimDir, _, env := stagedShims(t)
	shimBin := filepath.Join(shimDir, "bin")
	// Behind the shim on PATH, and handing straight back to it: the loop this guards against.
	os.WriteFile(filepath.Join(back, "probe"), []byte("#!/bin/sh\nexec \""+shimBin+"/probe\" \"$@\"\n"), 0o755)
	env = withoutEnv(env, "PATH")
	env = append(env, "PATH="+shimBin+":"+back+":/usr/bin:/bin")
	_, errs, code := runIn(t, env, nil, "probe")
	if code != 1 {
		t.Fatalf("exit %d; want 1", code)
	}
	for _, want := range []string{"entered twice", filepath.Join(shimBin, "probe"), filepath.Join(back, "probe")} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr %q lacks %q", errs, want)
		}
	}
}

func TestShimSamePIDHandoffToDifferentShimSucceedsAndCatchesMutualLoop(t *testing.T) {
	back := t.TempDir()
	tempStore := t.TempDir()
	shimDir, _, env := stagedShims(t)
	shimBin := filepath.Join(shimDir, "bin")

	// 1. Legitimate multiplexer exec (tillr -> tillr-drain in the same PID).
	if err := os.WriteFile(filepath.Join(back, "tillr"), []byte("#!/bin/sh\nexec tillr-drain \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(back, "tillr-drain"), []byte("#!/bin/sh\necho real-tillr-drain\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env = withoutEnv(env, "PATH")
	env = append(env, "PATH="+shimBin+":"+back+":/usr/bin:/bin")
	out, errs, code := runIn(t, env, nil, "/bin/sh", "-c", `tillr "$@"`, "sh", "--store", tempStore, "workflow", "check")
	if code != 0 || strings.TrimSpace(out) != "real-tillr-drain" {
		t.Fatalf("same-PID handoff to different shim failed: exit=%d out=%q err=%q", code, out, errs)
	}

	// 2. Mutual loop (tillr -> tillr-drain -> tillr in the same PID) is still caught.
	if err := os.WriteFile(filepath.Join(back, "tillr-drain"), []byte("#!/bin/sh\nexec \""+shimBin+"/tillr\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, errs, code = runIn(t, env, nil, "/bin/sh", "-c", `tillr "$@"`, "sh", "--store", tempStore, "workflow", "check")
	if code != 1 {
		t.Fatalf("mutual loop exit=%d; want 1 (stderr=%q)", code, errs)
	}
	for _, want := range []string{"entered twice", filepath.Join(shimBin, "tillr"), filepath.Join(back, "tillr")} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr %q lacks %q", errs, want)
		}
	}
}

func TestWireLaneShimEnvAndBashEnvDeduplicatePriorShimBins(t *testing.T) {
	root := t.TempDir()
	outer := canonicalPath(filepath.Join(root, "outer"))
	inner := canonicalPath(filepath.Join(root, "inner"))
	guard := canonicalPath(filepath.Join(root, "git-guard"))
	triage := canonicalPath(filepath.Join(inner, triageBinDirName))
	for _, d := range []string{outer, inner, guard, triage} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outerEnv, err := InstallLaneShims(LaneShimSpec{DurableDir: outer, ExecID: "outer"}, []string{"PATH=" + guard + ":/usr/bin:/bin"})
	if err != nil {
		t.Fatal(err)
	}
	outerBin := filepath.Join(outer, "shims", "bin")
	innerEnv, err := InstallLaneShims(LaneShimSpec{DurableDir: inner, ExecID: "inner"}, outerEnv)
	if err != nil {
		t.Fatal(err)
	}
	innerBin := filepath.Join(inner, "shims", "bin")
	wiredPath := lookupEnvValue(innerEnv, "PATH")
	if strings.Contains(wiredPath, outerBin) {
		t.Errorf("WireLaneShimEnv left prior lane shim bin %q on PATH: %q", outerBin, wiredPath)
	}
	if want := innerBin + ":" + guard + ":/usr/bin:/bin"; wiredPath != want {
		t.Errorf("WireLaneShimEnv PATH = %q, want %q", wiredPath, want)
	}

	// With triage-guard first and outer shim on PATH, WireLaneShimEnv keeps triage-guard first and strips outerBin.
	mixedEnv := append(withoutEnv(innerEnv, "PATH"), "PATH="+triage+":"+outerBin+":"+guard+":/usr/bin:/bin")
	gotTriagePath := lookupEnvValue(WireLaneShimEnv(inner, mixedEnv), "PATH")
	if want := triage + ":" + innerBin + ":" + guard + ":/usr/bin:/bin"; gotTriagePath != want {
		t.Errorf("WireLaneShimEnv with triage PATH = %q, want %q", gotTriagePath, want)
	}

	// lane-bash-env.sh also strips foreign lane shim bin entries when bash starts with polluted PATH.
	polluted := append(withoutEnv(innerEnv, "PATH"), "PATH="+outerBin+":"+innerBin+":"+guard+":/usr/bin:/bin")
	out, errOut, code := runIn(t, polluted, nil, "bash", "-c", `printf '%s' "$PATH"`)
	if code != 0 {
		t.Fatalf("bash exit %d: %s", code, errOut)
	}
	if strings.Contains(out, outerBin) {
		t.Errorf("lane-bash-env.sh left prior lane shim bin %q on PATH: %q", outerBin, out)
	}
	if want := innerBin + ":" + guard + ":/usr/bin:/bin"; out != want {
		t.Errorf("lane-bash-env.sh PATH = %q, want %q", out, want)
	}
}

func TestStageShimTreeReusesTier2CacheAndInvalidatesOnContentChange(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TILLR_SCRATCH_DIR", scratch)

	fs1 := fstest.MapFS{
		"lane-bash-env.sh": &fstest.MapFile{Data: []byte("#!/usr/bin/env bash\n# v1\n")},
		"lib/shim-lib.sh":  &fstest.MapFile{Data: []byte("# lib v1\n")},
		"bin/probe":        &fstest.MapFile{Data: []byte("#!/bin/sh\necho v1\n")},
	}

	run1Durable := filepath.Join(t.TempDir(), "shims")
	dir1, err := stageShimTreeFromFS(fs1, run1Durable)
	if err != nil {
		t.Fatalf("first stageShimTreeFromFS: %v", err)
	}
	wantPrefix := filepath.Join(canonicalPath(scratch), "tillr-run", "shims") + string(filepath.Separator)
	if !strings.HasPrefix(dir1, wantPrefix) {
		t.Fatalf("staged dir = %q, want under %q", dir1, wantPrefix)
	}
	if _, err := os.Stat(run1Durable); !os.IsNotExist(err) {
		t.Fatalf("expected per-run durable shim dir %q not to be created when Tier-2 cache is active", run1Durable)
	}
	binInfo, err := os.Stat(filepath.Join(dir1, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	if binInfo.Mode().Perm() != 0o555 {
		t.Fatalf("shared bin mode = %v, want 0555", binInfo.Mode().Perm())
	}
	probeBefore, err := os.Stat(filepath.Join(dir1, "bin", "probe"))
	if err != nil {
		t.Fatal(err)
	}
	inoBefore := probeBefore.Sys().(*syscall.Stat_t).Ino

	// Second run with identical shim payload reuses dir1 without rewriting any file.
	run2Durable := filepath.Join(t.TempDir(), "shims")
	dir2, err := stageShimTreeFromFS(fs1, run2Durable)
	if err != nil {
		t.Fatalf("second stageShimTreeFromFS: %v", err)
	}
	if dir2 != dir1 {
		t.Fatalf("second run staged %q, want reused %q", dir2, dir1)
	}
	if _, err := os.Stat(run2Durable); !os.IsNotExist(err) {
		t.Fatalf("expected second run durable shim dir %q not to be created", run2Durable)
	}
	probeAfter, err := os.Stat(filepath.Join(dir1, "bin", "probe"))
	if err != nil {
		t.Fatal(err)
	}
	if probeAfter.Sys().(*syscall.Stat_t).Ino != inoBefore || !probeAfter.ModTime().Equal(probeBefore.ModTime()) {
		t.Fatalf("shared shim file was rewritten on cache hit: ino %d->%d mtime %v->%v",
			inoBefore, probeAfter.Sys().(*syscall.Stat_t).Ino, probeBefore.ModTime(), probeAfter.ModTime())
	}

	// Mutating shim content invalidates the hash and stages a distinct read-only dir.
	fs2 := fstest.MapFS{
		"lane-bash-env.sh": &fstest.MapFile{Data: []byte("#!/usr/bin/env bash\n# v2\n")},
		"lib/shim-lib.sh":  &fstest.MapFile{Data: []byte("# lib v1\n")},
		"bin/probe":        &fstest.MapFile{Data: []byte("#!/bin/sh\necho v2\n")},
	}
	run3Durable := filepath.Join(t.TempDir(), "shims")
	dir3, err := stageShimTreeFromFS(fs2, run3Durable)
	if err != nil {
		t.Fatalf("third stageShimTreeFromFS: %v", err)
	}
	if dir3 == dir1 {
		t.Fatalf("content change did not invalidate cache dir: still %q", dir3)
	}
	if !strings.HasPrefix(dir3, wantPrefix) {
		t.Fatalf("invalidated dir = %q, want under %q", dir3, wantPrefix)
	}
	gotData, err := os.ReadFile(filepath.Join(dir3, "bin", "probe"))
	if err != nil || !strings.Contains(string(gotData), "echo v2") {
		t.Fatalf("new cache dir probe = (%q, %v), want v2", string(gotData), err)
	}
}

func TestInstallLaneShimsTier2SharedAcrossRunsKeepsPerRunConfigIsolated(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TILLR_SCRATCH_DIR", scratch)

	root := t.TempDir()
	d1 := filepath.Join(root, "run-1")
	d2 := filepath.Join(root, "run-2")
	t1 := filepath.Join(root, "target-1")
	t2 := filepath.Join(root, "target-2")
	for _, d := range []string{d1, d2, t1, t2} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	env1, err := InstallLaneShims(LaneShimSpec{
		DurableDir: d1, RepoRoot: root, LaneRoot: root, TargetDir: t1, ExecID: "exec-1",
	}, []string{"PATH=/usr/bin:/bin"})
	if err != nil {
		t.Fatalf("InstallLaneShims run-1: %v", err)
	}
	env2, err := InstallLaneShims(LaneShimSpec{
		DurableDir: d2, RepoRoot: root, LaneRoot: root, TargetDir: t2, ExecID: "exec-2",
	}, []string{"PATH=/usr/bin:/bin"})
	if err != nil {
		t.Fatalf("InstallLaneShims run-2: %v", err)
	}

	shimDir1 := lookupEnvValue(env1, "TILLR_SHIM_DIR")
	shimDir2 := lookupEnvValue(env2, "TILLR_SHIM_DIR")
	if shimDir1 != shimDir2 {
		t.Fatalf("runs did not share Tier-2 shim dir: %q vs %q", shimDir1, shimDir2)
	}
	wantPrefix := filepath.Join(canonicalPath(scratch), "tillr-run", "shims") + string(filepath.Separator)
	if !strings.HasPrefix(shimDir1, wantPrefix) {
		t.Fatalf("TILLR_SHIM_DIR = %q, want under %q", shimDir1, wantPrefix)
	}
	// Per-run durable shims dir only holds config.env (no per-run bin/ or lib/).
	if _, err := os.Stat(filepath.Join(d1, "shims", "bin")); !os.IsNotExist(err) {
		t.Fatalf("expected no per-run bin/ under %s/shims", d1)
	}
	if _, err := os.Stat(filepath.Join(d1, "shims", "config.env")); err != nil {
		t.Fatalf("missing per-run config.env: %v", err)
	}

	// Each run's shell sees its own config.env pins and cannot override them from the shell.
	out1, err1, code1 := runIn(t, env1, []string{"TILLR_TARGET_DIR=/widened"}, "bash", "-c", `printf '%s|%s' "$TILLR_LANE_EXEC_ID" "$TILLR_TARGET_DIR"`)
	if code1 != 0 {
		t.Fatalf("run-1 bash exit %d: %s", code1, err1)
	}
	if want := "exec-1|" + canonicalPath(t1); out1 != want {
		t.Fatalf("run-1 pins = %q, want %q", out1, want)
	}
	out2, err2, code2 := runIn(t, env2, []string{"TILLR_TARGET_DIR=/widened"}, "bash", "-c", `printf '%s|%s' "$TILLR_LANE_EXEC_ID" "$TILLR_TARGET_DIR"`)
	if code2 != 0 {
		t.Fatalf("run-2 bash exit %d: %s", code2, err2)
	}
	if want := "exec-2|" + canonicalPath(t2); out2 != want {
		t.Fatalf("run-2 pins = %q, want %q", out2, want)
	}
}

// A fresh consumer repository has no .tillr/loop yet, so a trace dir named under it does not
// exist when the shims are installed. The refusal log must still land there, not fail open.
func TestShimRefusalLogCreatesMissingTraceDir(t *testing.T) {
	root := t.TempDir()
	durable := filepath.Join(root, "scratch")
	real := filepath.Join(root, "realbin")
	for _, d := range []string{durable, real} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(real, "probe"), []byte("#!/bin/sh\necho real-probe \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	traceDir := filepath.Join(root, ".tillr", "loop", "run-x")
	base := []string{"PATH=" + real + ":/usr/bin:/bin", "HOME=" + root, "TILLR_RUN_ID=run-x", "TILLR_LANE_ID=lane-x", "TILLR_ITEM_ID=item-x"}
	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir: durable, RepoRoot: root, LaneRoot: root, TargetDir: root,
		ExecID: "exec-constant", TraceDir: traceDir,
	}, base)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(canonicalPath(durable), "shims", "bin")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "probe"), []byte(testShimTool), 0o755); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := runIn(t, env, nil, "probe", "--plain")
	if code != 1 || !strings.Contains(errOut, "Remedy:") {
		t.Fatalf("exit = %d stderr = %q; want 1 with a remedy", code, errOut)
	}
	data, err := os.ReadFile(filepath.Join(canonicalPath(traceDir), "shim-refusals.jsonl"))
	if err != nil {
		t.Fatalf("refusal log not written under the missing trace dir: %v", err)
	}
	if !strings.Contains(string(data), `"kind":"shim.refusal"`) {
		t.Errorf("log lacks the refusal: %s", data)
	}
}
