package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/internal/testfixture"
	"github.com/mschulkind-oss/tillr/tools/statemap/verify"
)

var (
	statemapBinOnce sync.Once
	statemapBinPath string
	statemapBinErr  error
)

var statemapBinDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if statemapBinDir != "" {
		_ = os.RemoveAll(statemapBinDir)
	}
	os.Exit(code)
}

func buildStatemapBinary(t *testing.T) string {
	t.Helper()
	statemapBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "statemap-e2e-bin-*")
		if err != nil {
			statemapBinErr = err
			return
		}
		statemapBinDir = dir
		binPath := filepath.Join(dir, "statemap")
		cmd := exec.Command("go", "build", "-o", binPath, ".")
		if out, err := cmd.CombinedOutput(); err != nil {
			statemapBinErr = &exec.ExitError{}
			_ = os.RemoveAll(dir)
			statemapBinErr = os.ErrInvalid
			if out != nil {
				statemapBinErr = err
			}
			return
		}
		statemapBinPath = binPath
	})
	if statemapBinErr != nil {
		t.Fatalf("go build statemap: %v", statemapBinErr)
	}
	return statemapBinPath
}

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

	storageSpec := filepath.Join(t.TempDir(), "hold.sm")
	if err := os.WriteFile(storageSpec, []byte(`machine hold
  package item
  storage
    table holds
    id_column hold_id
    state_column state
    generation_column generation

state active initial
state cleared terminal

event clear
from active on clear -> cleared
`), 0o644); err != nil {
		t.Fatal(err)
	}
	sqlPath := filepath.Join(t.TempDir(), "hold.sql")
	out.Reset()
	errOut.Reset()
	if code := run([]string{"gen", "--sql", storageSpec, "--out", sqlPath}, &out, &errOut); code != 0 {
		t.Fatalf("gen --sql exited %d: %s", code, errOut.String())
	}
	if code := run([]string{"gen", "--sql", storageSpec, "--out", sqlPath, "--check"}, &out, &errOut); code != 0 {
		t.Fatalf("gen --sql --check exited %d: %s", code, errOut.String())
	}
	if err := os.WriteFile(sqlPath, []byte("-- drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run([]string{"gen", "--sql", storageSpec, "--out", sqlPath, "--check"}, &out, &errOut); code != 1 {
		t.Fatalf("gen --sql --check on drifted file exited %d, want 1", code)
	}
}

