//go:build linux

package heavyrun

import (
	"bytes"
	"github.com/mschulkind-oss/tillr/proctest"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The heavy supervisor is a child subreaper (PrepareHeavyTree), so every orphan its
// command leaves is adopted by it. It reaped them only after the command ended
// (FinishHeavyTree): on 2026-11-18 one supervisor of a heavy gate run, alive since
// 10:08, held 6,408 zombies, nearly all git. The supervisor reaps what it adopts as it
// exits, and never the direct child, whose exit status is the command's verdict.
//
// The subreaper is a helper process, so the test binary itself never adopts anything.
// Every wait below is for a state change that must come; there is no wall-clock bound.
func TestASubreaperReapsTheOrphansItAdoptsAndLeavesItsOwnChild(t *testing.T) {
	if dir := os.Getenv("TILLR_TEST_REAP_DIR"); dir != "" {
		subreaperHelper(t, dir)
		return
	}
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestASubreaperReapsTheOrphansItAdoptsAndLeavesItsOwnChild$", "-test.v")
	cmd.Env = append(os.Environ(), "TILLR_TEST_REAP_DIR="+scratchUnderDurable(t))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("subreaper helper: %v\n%s", err, out.String())
	}
}

func subreaperHelper(t *testing.T, dir string) {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	pidFile, release := filepath.Join(dir, "orphan.PID"), filepath.Join(dir, "release")
	if err := unix.Mkfifo(release, 0o600); err != nil {
		t.Fatal(err)
	}
	// The command's subshell starts the orphan in the background and exits at once, so
	// the orphan is adopted while it waits on the fifo. The command waits on stdin.
	command := exec.Command("sh", "-c", `( sh -c 'echo $$ > "$1.part" && mv "$1.part" "$1"; read x < "$2"' sh "$1" "$2" & ); read x; exit 7`, "sh", pidFile, release)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	direct := command.Process.Pid
	var orphan int
	tick, stop := pollTicker()
	defer stop()
	for {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			reported, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			// The orphan wrote its own pid; use only the pid of a process this test owns.
			if orphan = proctest.Resolve(reported); orphan == 0 {
				t.Fatalf("orphan pid %d is not a live process this test owns", reported)
			}
			break
		}
		// The command blocks on stdin until the test closes it, so a command that has
		// exited (a zombie, since nothing has waited on it) can never publish the file.
		if p, perr := ReadHeavyProcess(direct); perr != nil || p.State == "Z" {
			t.Fatalf("the command ended before it published the orphan's pid: state %q, err %v", p.State, perr)
		}
		<-tick
	}
	awaitProcess(t, orphan, func(p HeavyProcess) bool { return p.Parent == os.Getpid() })
	fifo, err := os.OpenFile(release, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fifo.WriteString("go\n"); err != nil {
		t.Fatal(err)
	}
	fifo.Close()
	awaitProcess(t, orphan, func(p HeavyProcess) bool { return p.State == "Z" })

	if err := reapAdoptedOrphans(direct); err != nil {
		t.Fatal(err)
	}
	if p, err := ReadHeavyProcess(orphan); !heavyProcessDisappeared(err) {
		t.Fatalf("the adopted orphan %d was not reaped: state %q, err %v", orphan, p.State, err)
	}

	// The direct child, exited and unreaped, is the command's own: its status stays
	// for the command's Wait.
	stdin.Close()
	awaitProcess(t, direct, func(p HeavyProcess) bool { return p.State == "Z" })
	if err := reapAdoptedOrphans(direct); err != nil {
		t.Fatal(err)
	}
	err = command.Wait()
	if command.ProcessState == nil || command.ProcessState.ExitCode() != 7 {
		t.Fatalf("the direct child's exit status was taken: %v", err)
	}
}

// hangGuard bounds a wait on a child that never reaches its state; a loaded machine needs minutes, not seconds.
const hangGuard = 5 * time.Minute

// pollTicker paces a polling loop at one millisecond; the returned stop ends the ticker.
func pollTicker() (<-chan time.Time, func()) {
	t := time.NewTicker(time.Millisecond)
	return t.C, t.Stop
}

// awaitProcess waits, with no deadline, until pid's /proc state satisfies ok.
func awaitProcess(t *testing.T, pid int, ok func(HeavyProcess) bool) {
	t.Helper()
	tick, stop := pollTicker()
	defer stop()
	for {
		p, err := ReadHeavyProcess(pid)
		if err != nil {
			t.Fatalf("process %d: %v", pid, err)
		}
		if ok(p) {
			return
		}
		<-tick
	}
}

// startSupervisedOrphan runs the command of the subreaper scenario in its own process group,
// as the supervisor does, and returns once the orphan it leaves is adopted by this process.
// The orphan then blocks on the release fifo until the test writes to it.
func startSupervisedOrphan(t *testing.T, dir string) (command *exec.Cmd, stdin io.WriteCloser, direct, orphan int, release string) {
	t.Helper()
	pidFile := filepath.Join(dir, "orphan.PID")
	release = filepath.Join(dir, "release")
	if err := unix.Mkfifo(release, 0o600); err != nil {
		t.Fatal(err)
	}
	command = exec.Command("sh", "-c", `( sh -c 'echo $$ > "$1.part" && mv "$1.part" "$1"; read x < "$2"' sh "$1" "$2" & ); read x; exit 7`, "sh", pidFile, release)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	direct = command.Process.Pid
	tick, stop := pollTicker()
	defer stop()
	for orphan == 0 {
		raw, err := os.ReadFile(pidFile)
		if err == nil {
			reported, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			if orphan = proctest.Resolve(reported); orphan == 0 {
				t.Fatalf("orphan pid %d is not a live process this test owns", reported)
			}
		}
		<-tick
	}
	awaitProcess(t, orphan, func(p HeavyProcess) bool { return p.Parent == os.Getpid() })
	return command, stdin, direct, orphan, release
}

