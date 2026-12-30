package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/codegen"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/internal/testfixture"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

const validSampleSpec = `machine sample_flow
  package sampleflow
  rationale: Minimal valid state machine for gate drift tests.

state idle initial
  rationale: Waiting to start.

state done terminal
  rationale: Completed.

event start
  input  { ID string }
  output { OK bool }

subsystem main_flow
  rationale: Basic lifecycle.

  from idle on start -> done
    effect HandleStart
    actor  worker
    code   "HandleStart in pkg/sample.go"
`

func initTempRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command("git", "init", "-q", root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return root
}

func trackFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", root, "add", rel)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add %s: %v: %s", rel, err, out)
	}
}

func writeValidFixture(t *testing.T, root string) (specRel, goRel, mdRel string) {
	t.Helper()
	specRel = "tools/sample/sample-flow.sm"
	goRel = "tools/sample/zz_generated_transitions.go"
	mdRel = "docs/reference/sample-flow-transitions.md"

	trackFile(t, root, specRel, validSampleSpec)
	m, err := spec.ParseFile(filepath.Join(root, filepath.FromSlash(specRel)))
	if err != nil {
		t.Fatalf("parse fixture spec: %v", err)
	}
	goBytes, err := codegen.GenerateGo(m, codegen.Options{Package: m.Package})
	if err != nil {
		t.Fatalf("generate Go fixture: %v", err)
	}
	mdBytes, err := export.RenderMarkdown(m, export.Options{})
	if err != nil {
		t.Fatalf("render Markdown fixture: %v", err)
	}
	trackFile(t, root, goRel, string(goBytes))
	trackFile(t, root, mdRel, string(mdBytes))
	return specRel, goRel, mdRel
}

func TestRepoCheckPassesWhenCleanAndSkipsExcluded(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	writeValidFixture(t, root)

	// A mirrored copy inside an excluded prefix should be ignored by statemap discovery.
	trackFile(t, root, "mirrors/sample/broken.sm", "machine broken\nstate dead initial\n")

	var stdout, stderr bytes.Buffer
	code := run([]string{"--exclude", "mirrors/", root}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d: stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestRepoCheckWithManifestConfig(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)

	specRel := "specs/order.sm"
	goRel := "pkg/order/order_transitions.go"
	mdRel := "docs/order-states.md"

	trackFile(t, root, specRel, validSampleSpec)
	m, err := spec.ParseFile(filepath.Join(root, filepath.FromSlash(specRel)))
	if err != nil {
		t.Fatalf("parse fixture spec: %v", err)
	}
	goBytes, err := codegen.GenerateGo(m, codegen.Options{Package: "order"})
	if err != nil {
		t.Fatalf("generate Go fixture: %v", err)
	}
	mdBytes, err := export.RenderMarkdown(m, export.Options{})
	if err != nil {
		t.Fatalf("render Markdown fixture: %v", err)
	}
	trackFile(t, root, goRel, string(goBytes))
	trackFile(t, root, mdRel, string(mdBytes))

	manifest := `{
  "specs": [
    {
      "spec": "specs/order.sm",
      "md": "docs/order-states.md",
      "go": "pkg/order/order_transitions.go",
      "pkg": "order"
    }
  ]
}`
	trackFile(t, root, ".statemap.json", manifest)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--root", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("expected exit 0 with .statemap.json, got %d: stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// Drift the custom Go file and verify it is caught.
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(goRel)), []byte("// drifted\npackage order\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"--root", root}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), goRel) {
		t.Fatalf("expected exit 1 naming %s, got code=%d stdout=%q stderr=%q", goRel, code, stdout.String(), stderr.String())
	}
}