func TestEndToEndExternalProject(t *testing.T) {
	t.Parallel()

	binPath := buildStatemapBinary(t)

	projectDir := t.TempDir()

	runInProject := func(args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(binPath, args...)
		cmd.Dir = projectDir
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			return stdout.String(), stderr.String(), 0
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			return stdout.String(), stderr.String(), exitErr.ExitCode()
		}
		t.Fatalf("exec %v: %v", args, err)
		return "", "", -1
	}

	// Initialize a standalone Git repository.
	if out, err := exec.Command("git", "init", "-q", projectDir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(projectDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeFile("go.mod", "module example.com/externalproj\n\ngo 1.24\n")
	writeFile("internal/order/order.sm", `machine order_lifecycle
  package order
  rationale: Standalone external project order state machine.

state created initial
state paid wait owner=payments timeout=10m escalate=cancelled
state shipped terminal
state cancelled terminal

event pay
  input  { OrderID string }
  output { Receipt string }

event ship
  input  { OrderID string }
  output { Tracking string }

subsystem checkout
  from created on pay -> paid
    guard  HasValidPayment
    effect CapturePayment
    actor  payments

  from paid on ship -> shipped
    effect DispatchOrder
    actor  warehouse
`)
	writeFile(".statemap.json", `{
  "specs": [
    {
      "spec": "internal/order/order.sm",
      "md": "docs/order-states.md",
      "go": "internal/order/order_transitions.go",
      "pkg": "order"
    }
  ]
}
`)

	// 1. statemap check
	if _, stderr, code := runInProject("check", "internal/order/order.sm"); code != 0 {
		t.Fatalf("statemap check failed (code %d): %s", code, stderr)
	}

	// 2. statemap export --md + --check
	if _, stderr, code := runInProject("export", "--md", "internal/order/order.sm", "--out", "docs/order-states.md"); code != 0 {
		t.Fatalf("statemap export failed (code %d): %s", code, stderr)
	}
	if _, stderr, code := runInProject("export", "--md", "internal/order/order.sm", "--out", "docs/order-states.md", "--check"); code != 0 {
		t.Fatalf("statemap export --check failed (code %d): %s", code, stderr)
	}

	// 3. statemap gen --go + --check
	if _, stderr, code := runInProject("gen", "--go", "internal/order/order.sm", "--pkg", "order", "--out", "internal/order/order_transitions.go"); code != 0 {
		t.Fatalf("statemap gen failed (code %d): %s", code, stderr)
	}
	if _, stderr, code := runInProject("gen", "--go", "internal/order/order.sm", "--pkg", "order", "--out", "internal/order/order_transitions.go", "--check"); code != 0 {
		t.Fatalf("statemap gen --check failed (code %d): %s", code, stderr)
	}

	// Track all files in git and run repo-level verify.
	if out, err := exec.Command("git", "-C", projectDir, "add", ".").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if _, stderr, code := runInProject("verify", "--root", "."); code != 0 {
		t.Fatalf("statemap verify failed (code %d): %s", code, stderr)
	}

	stdout, stderr, code := runInProject("verify", "--root", ".", "--json")
	if code != 0 {
		t.Fatalf("statemap verify --json failed (code %d): %s", code, stderr)
	}
	var vres verify.Result
	if err := json.Unmarshal([]byte(stdout), &vres); err != nil {
		t.Fatalf("invalid verify JSON: %v\n%s", err, stdout)
	}
	if !vres.OK || len(vres.Specs) != 1 || vres.Specs[0] != "internal/order/order.sm" {
		t.Fatalf("unexpected verify result: %+v", vres)
	}

	// 4. Verify Markdown drift detection at both file and repo level.
	origMD, err := os.ReadFile(filepath.Join(projectDir, "docs/order-states.md"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile("docs/order-states.md", "# drifted\n")
	if _, _, code := runInProject("export", "--md", "internal/order/order.sm", "--out", "docs/order-states.md", "--check"); code != 1 {
		t.Fatalf("expected export --check exit 1 on drifted doc, got %d", code)
	}
	if _, stderr, code := runInProject("verify", "--root", "."); code != 1 || !strings.Contains(stderr, "docs/order-states.md") {
		t.Fatalf("expected verify exit 1 naming docs/order-states.md, got code=%d stderr=%q", code, stderr)
	}
	writeFile("docs/order-states.md", string(origMD))

	// 5. Verify Go drift detection at both file and repo level.
	writeFile("internal/order/order_transitions.go", "// drifted\npackage order\n")
	if _, _, code := runInProject("gen", "--go", "internal/order/order.sm", "--pkg", "order", "--out", "internal/order/order_transitions.go", "--check"); code != 1 {
		t.Fatalf("expected gen --check exit 1 on drifted Go file, got %d", code)
	}
	if _, stderr, code := runInProject("verify", "--root", "."); code != 1 || !strings.Contains(stderr, "internal/order/order_transitions.go") {
		t.Fatalf("expected verify exit 1 naming internal/order/order_transitions.go, got code=%d stderr=%q", code, stderr)
	}
}

func TestCLIGenPrefixAndExportJSON(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "alert.sm")
	if err := os.WriteFile(specPath, []byte(cliValidSpec), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. statemap gen --go --prefix Lead --out + --check (matching & drifted).
	goPath := filepath.Join(dir, "zz_lead_transitions.go")
	var out, errOut bytes.Buffer
	if code := run([]string{"gen", "--go", "--prefix", "Lead", specPath, "--pkg", "charter", "--out", goPath}, &out, &errOut); code != 0 {
		t.Fatalf("gen --go --prefix exited %d: %s", code, errOut.String())
	}
	goBytes, err := os.ReadFile(goPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(goBytes), "func LeadStep(") || !strings.Contains(string(goBytes), "type LeadState string") {
		t.Fatalf("prefixed Go output missing Lead symbols:\n%s", string(goBytes))
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"gen", "--go", "--prefix", "Lead", specPath, "--pkg", "charter", "--out", goPath, "--check"}, &out, &errOut); code != 0 {
		t.Fatalf("gen --go --prefix --check exited %d: %s", code, errOut.String())
	}
	if err := os.WriteFile(goPath, []byte("// drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"gen", "--go", "--prefix", "Lead", specPath, "--pkg", "charter", "--out", goPath, "--check"}, &out, &errOut); code != 1 {
		t.Fatalf("gen --go --prefix --check on drifted file exited %d, want 1", code)
	}

	// 2. statemap gen --sql --prefix Lead exits 2.
	out.Reset()
	errOut.Reset()
	if code := run([]string{"gen", "--sql", "--prefix", "Lead", specPath}, &out, &errOut); code != 2 {
		t.Fatalf("gen --sql --prefix exited %d, want 2 (stderr=%q)", code, errOut.String())
	}

	// 3. statemap export --json to stdout, --out, and --check (matching & drifted).
	out.Reset()
	errOut.Reset()
	if code := run([]string{"export", "--json", specPath}, &out, &errOut); code != 0 {
		t.Fatalf("export --json stdout exited %d: %s", code, errOut.String())
	}
	var doc export.JSONMachine
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("invalid JSON from export --json: %v\n%s", err, out.String())
	}
	if doc.SchemaVersion != 1 || doc.Name != "alert_triage" || len(doc.States) != 4 {
		t.Fatalf("unexpected exported JSON AST: %+v", doc)
	}

	jsonPath := filepath.Join(dir, "alert.ast.json")
	out.Reset()
	errOut.Reset()
	if code := run([]string{"export", "--json", specPath, "--out", jsonPath}, &out, &errOut); code != 0 {
		t.Fatalf("export --json --out exited %d: %s", code, errOut.String())
	}
	if code := run([]string{"export", "--json", specPath, "--out", jsonPath, "--check"}, &out, &errOut); code != 0 {
		t.Fatalf("export --json --check exited %d: %s", code, errOut.String())
	}
	if err := os.WriteFile(jsonPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run([]string{"export", "--json", specPath, "--out", jsonPath, "--check"}, &out, &errOut); code != 1 {
		t.Fatalf("export --json --check on drifted file exited %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "drift detected") {
		t.Fatalf("expected drift message, got %q", errOut.String())
	}

	// 4. Flag error cases for export.
	cases := []struct {
		name string
		args []string
	}{
		{"both md and json", []string{"export", "--md", "--json", specPath}},
		{"neither md nor json", []string{"export", specPath}},
		{"json with template", []string{"export", "--json", "--template", "foo.tmpl", specPath}},
		{"json check without out", []string{"export", "--json", "--check", specPath}},
	}
	for _, tc := range cases {
		out.Reset()
		errOut.Reset()
		if code := run(tc.args, &out, &errOut); code != 2 {
			t.Errorf("%s: exited %d, want 2 (stderr=%q)", tc.name, code, errOut.String())
		}
	}
}

func TestCLILiveness(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "poll.sm")
	if err := os.WriteFile(path, []byte(testfixture.ProseWitness), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"check", path}, {"verify", root}} {
		var out, stderr bytes.Buffer
		if code := run(args, &out, &stderr); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, stderr.String())
		}
		if code := run(append(args, "--liveness", "--json"), &out, &stderr); code != 1 || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), "SM010") || stderr.Len() != 0 {
			t.Errorf("%v strict: exit %d: %s %s", args, code, out.String(), stderr.String())
		}
	}
}

