package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pathWithoutTimeout answers a PATH holding every program the host's PATH holds except GNU
// timeout, with tillr-run's directory first, so a case proves wall enforcement does not lean on it.
func pathWithoutTimeout(t *testing.T) string {
	t.Helper()
	farm := filepath.Join(scratch(t, "notimeout"), "bin")
	if err := os.MkdirAll(farm, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, "..", "lib", "shim-lib.sh")); err == nil {
			continue // A lane shim directory: its programs find their library beside themselves.
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if e.Name() == "timeout" || e.Name() == "gtimeout" {
				continue
			}
			_ = os.Symlink(filepath.Join(dir, e.Name()), filepath.Join(farm, e.Name())) // First wins.
		}
	}
	for _, name := range []string{"timeout", "gtimeout"} {
		if _, err := os.Lstat(filepath.Join(farm, name)); err == nil {
			t.Fatalf("%s is still on the stripped PATH", name)
		}
	}
	return farm
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode()
	}
	return -1
}

func TestWallFaceEndsTheGroupAndAnswers124(t *testing.T) {
	farm := pathWithoutTimeout(t)
	pidFile := filepath.Join(scratch(t, "wall"), "grandchild.pid")
	cmd := exec.Command(ensureTillrRunBin(t), "wall", "1", "--", "sh", "-c", `sleep 60 & echo $! > "$1"; wait`, "sh", pidFile)
	cmd.Env = append(os.Environ(), "PATH="+farm)
	err := cmd.Run()
	if code := exitCode(err); code != 124 {
		t.Fatalf("an expired wall exited %d, want 124: %v", code, err)
	}
	raw, _ := os.ReadFile(pidFile)
	pid := strings.TrimSpace(string(raw))
	if pid == "" {
		t.Fatalf("the program never recorded its grandchild")
	}
	deadline := time.Now().Add(hangGuard)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat("/proc/" + pid); err != nil {
			break
		}
		if stat, _ := os.ReadFile("/proc/" + pid + "/stat"); strings.Contains(string(stat), ") Z ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the grandchild %s outlived the wall", pid)
		}
		<-ticker.C
	}
}

func TestWallFaceForwardsTheProgramsStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"in time, success", []string{"1000", "--", "true"}, 0},
		{"in time, failure", []string{"1000", "--", "sh", "-c", "exit 7"}, 7},
		{"zero is unbounded", []string{"0", "--", "sh", "-c", "sleep 1; exit 5"}, 5},
		{"negative is unbounded", []string{"-1", "--", "sh", "-c", "exit 3"}, 3},
		{"missing program", []string{"5", "--", "/nonexistent/program"}, 127},
		{"help", []string{"--help"}, 0},
		{"short help", []string{"-h"}, 0},
		{"no separator", []string{"5", "true"}, 2},
		{"bad seconds", []string{"soon", "--", "true"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code := exitCode(exec.Command(ensureTillrRunBin(t), append([]string{"wall"}, tc.args...)...).Run()); code != tc.want {
				t.Fatalf("exit %d, want %d", code, tc.want)
			}
		})
	}
}

// adapterCase names an adapter's flags and the harness program it launches.
type adapterCase struct {
	adapter, harness string
	args             []string
}

var wallAdapters = []adapterCase{
	{"pi", "pi", []string{"--backend", "pi", "--model", "m", "--effort", "medium"}},
	{"claude", "claude", []string{"--backend", "claude", "--model", "m", "--effort", "medium"}},
	{"agy", "agy", []string{"--backend", "agy", "--model", "m"}},
	{"muse", "muse", []string{"--backend", "muse", "--model", "m", "--effort", "medium"}},
}

// adapterRun launches one adapter against a stub harness that records its parent's command line
// and then sleeps. It answers the adapter's exit status, how long it took, and that record.
func adapterRun(t *testing.T, c adapterCase, execID string, extra ...string) (int, string) {
	t.Helper()
	adapter, err := filepath.Abs(filepath.Join("backends", c.adapter, "run-"+c.adapter))
	if err != nil {
		t.Fatal(err)
	}
	base := scratch(t, "wall-"+c.adapter)
	stubs := filepath.Join(base, "stubs")
	parentLog := filepath.Join(base, "parent.txt")
	writeExecutable(t, filepath.Join(stubs, c.harness),
		"#!/bin/sh\n[ \"$1\" != model-profile ] || exit 0\ntr '\\0' ' ' < /proc/$PPID/cmdline > \"$STUB_PARENT\"\n[ -n \"$TILLR_RUN_EXEC_ID\" ] || sleep 30\n")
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
	cmd := exec.Command(adapter, append(append([]string{}, c.args...), extra...)...)
	cmd.Dir = worktree
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PATH=") && !strings.HasPrefix(entry, "TILLR_RUN_EXEC_ID=") && !strings.HasPrefix(entry, "TILLR_RUN_BIN=") && !strings.HasPrefix(entry, "TILLR_PAUSE_REQUEST=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "PATH="+stubs+string(os.PathListSeparator)+pathWithoutTimeout(t), "TILLR_RUN_BIN="+ensureTillrRunBin(t), "STUB_PARENT="+parentLog)
	if execID != "" {
		cmd.Env = append(cmd.Env, "TILLR_RUN_EXEC_ID="+execID)
	}
	out, err := cmd.CombinedOutput()
	parent, _ := os.ReadFile(parentLog)
	if code := exitCode(err); code == -1 {
		t.Fatalf("%s did not run: %v: %s", c.adapter, err, out)
	}
	if exitCode(err) != 124 && execID == "" {
		errLog, _ := os.ReadFile(filepath.Join(base, "lane", "stream.err"))
		t.Logf("%s output: %s %s", c.adapter, out, errLog)
	}
	return exitCode(err), string(parent)
}

func TestStandaloneAdaptersEnforceTheWallWithoutGNUTimeout(t *testing.T) {
	for _, c := range wallAdapters {
		t.Run(c.adapter, func(t *testing.T) {
			code, parent := adapterRun(t, c, "", "--timeout", "3")
			if code != 124 {
				t.Fatalf("run-%s --timeout 3 exited %d, want 124: %s", c.adapter, code, parent)
			}
			if !strings.Contains(parent, " wall 3 -- ") {
				t.Fatalf("the harness's parent was %q, want a tillr-run wall wrapper", parent)
			}
		})
	}
}

func TestRunnerManagedAdaptersPrependNoWallWrapper(t *testing.T) {
	for _, c := range wallAdapters {
		t.Run(c.adapter, func(t *testing.T) {
			// The stub returns at once when an exec marker is set: only its parent is of interest.
			_, parent := adapterRun(t, c, "exec-id-1", "--timeout", "1")
			if strings.Contains(parent, " wall ") {
				t.Fatalf("run-%s under exec prepended a wall wrapper: %q", c.adapter, parent)
			}
		})
	}
}

// Under `tillr-run exec` the runner itself holds the wall on the child group, with no timeout binary on PATH.
func TestExecEnforcesTheWallWithoutGNUTimeout(t *testing.T) {
	t.Setenv("PATH", pathWithoutTimeout(t))
	dir := scratch(t, "exec-wall")
	req := base("run_wall", "sh", "-c", "sleep 60")
	req.TimeoutMS = 1000
	code, out := execFace(t, filepath.Join(dir, "board.sqlite3"), filepath.Join(dir, "lanes"), envelope(t, "run.request", "req-1", req))
	if !strings.Contains(string(out), `"end_cause":"time-limit"`) {
		t.Fatalf("the record does not end with end_cause time-limit (exit %d): %s", code, out)
	}
}
