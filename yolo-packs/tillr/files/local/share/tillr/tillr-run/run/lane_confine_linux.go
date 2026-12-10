//go:build linux

package run

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const nsStatusFDEnv = "TILLR_NS_STATUS_FD"

type linuxNSStatusPipe struct {
	r  *os.File
	w  *os.File
	br *bufio.Reader
}

func attachNSStatusPipe(cmd *exec.Cmd) laneStatusPipe {
	r, w, err := os.Pipe()
	if err != nil {
		return nil
	}
	fd := 3 + len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, w)
	cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", nsStatusFDEnv, fd))
	return &linuxNSStatusPipe{r: r, w: w}
}

func (p *linuxNSStatusPipe) waitStart() error {
	if p == nil {
		return nil
	}
	if p.w != nil {
		_ = p.w.Close()
		p.w = nil
	}
	p.br = bufio.NewReader(p.r)
	line, err := p.br.ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "ok" {
		return nil
	}
	if msg, ok := strings.CutPrefix(line, "err:"); ok {
		return errors.New(msg)
	}
	if err != nil {
		return fmt.Errorf("confined target failed to start: %w: %w", errNSStatusClosed, err)
	}
	return fmt.Errorf("unexpected namespace start status %q", line)
}

func (p *linuxNSStatusPipe) waitSignal() (int, bool) {
	if p == nil || p.br == nil {
		return 0, false
	}
	line, err := p.br.ReadString('\n')
	if err != nil && line == "" {
		return 0, false
	}
	line = strings.TrimSpace(line)
	if s, ok := strings.CutPrefix(line, "sig:"); ok {
		if n, convErr := strconv.Atoi(s); convErr == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

func (p *linuxNSStatusPipe) close() {
	if p == nil {
		return
	}
	if p.w != nil {
		_ = p.w.Close()
		p.w = nil
	}
	if p.r != nil {
		_ = p.r.Close()
		p.r = nil
	}
}

var (
	laneNSOnce sync.Once
	laneNSErr  error
)

// laneNSUnavailable answers nil when this process can start a child in a new PID and mount
// namespace (CLONE_NEWPID | CLONE_NEWNS, never CLONE_NEWUSER), else why it cannot.
func laneNSUnavailable() error {
	laneNSOnce.Do(func() {
		self, err := os.Executable()
		if err != nil {
			laneNSErr = err
			return
		}
		cmd := exec.Command(self)
		cmd.Env = []string{"TILLR_TRIAGE_NS_PROBE=1"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID | syscall.CLONE_NEWNS}
		if err := cmd.Run(); err != nil {
			laneNSErr = fmt.Errorf("CLONE_NEWPID|CLONE_NEWNS unavailable: %w", err)
		}
	})
	return laneNSErr
}

// prepareLaneConfinementCmd rewrites cmd to re-exec this binary as PID 1 of a new PID and
// mount namespace. That process mounts a private /proc, applies the mounts, then supervises
// the real adapter: it forwards signals, reaps orphans and exits with the adapter's status.
// A non-nil reason means confinement is unavailable and cmd is unchanged.
func prepareLaneConfinementCmd(cmd *exec.Cmd, c LaneConfinement) (reason error, err error) {
	if e := laneNSUnavailable(); e != nil {
		return e, nil
	}
	target, args, dir := cmd.Path, cmd.Args[1:], cmd.Dir
	ok, err := prepareNSCmd(cmd, ReadOnlyMountConfig{
		TargetPath: target,
		TargetArgs: args,
		WorkDir:    dir,
		Mounts:     laneMountOps(c),
		NewPID:     true,
	})
	if err != nil {
		return nil, err
	}
	if !ok {
		return fmt.Errorf("namespace re-exec unavailable"), nil
	}
	return nil, nil
}

// superviseNSTarget runs as PID 1 of the new PID namespace.
func superviseNSTarget(path string, argv []string, env []string, dir string, statusFile *os.File) (int, error) {
	cmd := exec.Command(path, argv[1:]...)
	cmd.Args = argv
	cmd.Env, cmd.Dir = append(withoutEnv(env, "TILLR_CONFINED_PID_NS"), "TILLR_CONFINED_PID_NS=1"), dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	sigs := make(chan os.Signal, 16)
	signal.Notify(sigs)
	defer signal.Stop(sigs)
	chld := make(chan os.Signal, 1)
	signal.Notify(chld, syscall.SIGCHLD)
	defer signal.Stop(chld)
	if err := cmd.Start(); err != nil {
		if statusFile != nil {
			_, _ = fmt.Fprintf(statusFile, "err:%s\n", strings.ReplaceAll(err.Error(), "\n", " "))
		}
		return 127, err
	}
	targetPID := cmd.Process.Pid
	if statusFile != nil {
		_, _ = fmt.Fprintln(statusFile, "ok")
	}
	done := make(chan struct{})
	reaperDone := make(chan struct{})
	go func() {
		defer close(reaperDone)
		skipTarget := func(pid int) bool { return pid == targetPID }
		reapUnownedZombies(skipTarget)
		for {
			select {
			case <-chld:
				reapUnownedZombies(skipTarget)
			case s := <-sigs:
				if sig, ok := s.(syscall.Signal); ok && sig != syscall.SIGCHLD && sig != syscall.SIGURG && sig != syscall.SIGPIPE {
					_ = cmd.Process.Signal(sig)
				}
			case <-done:
				return
			}
		}
	}()
	err := cmd.Wait()
	close(done)
	<-reaperDone
	// Everything else in the namespace dies with PID 1; reap what is already a zombie.
	for {
		var ws syscall.WaitStatus
		if p, e := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil); p <= 0 || e != nil {
			break
		}
	}
	if err == nil {
		return 0, nil
	}
	if ee, ok := err.(*exec.ExitError); ok {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			sig := ws.Signal()
			if statusFile != nil {
				_, _ = fmt.Fprintf(statusFile, "sig:%d\n", int(sig))
			}
			return 128 + int(sig), nil
		}
		return ee.ExitCode(), nil
	}
	return 1, err
}
