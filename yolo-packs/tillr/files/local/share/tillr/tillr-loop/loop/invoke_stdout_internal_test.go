package loop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A step whose run succeeds but whose stdout file fails to close has not produced its
// record: invoke answers an external failure with that close error, not a pass.
func TestInvokeReportsStdoutCloseFailureAfterSuccessfulRun(t *testing.T) {
	closeErr := errors.New("disk refused the flush")
	closeStepOutput = func(f *os.File) error {
		_ = f.Close()
		return closeErr
	}
	t.Cleanup(func() { closeStepOutput = func(f *os.File) error { return f.Close() } })

	out := filepath.Join(t.TempDir(), "record.json")
	code, err := invoke(context.Background(), Step{Argv: []string{"/bin/sh", "-c", "echo ok"}, Cwd: t.TempDir(), Stdout: out}, nil, nil, nil)
	if !errors.Is(err, closeErr) {
		t.Fatalf("invoke error = %v, want the close error", err)
	}
	if code != ExitExternal {
		t.Fatalf("invoke code = %d, want ExitExternal %d", code, ExitExternal)
	}
}

// A step that fails keeps its own exit code even when its stdout also fails to close: the
// run's outcome is the answer, the close error is not allowed to hide it.
func TestInvokeKeepsRunExitCodeOverStdoutCloseFailure(t *testing.T) {
	closeStepOutput = func(f *os.File) error {
		_ = f.Close()
		return errors.New("disk refused the flush")
	}
	t.Cleanup(func() { closeStepOutput = func(f *os.File) error { return f.Close() } })

	out := filepath.Join(t.TempDir(), "record.json")
	code, err := invoke(context.Background(), Step{Argv: []string{"/bin/sh", "-c", "exit 3"}, Cwd: t.TempDir(), Stdout: out}, nil, nil, nil)
	if err != nil {
		t.Fatalf("invoke error = %v, want nil for a run that exited", err)
	}
	if code != 3 {
		t.Fatalf("invoke code = %d, want the run's exit 3", code)
	}
}

// Without a close failure a successful step writes its stdout to the file and passes.
func TestInvokeWritesStdoutFileOnSuccess(t *testing.T) {
	out := filepath.Join(t.TempDir(), "record.json")
	var stderr bytes.Buffer
	code, err := invoke(context.Background(), Step{Argv: []string{"/bin/sh", "-c", "echo ok"}, Cwd: t.TempDir(), Stdout: out}, nil, nil, &stderr)
	if err != nil || code != ExitPass {
		t.Fatalf("invoke = (%d, %v), want (ExitPass, nil)", code, err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != "ok" {
		t.Fatalf("stdout file = %q, want ok", data)
	}
}
