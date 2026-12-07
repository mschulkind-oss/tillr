package cli

import (
	"bytes"
	"io"
	"os"
	"sync"

	"github.com/mschulkind-oss/tillr/record"
)

var runInProcessMu sync.Mutex

// PlaceFace exposes placeFace for contract tests.
func PlaceFace(args []string) (record.Envelope, int) {
	return placeFace(args)
}

// IdeaFace exposes ideaFace for contract tests.
func IdeaFace(args []string) (record.Envelope, int) {
	return ideaFace(args)
}

// VerdictRecordFace exposes verdictRecordFace for contract tests.
func VerdictRecordFace(args []string) (record.Envelope, int) {
	return verdictRecordFace(args)
}

// RunInProcess executes Run(args) in-process with stdout/stderr captured and
// BOARD_DB / XDG_STATE_HOME set for the duration of the call.
func RunInProcess(args []string, boardDB, xdgStateHome string) (int, []byte) {
	return RunInProcessWithIO(args, "", map[string]string{
		"BOARD_DB":       boardDB,
		"XDG_STATE_HOME": xdgStateHome,
	}, false)
}

// RunInProcessWithIO executes Run(args) in-process with optional stdin, env overrides,
// and combined stdout+stderr capture.
func RunInProcessWithIO(args []string, stdin string, env map[string]string, combineStderr bool) (int, []byte) {
	runInProcessMu.Lock()
	defer runInProcessMu.Unlock()

	type savedEnv struct {
		val string
		ok  bool
	}
	saved := make(map[string]savedEnv, len(env))
	for k, v := range env {
		old, ok := os.LookupEnv(k)
		saved[k] = savedEnv{old, ok}
		_ = os.Setenv(k, v)
	}
	defer func() {
		for k, s := range saved {
			if s.ok {
				_ = os.Setenv(k, s.val)
			} else {
				_ = os.Unsetenv(k)
			}
		}
	}()

	if stdin != "" {
		rIn, wIn, err := os.Pipe()
		if err != nil {
			panic(err)
		}
		oldStdin := os.Stdin
		os.Stdin = rIn
		go func() {
			_, _ = io.WriteString(wIn, stdin)
			_ = wIn.Close()
		}()
		defer func() {
			os.Stdin = oldStdin
			_ = rIn.Close()
		}()
	}

	rOut, wOut, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	oldStdout := os.Stdout
	os.Stdout = wOut

	oldStderr := os.Stderr
	var rErr, wErr *os.File
	var errDone chan struct{}
	if combineStderr {
		os.Stderr = wOut
	} else {
		rErr, wErr, err = os.Pipe()
		if err != nil {
			panic(err)
		}
		os.Stderr = wErr
		errDone = make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, rErr)
			close(errDone)
		}()
	}

	var outBuf bytes.Buffer
	outDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&outBuf, rOut)
		close(outDone)
	}()

	code := Run(args)

	_ = wOut.Close()
	os.Stdout = oldStdout
	os.Stderr = oldStderr
	<-outDone
	_ = rOut.Close()
	if !combineStderr {
		_ = wErr.Close()
		<-errDone
		_ = rErr.Close()
	}
	return code, outBuf.Bytes()
}
