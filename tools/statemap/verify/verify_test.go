package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/codegen"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/internal/testfixture"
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
	writeTestFile(t, root, "poll.sm", testfixture.ProseWitness)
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

func TestRunLiveConsumers(t *testing.T) {
	const machine = `machine flow
  package main
state pending initial
state held
state done terminal
event finish
event hold
event explain
from pending on hold -> held
from pending on finish -> done
from held on finish -> done
from held on explain -> held
  witness "explain held"
`
	const pending = `route(StatePending, EventFinish); route(StatePending, EventHold)`
	const held = `route(StateHeld, EventFinish)`
	const manifestHead = `{"specs":[{"spec":"flow.sm","live_consumers":{"commands":["."]`
	for _, tc := range []struct {
		name, body, extra, binding, missing string
	}{
		{name: "no callers", missing: "state held on event finish"},
		{name: "same event missing source", body: pending, missing: "state held on event finish"},
		{name: "only observation", body: pending + `; route(StateHeld, EventExplain)`, missing: "state held on event finish"},
		{name: "dead helper", body: pending, extra: `func dead() { ` + held + ` }`, missing: "state held on event finish"},
		{name: "uncalled callback", body: pending + `; register(recoverHeld); invoke(func(){})`, extra: `
var registered func()
func register(fn func()) { registered = fn }
func invoke(fn func()) { fn() }
func recoverHeld(){ ` + held + ` }`, missing: "state held on event finish"},
		{name: "enum reference", body: pending + `; _ = []Event{EventFinish}`, missing: "state held on event finish"},
		{name: "test caller", body: pending, extra: `func init() { ` + held + ` }`, missing: "state held on event finish"},
		{name: "generated caller", body: pending + `; generated()`, extra: `func generated() { ` + held + ` }`, missing: "state held on event finish"},
		{name: "real caller, no observation required", body: pending + `; ` + held},
		{name: "verified durable caller", body: pending + `; recoverHeld()`, extra: `func recoverHeld(){ writeRetry() }; func writeRetry(){ println("retry") }`, binding: `,"durable":[{"from":"held","event":"finish","to":"done","caller":"example.com/consumer.recoverHeld","handoff":"example.com/consumer.writeRetry"}]`},
		{name: "stale durable caller", body: pending, extra: `func recoverHeld(){ writeRetry() }; func writeRetry(){ println("retry") }`, binding: `,"durable":[{"from":"held","event":"finish","to":"done","caller":"example.com/consumer.recoverHeld","handoff":"example.com/consumer.writeRetry"}]`, missing: "no reachable call from example.com/consumer.recoverHeld"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, root, "go.mod", "module example.com/consumer\n\ngo 1.24\n")
			writeTestFile(t, root, "flow.sm", machine)
			writeTestFile(t, root, ".statemap.json", manifestHead+tc.binding+`}}]}`)
			m, err := spec.ParseFile(filepath.Join(root, "flow.sm"))
			if err != nil {
				t.Fatal(err)
			}
			goSource, err := codegen.GenerateGo(m, codegen.Options{Package: "main"})
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, root, "zz_generated_transitions.go", string(goSource))
			writeTestFile(t, root, "main.go", `package main
import "context"
type handlers struct{}
func route(s State, e Event) { _, _ = Step(context.Background(), s, e, nil, handlers{}) }
func main(){ `+tc.body+` }
`)
			if tc.extra != "" {
				file, preamble := "extra.go", ""
				switch tc.name {
				case "test caller":
					file = "extra_test.go"
				case "generated caller":
					preamble = "// Code generated by fixture; DO NOT EDIT.\n\n"
				}
				writeTestFile(t, root, file, preamble+"package main\n"+tc.extra+"\n")
			}
			res, err := Run(Options{Root: root, LiveConsumers: true})
			if err != nil {
				t.Fatal(err)
			}
			if tc.missing == "" {
				if !res.OK {
					t.Fatalf("unexpected findings: %+v", res.Findings)
				}
				return
			}
			for _, finding := range res.Findings {
				if finding.Spec == "flow.sm" && strings.Contains(finding.Message, "line ") && strings.Contains(finding.Message, "missing live production consumer") && strings.Contains(finding.Message, tc.missing) {
					return
				}
			}
			t.Fatalf("want missing production consumer %q, got %+v", tc.missing, res.Findings)
		})
	}
}

