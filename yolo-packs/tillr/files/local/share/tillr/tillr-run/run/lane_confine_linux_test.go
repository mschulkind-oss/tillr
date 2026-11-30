//go:build linux

package run

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/proctest"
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