// startUnrelatedExit starts a child of this process in its own process group. It shares
// the process's group, as a parallel command of a test binary does, and has exited but
// is left unreaped: only its owner's Wait may take its status.
func startUnrelatedExit(t *testing.T) *exec.Cmd {
	t.Helper()
	unrelated := exec.Command("sh", "-c", "exit 0")
	if err := unrelated.Start(); err != nil {
		t.Fatal(err)
	}
	awaitProcess(t, unrelated.Process.Pid, func(p HeavyProcess) bool { return p.State == "Z" })
	return unrelated
}

// runSubreaperHelper reruns the named test in a child process that is a subreaper, with
// dir for its files, so that the test process itself adopts nothing.
func runSubreaperHelper(t *testing.T, envName, testName string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^"+testName+"$", "-test.v")
	cmd.Env = append(os.Environ(), envName+"="+scratchUnderDurable(t))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("subreaper helper: %v\n%s", err, out.String())
	}
}

// TestReapAdoptedOrphansLeavesAnUnrelatedZombieForItsOwner: an unrelated exited child, left
// unreaped, must not mask the owned orphan, and must keep its status for its own Wait.
func TestReapAdoptedOrphansLeavesAnUnrelatedZombieForItsOwner(t *testing.T) {
	const envName = "TILLR_TEST_REAP_UNRELATED_DIR"
	const testName = "TestReapAdoptedOrphansLeavesAnUnrelatedZombieForItsOwner"
	if dir := os.Getenv(envName); dir != "" {
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		unrelated := startUnrelatedExit(t)
		command, stdin, direct, orphan, release := startSupervisedOrphan(t, dir)
		fifo, err := os.OpenFile(release, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fifo.WriteString("go\n"); err != nil {
			t.Fatal(err)
		}
		fifo.Close()
		awaitProcess(t, orphan, func(p HeavyProcess) bool { return p.State == "Z" })

		if err := reapAdoptedOrphans(direct); err != nil {
			t.Fatal(err)
		}
		if p, err := ReadHeavyProcess(orphan); !heavyProcessDisappeared(err) {
			t.Fatalf("the owned orphan %d was masked by an unrelated zombie and not reaped: state %q, err %v", orphan, p.State, err)
		}
		// The unrelated zombie is still unreaped here: cleanup must not have taken it.
		awaitProcess(t, unrelated.Process.Pid, func(p HeavyProcess) bool { return p.State == "Z" })

		stdin.Close()
		awaitProcess(t, direct, func(p HeavyProcess) bool { return p.State == "Z" })
		if err := reapAdoptedOrphans(direct); err != nil {
			t.Fatal(err)
		}
		if err := command.Wait(); command.ProcessState == nil || command.ProcessState.ExitCode() != 7 {
			t.Fatalf("the direct child's exit status was taken: %v", err)
		}
		// Only now, after cleanup, does the unrelated child's own Wait take its status.
		if err := unrelated.Wait(); err != nil {
			t.Fatalf("the unrelated child's status was taken by cleanup: %v", err)
		}
		return
	}
	t.Parallel()
	runSubreaperHelper(t, envName, testName)
}

// TestFinishHeavyTreeKillsOwnedAndLeavesAnUnrelatedZombieForItsOwner: cleanup must kill
// and reap the owned orphan even while an unrelated exited child stays unreaped, and it
// must finish, not stall on that child, which is only reaped after cleanup returns.
func TestFinishHeavyTreeKillsOwnedAndLeavesAnUnrelatedZombieForItsOwner(t *testing.T) {
	const envName = "TILLR_TEST_FINISH_UNRELATED_DIR"
	const testName = "TestFinishHeavyTreeKillsOwnedAndLeavesAnUnrelatedZombieForItsOwner"
	if dir := os.Getenv(envName); dir != "" {
		if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		unrelated := startUnrelatedExit(t)
		command, stdin, direct, orphan, _ := startSupervisedOrphan(t, dir)
		stdin.Close()
		awaitProcess(t, direct, func(p HeavyProcess) bool { return p.State == "Z" })
		if err := command.Wait(); command.ProcessState == nil || command.ProcessState.ExitCode() != 7 {
			t.Fatalf("the direct child's exit status was taken: %v", err)
		}

		finished := make(chan error, 1)
		go func() { finished <- FinishHeavyTree() }()
		select {
		case err := <-finished:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(hangGuard):
			t.Fatal("FinishHeavyTree stalled on an unrelated unreaped zombie")
		}
		if p, err := ReadHeavyProcess(orphan); !heavyProcessDisappeared(err) {
			t.Fatalf("the owned orphan %d survived cleanup: state %q, err %v", orphan, p.State, err)
		}
		// Cleanup returned while the unrelated child was still unreaped; its status is intact.
		if p, err := ReadHeavyProcess(unrelated.Process.Pid); err != nil || p.State != "Z" {
			t.Fatalf("cleanup disturbed the unrelated child: state %q, err %v", p.State, err)
		}
		if err := unrelated.Wait(); err != nil {
			t.Fatalf("the unrelated child's status was taken by cleanup: %v", err)
		}
		return
	}
	t.Parallel()
	runSubreaperHelper(t, envName, testName)
}
