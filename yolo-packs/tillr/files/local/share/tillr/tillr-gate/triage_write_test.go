package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGateTriageWriteFailureExitsNonzero(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command []string
		wantErr string
	}{
		{name: "program could not start", command: []string{filepath.Join(t.TempDir(), "missing-gate")}, wantErr: "could not be started"},
		{name: "program ran", command: []string{"true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			logs := t.TempDir()
			checkID := "gate:" + filepath.Base(tc.command[0])
			triagePath := filepath.Join(logs, triageName(logName(0, checkID)))
			if err := os.Mkdir(triagePath, 0o755); err != nil {
				t.Fatal(err)
			}

			out := runGateProgram(GateProgram{Command: tc.command}, root, logs)
			if out.check.Result != ResultError {
				t.Fatalf("result = %q, want %q", out.check.Result, ResultError)
			}
			if out.check.LogRef != "" {
				t.Fatalf("log ref = %q, want cleared", out.check.LogRef)
			}
			if out.failure == nil || exitCode(out.failure) == 0 {
				t.Fatalf("failure = %v, want nonzero exit", out.failure)
			}
			if !strings.Contains(out.failure.Error(), "writing the gate program's triage") {
				t.Fatalf("failure %q does not name the triage write", out.failure)
			}
			if tc.wantErr != "" && !strings.Contains(out.failure.Error(), tc.wantErr) {
				t.Fatalf("failure %q does not preserve %q", out.failure, tc.wantErr)
			}
		})
	}
}
