//go:build !linux

package goaffected

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

// InvocationGuardFlag is the internal flag used to launch the invocation guard.
const InvocationGuardFlag = "--invocation-guard"

var (
	liveGuardsMu sync.Mutex
	liveGuards   = make(map[int]*os.File)
)

// SetChildSubreaper is a no-op on non-Linux platforms.
func SetChildSubreaper() {}

// InvocationGuardMain runs command with lifeline and signal monitoring on non-Linux platforms.
func InvocationGuardMain(lifelineFD int, command []string) int {
	if len(command) == 0 {
		return 2
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return 1
	}
	pgid := cmd.Process.Pid

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		sig := <-sigCh
		_ = procgroup.Signal(pgid, syscall.SIGKILL)
		if s, ok := sig.(syscall.Signal); ok {
			os.Exit(128 + int(s))
		}
		os.Exit(1)
	}()

	lifelineFile := os.NewFile(uintptr(lifelineFD), "lifeline")
	if lifelineFile != nil {
		go func() {
			buf := make([]byte, 4096)
			for {
				if _, err := lifelineFile.Read(buf); err != nil {
					break
				}
			}
			_ = procgroup.Signal(pgid, syscall.SIGKILL)
			os.Exit(1)
		}()
	}

	err := cmd.Wait()
	_ = procgroup.Signal(pgid, syscall.SIGKILL)
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 1
}

// StopLiveGuards sends SIGTERM to all currently running invocation-guard processes.
func StopLiveGuards() {
	liveGuardsMu.Lock()
	pids := make([]int, 0, len(liveGuards))
	for pid := range liveGuards {
		pids = append(pids, pid)
	}
	liveGuardsMu.Unlock()
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
}

// InstallSignalHandlers installs SIGTERM, SIGHUP, and SIGINT handlers that stop live guards.
func InstallSignalHandlers() {
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	go func() {
		sig := <-sigCh
		StopLiveGuards()
		if s, ok := sig.(syscall.Signal); ok {
			os.Exit(128 + int(s))
		}
		os.Exit(1)
	}()
}

// RunGuardedCommand runs cmd under the invocation guard, streaming stdout+stderr lines to onLine.
func RunGuardedCommand(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
	return RunGuardedCommandBounded(cmd, cwd, env, onLine, DefaultGuardOptions(""))
}

