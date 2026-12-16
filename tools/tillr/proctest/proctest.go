// Package proctest is the one place a test turns a pid it read from a file into a signal.
//
// A pid a child wrote about itself is only a number in the child's own PID namespace. A
// confined lane run (a private PID namespace) writes small numbers such as 7 that name some
// unrelated process outside it. A test that signals such a number kills an unrelated process;
// on 2026-11-28 that ended every process in the drain's container, four times. So a test never
// calls syscall.Kill with a pid it read: it asks this package, which refuses a pid it cannot
// prove belongs to the test.
package proctest

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// OwnerEnv is the environment variable this package sets in the test process. Every process the
// test starts inherits it unless its environment is rebuilt, which proves ownership of a
// process that is no longer a descendant (an orphan reparented to init).
const OwnerEnv = "TILLR_PROCTEST_OWNER"

func init() {
	// The mark names this test process by its own pid, so one test binary's marks never
	// vouch for another's.
	_ = os.Setenv(OwnerEnv, strconv.Itoa(os.Getpid()))
}

// Owned reports whether pid is provably this test's: a descendant by parent chain, or a
// process carrying this test's mark. A pid that is not alive, is this process, or is 1 or
// lower is not owned.
func Owned(pid int) (bool, error) {
	if pid <= 1 || pid == os.Getpid() {
		return false, nil
	}
	if ppidChainReaches(pid, os.Getpid()) {
		return true, nil
	}
	// A process in the middle of exec shows an empty or truncated environment for a moment (the
	// mark is appended last, so a short read loses it first). Re-read until the mark appears,
	// the process is gone, or two consecutive non-empty reads agree, and only then refuse.
	want := OwnerEnv + "=" + strconv.Itoa(os.Getpid())
	var prev []byte
	for i := 0; i < 40; i++ {
		env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
		if err != nil {
			return false, nil
		}
		for _, kv := range strings.Split(string(env), "\x00") {
			if kv == want {
				return true, nil
			}
		}
		if len(env) > 0 && string(env) == string(prev) {
			return false, nil
		}
		prev = env
		time.Sleep(5 * time.Millisecond)
	}
	return false, nil
}

// Resolve turns reported, a pid a child wrote about itself, into the pid of the process this
// test owns that has that number, or 0 when no live owned process has it. The child may have
// lived in a private PID namespace, where its number is not its pid here, so the raw number is
// never signaled: Resolve scans the outer /proc for a process whose innermost NSpid entry is
// reported and that is provably the test's (see Owned). A live unrelated process that merely
// shares the number is not the test's and is not returned.
func Resolve(reported int) int {
	if reported <= 1 {
		return 0
	}
	want := strconv.Itoa(reported)
	// Fast path: the same number in this namespace, when it is the test's.
	if status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", reported)); err == nil && nsLast(string(status)) == want {
		if ok, _ := Owned(reported); ok {
			return reported
		}
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 || pid == os.Getpid() {
			continue
		}
		status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			continue
		}
		if nsLast(string(status)) != want {
			continue
		}
		if ok, _ := Owned(pid); ok {
			return pid
		}
	}
	// Already an outer pid: a pid Resolve returned, or one read from the outer /proc, names an
	// owned process by its own number here. No process's innermost NSpid entry matched, so
	// translation is idempotent: Resolve(Resolve(x)) == Resolve(x).
	if ok, _ := Owned(reported); ok {
		return reported
	}
	return 0
}

func nsLast(status string) string {
	for _, line := range strings.Split(status, "\n") {
		if rest, ok := strings.CutPrefix(line, "NSpid:"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				return f[len(f)-1]
			}
		}
	}
	return ""
}

// Signal sends sig to the owned process that reported has resolved to. When none is live (the
// process already exited, or the number names something that is not the test's) nothing is
// signaled and the result is nil: a pid this package cannot prove is the test's is never
// signaled.
func Signal(t testing.TB, reported int, sig syscall.Signal) error {
	t.Helper()
	return SignalOwned(reported, sig)
}

// SignalOwned is Signal for a caller that has no testing.TB.
func SignalOwned(reported int, sig syscall.Signal) error {
	pid := Resolve(reported)
	if pid == 0 {
		return nil
	}
	if err := syscall.Kill(pid, sig); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}

// Kill is Signal with SIGKILL, for t.Cleanup.
func Kill(t testing.TB, reported int) {
	t.Helper()
	if err := Signal(t, reported, syscall.SIGKILL); err != nil {
		t.Errorf("%v", err)
	}
}

// Alive reports whether the owned process reported resolves to is live and not a zombie. A
// number that names no owned process is not alive: polling kill(pid, 0) on it would answer for
// an unrelated process and the wait would never end.
func Alive(t testing.TB, reported int) bool {
	t.Helper()
	return IsAlive(reported)
}

// IsAlive is Alive for a caller that has no testing.TB.
func IsAlive(reported int) bool {
	pid := Resolve(reported)
	if pid == 0 {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	_, state, _ := parseStat(string(stat))
	return state != "Z" && state != "X"
}

// ReadPID reads a pid a child wrote to path. The number is a raw read, valid only in the
// child's own PID namespace: pass it through OuterPID when the child ran in one, and through
// Signal, Kill or Alive, which check ownership, before acting on it.
func ReadPID(t testing.TB, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// OuterPID translates inner, a pid some process reported from inside its own PID namespace,
// into the pid the same process has in this namespace. root is the outer pid of the process
// that started the namespace (or any ancestor of the reporting process). It scans /proc for a
// descendant of root whose innermost NSpid entry equals inner. It returns 0 when no live
// descendant matches. A pid with no deeper namespace (NSpid of one entry) matches itself.
func OuterPID(root, inner int) int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !ppidChainReaches(pid, root) && pid != root {
			continue
		}
		status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(status), "\n") {
			rest, ok := strings.CutPrefix(line, "NSpid:")
			if !ok {
				continue
			}
			f := strings.Fields(rest)
			if len(f) > 0 && f[len(f)-1] == strconv.Itoa(inner) && (len(f) > 1 || pid == inner) {
				return pid
			}
		}
	}
	return 0
}

func ppidChainReaches(pid, ancestor int) bool {
	for i := 0; i < 256 && pid > 1; i++ {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		ppid, _, ok := parseStat(string(raw))
		if !ok {
			return false
		}
		if ppid == ancestor {
			return true
		}
		pid = ppid
	}
	return false
}

func parseStat(s string) (ppid int, state string, ok bool) {
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return 0, "", false
	}
	f := strings.Fields(s[end+1:])
	if len(f) < 2 {
		return 0, "", false
	}
	p, err := strconv.Atoi(f[1])
	if err != nil {
		return 0, "", false
	}
	return p, f[0], true
}
