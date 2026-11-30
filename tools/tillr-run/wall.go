package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
)

// wallExpired is the exit status of a program the wall ended, matching GNU timeout.
const wallExpired = 124

// wallGrace is how long the group has to leave after the first SIGTERM before SIGKILL.
const wallGrace = 2 * time.Second

// wallFace runs `<seconds> -- <program> [args...]` in its own process group. A positive
// wall ends the whole group when it expires and answers 124; any other wall, and any
// program that finishes in time, answers the program's own status.
func wallFace(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, "usage: tillr-run wall <seconds> -- <program> [args...]")
		return 0
	}
	if len(args) < 3 || args[1] != "--" {
		fmt.Fprintln(stderr, "tillr-run wall: usage: wall <seconds> -- <program> [args...]")
		return 2
	}
	seconds, err := strconv.Atoi(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "tillr-run wall: seconds must be a whole number, got %q\n", args[0])
		return 2
	}
	cmd := exec.Command(args[2], args[3:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "tillr-run wall: %v\n", err)
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return 127
		}
		return 126
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var deadline <-chan time.Time
	if seconds > 0 {
		timer := time.NewTimer(time.Duration(seconds) * time.Second)
		defer timer.Stop()
		deadline = timer.C
	}
	expired := false
	var grace <-chan time.Time
	for {
		select {
		case err := <-done:
			_ = procgroup.Kill(pgid) // Stragglers of the group do not outlive the wall.
			if expired {
				return wallExpired
			}
			return waitStatus(cmd, err)
		case <-deadline:
			deadline, expired = nil, true
			_ = procgroup.Signal(pgid, syscall.SIGTERM)
			grace = time.After(wallGrace)
		case <-grace:
			_ = procgroup.Kill(pgid)
		case sig := <-sigs:
			_ = procgroup.Signal(pgid, sig.(syscall.Signal))
		}
	}
}

// waitStatus is the shell's reading of how the program ended.
func waitStatus(cmd *exec.Cmd, err error) int {
	if err == nil {
		return 0
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	if code := cmd.ProcessState.ExitCode(); code >= 0 {
		return code
	}
	return 1
}
