package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
)

const cliValidSpec = `
machine alert_triage
  rationale:
    Alert triage state machine.

state eligible initial
state claimed wait owner=seat:triage timeout=15m escalate=escalated
state settled terminal
state escalated terminal

event claim
  input  { AlertID string }
  output { Slot string }

event finish
  input  { AlertID string }

subsystem triage
  from eligible on claim -> claimed
    guard  CanClaim
    effect DoClaim
    actor  seat:triage
    code   "dispatchAlertTriage in alert_triage.go"

  from claimed on finish -> settled
    guard  IsSettled
    actor  drain

  from claimed on finish -> escalated
    guard  IsFailed
    actor  whale
`

const cliInvalidSpec = `
machine broken
state a initial
state stuck
event go
from a on go -> stuck
`

func TestCLICheckExportAndGen(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.sm")
	invalidPath := filepath.Join(dir, "invalid.sm")
	if err := os.WriteFile(validPath, []byte(cliValidSpec), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(invalidPath, []byte(cliInvalidSpec), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. check valid -> exit 0
	var out, errOut bytes.Buffer
	if code := run([]string{"check", validPath}, &out, &errOut); code != 0 {
		t.Fatalf("check valid exited %d: %s", code, errOut.String())
	}

	// 2. check invalid with --json after positional arg -> exit 1 + valid JSON
	out.Reset()
	errOut.Reset()
	if code := run([]string{"check", invalidPath, "--json"}, &out, &errOut); code != 1 {
		t.Fatalf("check invalid exited %d, want 1", code)
	}
	var res check.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
	}
	if res.OK || len(res.Diagnostics) == 0 {
		t.Fatalf("expected diagnostics in JSON result, got %+v", res)
	}

	// 3. export --md --out + --check
	mdPath := filepath.Join(dir, "transitions.md")
	out.Reset()
	errOut.Reset()
	if code := run([]string{"export", "--md", validPath, "--out", mdPath}, &out, &errOut); code != 0 {
		t.Fatalf("export --md exited %d: %s", code, errOut.String())
	}
	if code := run([]string{"export", "--md", validPath, "--out", mdPath, "--check"}, &out, &errOut); code != 0 {
		t.Fatalf("export --check exited %d: %s", code, errOut.String())
	}
	// Mutate doc and verify --check catches drift.
	if err := os.WriteFile(mdPath, []byte("drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run([]string{"export", "--md", validPath, "--out", mdPath, "--check"}, &out, &errOut); code != 1 {
		t.Fatalf("export --check on drifted file exited %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "drift detected") {
		t.Fatalf("expected drift hint, got %q", errOut.String())
	}

	// 4. gen --go --pkg --out + --check
	goPath := filepath.Join(dir, "zz_generated_transitions.go")
	out.Reset()
	errOut.Reset()
	if code := run([]string{"gen", "--go", validPath, "--pkg", "alertrouting", "--out", goPath}, &out, &errOut); code != 0 {
		t.Fatalf("gen --go exited %d: %s", code, errOut.String())
	}
	if code := run([]string{"gen", "--go", validPath, "--pkg", "alertrouting", "--out", goPath, "--check"}, &out, &errOut); code != 0 {
		t.Fatalf("gen --check exited %d: %s", code, errOut.String())
	}
	if err := os.WriteFile(goPath, []byte("// stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run([]string{"gen", "--go", validPath, "--pkg", "alertrouting", "--out", goPath, "--check"}, &out, &errOut); code != 1 {
		t.Fatalf("gen --check on drifted file exited %d, want 1", code)
	}
}