func TestHoldLifecycleLivenessRejectsMissingAssuredExit(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(root, ".statemap.json")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Skip("the standalone statemap pack does not ship the tillr repository specs")
		}
		root = parent
	}
	path := filepath.Join(root, "tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	var out, stderr bytes.Buffer
	if code := run([]string{"check", "--liveness", path}, &out, &stderr); code != 0 {
		t.Fatalf("unmodified spec exited %d: %s", code, stderr.String())
	}

	remove := func(state, event, target, rule string, otherHeaders ...string) {
		t.Helper()
		t.Run(state+"/"+event+"/"+target, func(t *testing.T) {
			mutant := source
			for _, header := range append([]string{"  from " + state + " on " + event + " -> " + target + "\n"}, otherHeaders...) {
				if strings.Count(mutant, header) != 1 {
					t.Fatalf("transition header %q not found uniquely", header)
				}
				before, after, _ := strings.Cut(mutant, header)
				_, rest, _ := strings.Cut(after, "\n\n") // The final block may end at EOF.
				mutant = before + rest
			}
			path := filepath.Join(t.TempDir(), "hold-lifecycle.sm")
			if err := os.WriteFile(path, []byte(mutant), 0o644); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			if code := run([]string{"check", "--liveness", "--json", path}, &out, &stderr); code != 1 {
				t.Fatalf("mutant exited %d, want 1: %s %s", code, out.String(), stderr.String())
			}
			var result check.Result
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatalf("invalid diagnostics: %v: %s", err, out.String())
			}
			for _, d := range result.Diagnostics {
				if d.Rule == rule && strings.Contains(d.Message, `state "`+state+`"`) {
					return
				}
			}
			t.Fatalf("findings = %+v, want %s for %s", result.Diagnostics, rule, state)
		})
	}
	for _, state := range []string{"transient_fault_held", "candidate_fault_held", "triage_fault_held", "stale_base_fault_held", "non_retryable_fault_held"} {
		remove(state, "admit_investigation", "investigating", check.RuleFaultRecovery)
		remove(state, "admit_investigation", state, check.RuleFaultRecovery)
	}
	remove("retry_refused", "withdraw_refused_retry", "unheld", check.RuleFaultRecovery)
	remove("investigating", "settle_investigation", "cleared", check.RuleClosedCycle,
		"  from investigating on settle_typed_recovery -> cleared\n",
		"  from investigating on settle_typed_recovery -> recovery_exhausted\n",
	)
}