// RunGuardedCommandBounded runs cmd under the invocation guard with optional wall-clock
// and scratch-size bounds, streaming stdout+stderr lines to onLine.
func RunGuardedCommandBounded(cmd []string, cwd string, env []string, onLine func(string), opts GuardOptions) (int, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return 1, "", err
	}
	lifelineR, lifelineW, err := os.Pipe()
	if err != nil {
		return 1, "", err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = lifelineR.Close()
		_ = lifelineW.Close()
		return 1, "", err
	}

	var guardArgs []string
	if len(os.Args) > 1 && (os.Args[1] == "go-affected" || os.Args[1] == "goaffected") {
		guardArgs = append(guardArgs, os.Args[1])
	}
	guardArgs = append(guardArgs, InvocationGuardFlag, "3", "--")
	guardArgs = append(guardArgs, cmd...)

	proc := exec.Command(exe, guardArgs...)
	proc.Dir = cwd
	proc.Env = env
	proc.Stdout = outW
	proc.Stderr = outW
	proc.ExtraFiles = []*os.File{lifelineR}
	proc.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := proc.Start(); err != nil {
		_ = lifelineR.Close()
		_ = lifelineW.Close()
		_ = outR.Close()
		_ = outW.Close()
		return 1, "", err
	}
	_ = lifelineR.Close()
	_ = outW.Close()

	pid := proc.Process.Pid
	liveGuardsMu.Lock()
	liveGuards[pid] = lifelineW
	liveGuardsMu.Unlock()

	var closeLifelineOnce sync.Once
	closeLifeline := func() {
		closeLifelineOnce.Do(func() {
			_ = lifelineW.Close()
		})
	}

	defer func() {
		liveGuardsMu.Lock()
		delete(liveGuards, pid)
		liveGuardsMu.Unlock()
		closeLifeline()
	}()

	type readResult struct {
		output string
		err    error
	}
	readCh := make(chan readResult, 1)
	go func() {
		var chunks strings.Builder
		reader := bufio.NewReader(outR)
		for {
			line, rerr := reader.ReadString('\n')
			if len(line) > 0 {
				chunks.WriteString(line)
				if onLine != nil {
					onLine(line)
				}
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					readCh <- readResult{output: chunks.String(), err: rerr}
					return
				}
				break
			}
		}
		readCh <- readResult{output: chunks.String(), err: nil}
	}()

	var wallCh <-chan time.Time
	if opts.WallTimeout > 0 {
		wallTimer := time.NewTimer(opts.WallTimeout)
		defer wallTimer.Stop()
		wallCh = wallTimer.C
	}

	var scratchCh <-chan time.Time
	if opts.MaxScratchBytes > 0 && opts.ScratchDir != "" {
		poll := opts.ScratchPollInterval
		if poll <= 0 {
			poll = DefaultScratchPollInterval
		}
		scratchTicker := time.NewTicker(poll)
		defer scratchTicker.Stop()
		scratchCh = scratchTicker.C
	}

	// The guard process exiting ends the invocation. Its output pipe reaches EOF only
	// when every holder of the write end has closed it, so a process that escaped the
	// guard's cleanup would otherwise keep this call alive past the guard's exit.
	waitCh := make(chan error, 1)
	go func() { waitCh <- proc.Wait() }()

	var werr error
	var waited bool
	drainAfterExit := func() readResult {
		grace := time.NewTimer(guardDrainGrace)
		defer grace.Stop()
		select {
		case r := <-readCh:
			return r
		case <-grace.C:
			_ = outR.Close()
			r := <-readCh
			if errors.Is(r.err, os.ErrClosed) {
				r.err = nil
			}
			return r
		}
	}

	terminateGuard := func() readResult {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		closeLifeline()
		killTimer := time.NewTimer(10 * time.Second)
		defer killTimer.Stop()
		select {
		case r := <-readCh:
			return r
		case werr = <-waitCh:
			waited = true
			return drainAfterExit()
		case <-killTimer.C:
			_ = procgroup.Kill(pid)
			select {
			case r := <-readCh:
				return r
			case werr = <-waitCh:
				waited = true
				return drainAfterExit()
			}
		}
	}

	var boundReason string
	var res readResult
waitLoop:
	for {
		select {
		case res = <-readCh:
			break waitLoop
		case werr = <-waitCh:
			waited = true
			res = drainAfterExit()
			break waitLoop
		case <-wallCh:
			boundReason = fmt.Sprintf("go-affected: invocation wall-clock limit (%s) exceeded\n", opts.WallTimeout)
			res = terminateGuard()
			break waitLoop
		case <-scratchCh:
			if size := dirSizeBytes(opts.ScratchDir); size > opts.MaxScratchBytes {
				boundReason = fmt.Sprintf("go-affected: invocation scratch size limit (%d bytes) exceeded (%d bytes in %s)\n", opts.MaxScratchBytes, size, opts.ScratchDir)
				res = terminateGuard()
				break waitLoop
			}
		}
	}

	_ = outR.Close()
	if !waited {
		werr = <-waitCh
	}

	output := res.output
	if boundReason != "" {
		if output != "" && !strings.HasSuffix(output, "\n") {
			output += "\n"
		}
		output += boundReason
		if onLine != nil {
			onLine(boundReason)
		}
		return 1, output, nil
	}

	if res.err != nil {
		return 1, output, res.err
	}
	if werr == nil {
		return 0, output, nil
	}
	var exitErr *exec.ExitError
	if errors.As(werr, &exitErr) {
		return exitErr.ExitCode(), output, nil
	}
	return 1, output, werr
}