func TestRepoCheckCatchesSpecDefects(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	badSpec := `machine bad_flow
  package badflow
  rationale: Dead-end non-terminal state triggers SM001.

state stuck initial
  rationale: No outgoing edge and not terminal.
`
	trackFile(t, root, "tools/bad/bad-flow.sm", badSpec)

	var stdout, stderr bytes.Buffer
	code := run([]string{root}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), "SM001") {
		t.Fatalf("expected exit 1 with SM001, got code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestRepoCheckCatchesGoAndMarkdownDrift(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	_, goRel, mdRel := writeValidFixture(t, root)

	// Drift the generated Go file.
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(goRel)), []byte("// drifted\npackage sampleflow\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{root}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), goRel) {
		t.Fatalf("expected exit 1 naming %s, got code=%d stdout=%q stderr=%q", goRel, code, stdout.String(), stderr.String())
	}

	// Restore Go file and drift the exported Markdown file.
	writeValidFixture(t, root)
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(mdRel)), []byte("# drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{root}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), mdRel) {
		t.Fatalf("expected exit 1 naming %s, got code=%d stdout=%q stderr=%q", mdRel, code, stdout.String(), stderr.String())
	}

	// Remove the exported Markdown file entirely.
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(mdRel))); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{root}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), mdRel) {
		t.Fatalf("expected exit 1 for missing %s, got code=%d stdout=%q stderr=%q", mdRel, code, stdout.String(), stderr.String())
	}
}

func TestRepoCheckLiveness(t *testing.T) {
	root := initTempRepo(t)
	trackFile(t, root, "poll.sm", testfixture.ProseWitness)
	var out, stderr bytes.Buffer
	if code := run([]string{root}, &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), stderr.String())
	}
	if code := run([]string{"--liveness", root, "--json"}, &out, &stderr); code != 1 || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), "SM010") || stderr.Len() != 0 {
		t.Errorf("strict: exit %d: %s %s", code, out.String(), stderr.String())
	}
}

func TestRepoCheckLiveConsumersIndependentOfLiveness(t *testing.T) {
	root := initTempRepo(t)
	trackFile(t, root, "flow.sm", validSampleSpec)
	trackFile(t, root, ".statemap.json", `{"specs":[{"spec":"flow.sm","skip_go":true,"live_consumers":{"commands":["."]}}]}`)
	trackFile(t, root, "go.mod", "module example.com/consumer\n\ngo 1.24\n")
	trackFile(t, root, "main.go", "package main\nfunc main() {}\n")
	var out, stderr bytes.Buffer
	if code := run([]string{root}, &out, &stderr); code != 0 {
		t.Fatalf("without flag: exit %d: %s %s", code, out.String(), stderr.String())
	}
	if code := run([]string{root, "--live-consumers", "--json"}, &out, &stderr); code != 1 || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), "state idle on event start") || !strings.Contains(out.String(), "missing live production consumer") || stderr.Len() != 0 {
		t.Fatalf("with flag: exit %d: %s %s", code, out.String(), stderr.String())
	}
}

func TestRunRecoveryLivenessRejectsMissingAssuredExit(t *testing.T) {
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
	data, err := os.ReadFile(filepath.Join(root, "tools/tillr-drain/internal/runrecovery/run-recovery.sm"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	assertCheck := func(source, want string) {
		t.Helper()
		machine, err := spec.ParseString("run-recovery.sm", source)
		if err != nil {
			t.Fatal(err)
		}
		findings := check.CheckWithOptions(machine, check.Options{Liveness: true}).Diagnostics
		if want == "" && len(findings) == 0 {
			return
		}
		for _, finding := range findings {
			if want != "" && finding.Rule == "SM012" && strings.Contains(finding.Message, want) {
				return
			}
		}
		t.Fatalf("liveness findings = %+v, want %q", findings, want)
	}
	assertCheck(source, "")
	for _, state := range []string{"run_link_missing_held", "run_unjudged_held", "repeating_call_held"} {
		t.Run(state, func(t *testing.T) {
			edge := "  from " + state + " on admit_investigation -> investigating\n    guard InvestigationCommitted\n    actor drain\n    admission committed\n\n"
			if strings.Count(source, edge) != 1 {
				t.Fatal("assured exit not found uniquely")
			}
			assertCheck(strings.Replace(source, edge, "", 1), state)
		})
	}
	t.Run("escalate_whale", func(t *testing.T) {
		mutant := source
		for _, edge := range []string{
			"  from escalate_whale on admit_breaker_repair -> breaker_repair_awaiting\n    actor drain\n\n",
			"  from escalate_whale on refuse_breaker_retry -> breaker_retry_exhausted\n    actor drain\n\n",
		} {
			if strings.Count(mutant, edge) != 1 {
				t.Fatalf("assured exit not found uniquely: %s", edge)
			}
			mutant = strings.Replace(mutant, edge, "", 1)
		}
		assertCheck(mutant, "escalate_whale")
	})
}
