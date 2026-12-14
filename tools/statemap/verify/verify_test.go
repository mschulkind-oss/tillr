package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/codegen"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

const nonGoSampleSpec = `machine job_queue
  rationale: Non-Go state machine without package directive.

state pending initial
state done terminal

event finish

subsystem jobs
  from pending on finish -> done
    actor worker
`

const goSampleSpec = `machine order_flow
  package orderflow
  rationale: Sample Go state machine.

state created initial
state shipped terminal

event ship
  input  { OrderID string }
  output { Tracking string }

subsystem shipping
  from created on ship -> shipped
    effect ShipOrder
    actor  warehouse
`

func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunNonGitNonGoDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "specs/job_queue.sm", nonGoSampleSpec)

	// Without docs/reference or package directive, verify succeeds on spec check alone.
	res, err := Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK || len(res.Specs) != 1 || res.Specs[0] != "specs/job_queue.sm" {
		t.Fatalf("unexpected result: %+v", res)
	}

	// With --md-dir, missing Markdown export is caught as drift.
	res, err = Run(Options{Root: root, MDDir: "docs/states"})
	if err != nil {
		t.Fatalf("Run with MDDir: %v", err)
	}
	if res.OK || len(res.Findings) != 1 || res.Findings[0].Target != "docs/states/job_queue.md" {
		t.Fatalf("expected drift for docs/states/job_queue.md, got %+v", res)
	}

	// Render and write the Markdown file; verify now passes.
	m, err := spec.ParseFile(filepath.Join(root, "specs/job_queue.sm"))
	if err != nil {
		t.Fatal(err)
	}
	mdBytes, err := export.RenderMarkdown(m, export.Options{})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, root, "docs/states/job_queue.md", string(mdBytes))

	res, err = Run(Options{Root: root, MDDir: "docs/states"})
	if err != nil {
		t.Fatalf("Run after writing md: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected OK=true, got %+v", res)
	}
}

func TestRunWithManifestAndExclude(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "pkg/order/order.sm", goSampleSpec)
	writeTestFile(t, root, "ignored/broken.sm", "machine broken\nstate stuck initial\n")

	m, err := spec.ParseFile(filepath.Join(root, "pkg/order/order.sm"))
	if err != nil {
		t.Fatal(err)
	}
	goBytes, err := codegen.GenerateGo(m, codegen.Options{Package: "orderflow"})
	if err != nil {
		t.Fatal(err)
	}
	mdBytes, err := export.RenderMarkdown(m, export.Options{})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, root, "pkg/order/custom_gen.go", string(goBytes))
	writeTestFile(t, root, "docs/order.md", string(mdBytes))

	manifest := `{
  "exclude": ["ignored/"],
  "discover": true,
  "specs": [
    {
      "spec": "pkg/order/order.sm",
      "md": "docs/order.md",
      "go": "pkg/order/custom_gen.go"
    }
  ]
}`
	writeTestFile(t, root, ".statemap.json", manifest)

	res, err := Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected OK=true, got %+v", res)
	}

	// Mutate custom_gen.go and verify drift is detected.
	writeTestFile(t, root, "pkg/order/custom_gen.go", "// drifted\npackage orderflow\n")
	res, err = Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run after drift: %v", err)
	}
	if res.OK || len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Target, "custom_gen.go") {
		t.Fatalf("expected drift finding for custom_gen.go, got %+v", res)
	}
}

func TestRunDetectsStorageSQLDrift(t *testing.T) {
	root := t.TempDir()
	specSrc := `machine hold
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
`
	writeTestFile(t, root, "pkg/hold-store.sm", specSrc)
	m, err := spec.ParseString("pkg/hold-store.sm", specSrc)
	if err != nil {
		t.Fatal(err)
	}
	goBytes, err := codegen.GenerateGo(m, codegen.Options{Package: "item"})
	if err != nil {
		t.Fatal(err)
	}
	sqlBytes, err := codegen.GenerateSQL(m)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, root, "pkg/zz_generated_hold_machine.go", string(goBytes))
	writeTestFile(t, root, "pkg/hold-store.sql", string(sqlBytes))

	res, err := Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected OK=true, got %+v", res)
	}

	writeTestFile(t, root, "pkg/hold-store.sql", "-- drifted\n")
	res, err = Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run after SQL drift: %v", err)
	}
	if res.OK || len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Target, "hold-store.sql") {
		t.Fatalf("expected SQL drift finding, got %+v", res)
	}
}

