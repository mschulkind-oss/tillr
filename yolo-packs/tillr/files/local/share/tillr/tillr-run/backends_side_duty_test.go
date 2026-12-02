package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiHarnessSideDutyFailures(t *testing.T) {
	dir := t.TempDir()
	sideDutyDir := filepath.Join(dir, "side-duties")
	// Point TILLR_HARNESS_RECORD_FILE at a directory so redirection fails (P5).
	badHarnessFile := filepath.Join(dir, "is-a-dir")
	if err := os.MkdirAll(badHarnessFile, 0o755); err != nil {
		t.Fatal(err)
	}
	// Point HOME at a file so mkdir -p "$HOME/.local/state/..." fails (P6).
	badHome := filepath.Join(dir, "home-file")
	if err := os.WriteFile(badHome, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Provide minimal credential dir? No, use PI_HARNESS_REBUILT=1 with a real file?
	// Simpler: source preflight.sh and pi-harness.sh and call pi_prepare_harness_env with
	// PI_HARNESS_REBUILT=0 for P5, and test record_side_duty_failure + mkdir check for P6/P16.
	preflight := filepath.Join("backends", "preflight.sh")
	piHarness := filepath.Join("backends", "pi", "pi-harness.sh")

	script := `set -eu
. "` + preflight + `"
PI_HARNESS_SOURCED=1
. "` + piHarness + `"
PI_HARNESS_REBUILT=0
PI_HARNESS_RECORD="test-pi"
pi_prepare_harness_env
`
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(),
		"TILLR_SIDE_DUTY_DIR="+sideDutyDir,
		"TILLR_HARNESS_RECORD_FILE="+badHarnessFile,
		"HOME="+badHome,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("pi_prepare_harness_env should keep running when harness-record fails: %v\n%s", err, out)
	}
	tsv, err := os.ReadFile(filepath.Join(sideDutyDir, "failures.tsv"))
	if err != nil {
		t.Fatalf("expected failures.tsv: %v (output: %s)", err, out)
	}
	if !strings.Contains(string(tsv), "harness-record\t") {
		t.Fatalf("failures.tsv = %q, want harness-record", string(tsv))
	}

	// Test P16 (shell-trace) via record_side_duty_failure when trace dir is unwritable.
	unwritableTrace := filepath.Join(dir, "trace-file")
	if err := os.WriteFile(unwritableTrace, []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	scriptTrace := `set -eu
. "` + preflight + `"
trace_dir="` + unwritableTrace + `"
if ! _trace_err=$(mkdir -p -- "$trace_dir" 2>&1); then
    record_side_duty_failure "shell-trace" "could not create trace dir $trace_dir: $_trace_err"
fi
`
	cmd2 := exec.Command("sh", "-c", scriptTrace)
	cmd2.Env = append(os.Environ(), "TILLR_SIDE_DUTY_DIR="+sideDutyDir)
	if out2, err := cmd2.CombinedOutput(); err != nil {
		t.Fatalf("shell-trace failure should not abort: %v\n%s", err, out2)
	}
	tsv2, err := os.ReadFile(filepath.Join(sideDutyDir, "failures.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tsv2), "shell-trace\t") {
		t.Fatalf("failures.tsv = %q, want shell-trace", string(tsv2))
	}
}