func TestPilotStrictEnrollment(t *testing.T) {
	fast := func(root string) Options {
		return Options{Root: root, StrictEnrollment: true, Liveness: true}
	}
	assertResult := func(t *testing.T, opts Options, path, message string) {
		t.Helper()
		res, err := Run(opts)
		if err != nil {
			t.Fatal(err)
		}
		if message == "" && res.OK {
			return
		}
		for _, finding := range res.Findings {
			if message != "" && finding.Spec == path && strings.Contains(finding.String(), message) {
				return
			}
		}
		t.Fatalf("want finding for %q containing %q (empty means green), got %+v", path, message, res.Findings)
	}
	generateGo := func(t *testing.T, root, path, source string) *spec.Machine {
		t.Helper()
		writeTestFile(t, root, path, source)
		m, err := spec.ParseString(path, source)
		if err != nil {
			t.Fatal(err)
		}
		goSource, err := codegen.GenerateGo(m, codegen.Options{Package: m.Package})
		if err != nil {
			t.Fatal(err)
		}
		name := "zz_generated_transitions.go"
		if m.Storage != nil {
			name = "zz_generated_" + m.Name + "_machine.go"
		}
		writeTestFile(t, root, filepath.Join(filepath.Dir(path), name), string(goSource))
		return m
	}

	t.Run("run recovery loses automatic exit", func(t *testing.T) {
		const path = "tools/tillr-drain/internal/runrecovery/run-recovery.sm"
		source, err := os.ReadFile(filepath.Join("../../..", path))
		if err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		const strict = `{"discover":true,"specs":[{"spec":"` + path + `","strict":true,"live_consumers":{"commands":["tools/tillr-drain"]}}]}`
		const legacy = `{"discover":true,"legacy_routers":["` + path + `"]}`
		generateGo(t, root, path, string(source))
		writeTestFile(t, root, ".statemap.json", strict)
		assertResult(t, fast(root), "", "")
		const bound = "    bounded AdmissionFailures max=2 escalate=admission_exhausted scope=episode"
		withoutScope := strings.Replace(string(source), bound, strings.TrimSuffix(bound, " scope=episode"), 1)
		if withoutScope == string(source) {
			t.Fatal("run-recovery episode bound moved")
		}
		generateGo(t, root, path, withoutScope)
		assertResult(t, fast(root), path, "SM017: admission failed self-loop")
		writeTestFile(t, root, ".statemap.json", legacy)
		assertResult(t, fast(root), "", "")
		const exit = "  from breaker_repair_awaiting on settle_breaker_repair -> breaker_retry_exhausted\n    actor drain\n"
		withoutExit := strings.Replace(string(source), exit, "", 1)
		if withoutExit == string(source) {
			t.Fatal("run-recovery automatic settlement edge moved")
		}
		// Regenerate the Go so this fails on liveness rather than drift. The manual recover edge remains.
		generateGo(t, root, path, withoutExit)
		assertResult(t, fast(root), path, "SM013")
	})

	for _, tc := range []struct{ name, path, edge, mutant, finding string }{
		{
			name:    "hold recovery loses its episode bound",
			path:    "tools/tillr-drain/internal/holdlifecycle/hold-lifecycle.sm",
			edge:    "bounded AdmissionFailures max=2 escalate=admission_exhausted scope=episode",
			mutant:  "bounded AdmissionFailures max=2 escalate=admission_exhausted",
			finding: "SM017: admission failed self-loop",
		},
		{
			name:    "heavy fault escalation becomes observation only",
			path:    "tools/tillr/heavy/heavy-proof.sm",
			edge:    "effect PublishHeavyFault\n    actor  drain",
			mutant:  "effect PublishHeavyFault\n    actor  view",
			finding: `SM012: fault state "faulted"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, err := os.ReadFile(filepath.Join("../../..", tc.path))
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			writeTestFile(t, root, ".statemap.json", `{"discover":true,"specs":[{"spec":"`+tc.path+`","strict":true,"live_consumers":{"commands":["tools/tillr-drain"]}}]}`)
			generateGo(t, root, tc.path, string(source))
			assertResult(t, fast(root), "", "")
			mutant := strings.Replace(string(source), tc.edge, tc.mutant, 1)
			if mutant == string(source) {
				t.Fatal("automatic recovery edge moved")
			}
			generateGo(t, root, tc.path, mutant)
			assertResult(t, fast(root), tc.path, tc.finding)
		})
	}

	t.Run("strict router loses recovery or production ingress", func(t *testing.T) {
		const path = "recovery.sm"
		root := t.TempDir()
		writeTestFile(t, root, "go.mod", "module example.com/recovery\n\ngo 1.24\n")
		writeTestFile(t, root, ".statemap.json", `{"discover":true,"specs":[{"spec":"recovery.sm","strict":true,"live_consumers":{"commands":["."]}}]}`)
		const source = `machine recovery
  package main
actor drain trigger=automatic
actor operator trigger=manual
state fault initial held role=fault
state cleared terminal
event recover
event manual_clear
from fault on recover -> cleared
  actor drain
from fault on manual_clear -> cleared
  actor operator
`
		generateGo(t, root, path, source)
		assertResult(t, fast(root), "", "")
		generateGo(t, root, path, strings.Replace(source, "from fault on recover -> cleared\n  actor drain\n", "", 1))
		assertResult(t, fast(root), path, "SM012: fault state \"fault\": only manual exits")
		generateGo(t, root, path, source)
		const route = `package main
import "context"
type handlers struct{}
func recoverFault() { _, _ = Step(context.Background(), StateFault, EventRecover, nil, handlers{}) }
func manualClear() { _, _ = Step(context.Background(), StateFault, EventManualClear, nil, handlers{}) }
`
		writeTestFile(t, root, "route.go", route)
		writeTestFile(t, root, "main.go", "package main\nfunc main(){ recoverFault(); manualClear() }\n")
		writeTestFile(t, root, "route_test.go", "package main\nimport \"testing\"\nfunc TestRecovery(t *testing.T){ recoverFault() }\n")
		opts := Options{Root: root, StrictEnrollment: true, LiveConsumers: true}
		assertResult(t, opts, "", "")
		writeTestFile(t, root, "main.go", "package main\nfunc main(){ manualClear() }\n")
		assertResult(t, fast(root), "", "")
		assertResult(t, opts, path, "missing live production consumer")
	})

	t.Run("discovered router needs enrollment", func(t *testing.T) {
		root := t.TempDir()
		writeTestFile(t, root, ".statemap.json", `{"discover":true,"legacy_routers":["legacy.sm"]}`)
		writeTestFile(t, root, "legacy.sm", nonGoSampleSpec)
		assertResult(t, fast(root), "", "")
		writeTestFile(t, root, "new.sm", strings.Replace(nonGoSampleSpec, "job_queue", "new_router", 1))
		assertResult(t, fast(root), "new.sm", "not enrolled in strict checking")
	})

	t.Run("discovered storage still checks parity", func(t *testing.T) {
		const path = "hold-store.sm"
		const sql = "hold-store.sql"
		root := t.TempDir()
		writeTestFile(t, root, ".statemap.json", `{"discover":true}`)
		m := generateGo(t, root, path, `machine hold
  package hold
  storage
    table holds
    id_column hold_id
    state_column state
    generation_column generation
state active initial
state cleared terminal
event clear
from active on clear -> cleared
`)
		sqlSource, err := codegen.GenerateSQL(m)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, root, sql, string(sqlSource))
		assertResult(t, fast(root), "", "")
		writeTestFile(t, root, sql, "-- drifted\n")
		assertResult(t, fast(root), path, "-> "+sql)
	})
}