func TestRunStorageWithoutPackageSkipsGoGeneration(t *testing.T) {
	root := t.TempDir()
	specSrc := `machine hold
  storage
    table holds
    id_column hold_id
    state_column state
    generation_column generation

state active initial
state cleared terminal

event clear
from active on clear -> cleared
`
	writeTestFile(t, root, "pkg/hold-store.sm", specSrc)
	m, err := spec.ParseString("pkg/hold-store.sm", specSrc)
	if err != nil {
		t.Fatal(err)
	}
	sqlBytes, err := codegen.GenerateSQL(m)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, root, "pkg/hold-store.sql", string(sqlBytes))

	res, err := Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected OK=true when storage spec omits package, got %+v", res)
	}
}

func TestRunWithPrefixAndJSONInManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeTestFile(t, root, "pkg/order/order.sm", goSampleSpec)

	m, err := spec.ParseFile(filepath.Join(root, "pkg/order/order.sm"))
	if err != nil {
		t.Fatal(err)
	}
	goBytes, err := codegen.GenerateGo(m, codegen.Options{Package: "orderflow", Prefix: "Order"})
	if err != nil {
		t.Fatal(err)
	}
	jsonBytes, err := export.RenderJSON(m)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, root, "pkg/order/zz_order_transitions.go", string(goBytes))
	writeTestFile(t, root, "pkg/order/order.ast.json", string(jsonBytes))

	manifest := `{
  "specs": [
    {
      "spec": "pkg/order/order.sm",
      "go": "pkg/order/zz_order_transitions.go",
      "prefix": "Order",
      "json": "pkg/order/order.ast.json",
      "skip_md": true
    }
  ]
}`
	writeTestFile(t, root, ".statemap.json", manifest)

	res, err := Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected OK=true, got %+v", res)
	}

	// Drift the JSON AST and verify finding targets pkg/order/order.ast.json.
	writeTestFile(t, root, "pkg/order/order.ast.json", "{}\n")
	res, err = Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run after JSON drift: %v", err)
	}
	if res.OK || len(res.Findings) != 1 || res.Findings[0].Target != "pkg/order/order.ast.json" {
		t.Fatalf("expected JSON drift finding for pkg/order/order.ast.json, got %+v", res)
	}

	// Enable skip_json and verify JSON drift is ignored.
	manifestSkip := `{
  "specs": [
    {
      "spec": "pkg/order/order.sm",
      "go": "pkg/order/zz_order_transitions.go",
      "prefix": "Order",
      "json": "pkg/order/order.ast.json",
      "skip_json": true,
      "skip_md": true
    }
  ]
}`
	writeTestFile(t, root, ".statemap.json", manifestSkip)
	res, err = Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run with skip_json: %v", err)
	}
	if !res.OK {
		t.Fatalf("expected OK=true with skip_json=true, got %+v", res)
	}

	// Restore JSON and drift Go file (e.g. unprefixed output) to ensure prefix is enforced.
	unprefixedGo, err := codegen.GenerateGo(m, codegen.Options{Package: "orderflow"})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, root, "pkg/order/zz_order_transitions.go", string(unprefixedGo))
	res, err = Run(Options{Root: root})
	if err != nil {
		t.Fatalf("Run after Go prefix drift: %v", err)
	}
	if res.OK || len(res.Findings) != 1 || res.Findings[0].Target != "pkg/order/zz_order_transitions.go" {
		t.Fatalf("expected Go drift finding for pkg/order/zz_order_transitions.go, got %+v", res)
	}
}

func TestRunLivenessManifest(t *testing.T) {
	root := t.TempDir()
	src, err := os.ReadFile("../testdata/prose-witness.txt")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, root, "poll.sm", string(src))
	for _, tc := range []struct {
		config string
		strict bool
	}{{`{}`, false}, {`{"liveness":false}`, false}, {`{"liveness":true}`, true}} {
		writeTestFile(t, root, ".statemap.json", tc.config)
		res, err := Run(Options{Root: root})
		if err != nil || res.OK == tc.strict {
			t.Fatalf("config %s: %+v, %v", tc.config, res, err)
		}
		if tc.strict && (len(res.Findings) != 1 || !strings.Contains(res.Findings[0].Message, "SM010")) {
			t.Errorf("config %s: %+v, %v", tc.config, res, err)
		}
	}
}
