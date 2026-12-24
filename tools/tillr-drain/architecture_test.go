package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/subprocenv"
)

const (
	drainModulePath = "github.com/mschulkind-oss/tillr-drain"
	drainPkgPath    = "github.com/mschulkind-oss/tillr-drain/drain"
	internalPrefix  = "github.com/mschulkind-oss/tillr-drain/internal/"

	maxLoopFields  = 148
	maxLoopMutexes = 22
)

// drainAllowlist lists every non-test .go file permitted in tools/tillr-drain/drain
// (excluding *_aliases.go and *_bridge.go) after E01.
var drainAllowlist = map[string]bool{
	"adapter_build.go":            true,
	"alert_triage.go":             true,
	"already_on_trunk.go":         true,
	"backend_availability.go":     true,
	"base_replay_events.go":       true,
	"blocked.go":                  true,
	"blocked_repeat.go":           true,
	"build.go":                    true,
	"build_restart.go":            true,
	"claim_gate.go":               true,
	"command.go":                  true,
	"comments.go":                 true,
	"commit_continuation.go":      true,
	"completion_handoff.go":       true,
	"conflict.go":                 true,
	"conflict_restart.go":         true,
	"defect.go":                   true,
	"definition.go":               true,
	"definition_already_fixed.go": true,
	"definition_hold.go":          true,
	"design_answer.go":            true,
	"design_continuation.go":      true,
	"design_repeat.go":            true,
	"design_retry.go":             true,
	"design_transport_error.go":   true,
	"design_unanswered.go":        true,
	"designer.go":                 true,
	"designer_compaction.go":      true,
	"dirty_hold.go":               true,
	"document_prerequisite.go":    true,
	"end_unfinished_runs.go":      true,
	"ended_item_lane.go":          true,
	"events.go":                   true,
	"examine_coordinator.go":      true,
	"extension_roll.go":           true,
	"fixer_gate.go":               true,
	"fixer_paths.go":              true,
	"fixer_rebase.go":             true,
	"fixer_resolve.go":            true,
	"fixer_settle.go":             true,
	"fixer_wait.go":               true,
	"flaky_repair.go":             true,
	"fork_check_triage.go":        true,
	"fork_checkout.go":            true,
	"fork_drift.go":               true,
	"fork_leftover.go":            true,
	"gate_conflict.go":            true,
	"gate_no_verdict.go":          true,
	"gate_recovery.go":            true,
	"gate_stall.go":               true,
	"gate_start_error.go":         true,
	"graph_proposal.go":           true,
	"handoff_timing.go":           true,
	"heavy_link.go":               true,
	"heavy_loop.go":               true,
	"heavy_revert.go":             true,
	"held_fork.go":                true,
	"held_fork_inputs.go":         true,
	"held_lane.go":                true,
	"held_lane_liveness.go":       true,
	"hook_completion.go":          true,
	"hooks.go":                    true,
	"idle.go":                     true,
	"infrastructure_hold.go":      true,
	"item_fault.go":               true,
	"judge.go":                    true,
	"judge_landing.go":            true,
	"landing_call.go":             true,
	"landing_call_lifecycle.go":   true,
	"landing_measurements.go":     true,
	"lane_copy.go":                true,
	"lane_rotation.go":            true,
	"live_scale.go":               true,
	"loop.go":                     true,
	"looprecord.go":               true,
	"missing_candidate.go":        true,
	"node_brief.go":               true,
	"node_outputs.go":             true,
	"obstacle_hold.go":            true,
	"obstacle_route.go":           true,
	"once.go":                     true,
	"owner_answer.go":             true,
	"owner_migration.go":          true,
	"owner_question.go":           true,
	"parallel.go":                 true,
	"parallel_failover.go":        true,
	"parallel_restart.go":         true,
	"pass.go":                     true,
	"pass_observation.go":         true,
	"paused_judge_unreadable.go":  true,
	"pi_roll.go":                  true,
	"plain_stage.go":              true,
	"post_landing.go":             true,
	"preserve_hold.go":            true,
	"preserved.go":                true,
	"profile.go":                  true,
	"push_refused.go":             true,
	"push_state.go":               true,
	"quota_continue.go":           true,
	"quota_probe.go":              true,
	"readmit.go":                  true,
	"recovery.go":                 true,
	"red_cap.go":                  true,
	"refs.go":                     true,
	"refusal.go":                  true,
	"remote_sync.go":              true,
	"remote_sync_conflict.go":     true,
	"remote_sync_filing.go":       true,
	"remote_sync_landing.go":      true,
	"remote_sync_recovery.go":     true,
	"remote_sync_tree.go":         true,
	"repair_hold.go":              true,
	"repeated_ending.go":          true,
	"repeating_call.go":           true,
	"restart.go":                  true,
	"restart_examination.go":      true,
	"restart_judge.go":            true,
	"restart_rolling.go":          true,
	"restart_work.go":             true,
	"resume.go":                   true,
	"retire.go":                   true,
	"retired_order.go":            true,
	"retries.go":                  true,
	"retry_brief.go":              true,
	"retry_candidate.go":          true,
	"retry_supersede.go":          true,
	"returned.go":                 true,
	"revert_withdraw.go":          true,
	"run_output.go":               true,
	"seat_review.go":              true,
	"settings_reload.go":          true,
	"settle_judge.go":             true,
	"split.go":                    true,
	"stage.go":                    true,
	"stale_base.go":               true,
	"start_coordinator.go":        true,
	"start_stage.go":              true,
	"step_check.go":               true,
	"steps.go":                    true,
	"stop.go":                     true,
	"support_revision.go":         true,
	"sync.go":                     true,
	"terminal_item.go":            true,
	"test_fix_hold.go":            true,
	"trigger.go":                  true,
	"trunk.go":                    true,
	"trunk_branch.go":             true,
	"trunk_history.go":            true,
	"trunk_lock.go":               true,
	"trunk_release.go":            true,
	"trunk_repair.go":             true,
	"trunk_rewrite.go":            true,
	"trunk_worktree.go":           true,
	"unlaunched_claim.go":         true,
	"verify_return.go":            true,
	"verify_triage.go":            true,
	"why.go":                      true,
	"worker_gate.go":              true,
	"worker_session.go":           true,
	"workflow.go":                 true,
	"workflow_defaults.go":        true,
	"workflow_evaluator.go":       true,
	"workflow_exit.go":            true,
	"workflow_exit_record.go":     true,
	"workflow_failover.go":        true,
	"workflow_order.go":           true,
	"worktree_collect.go":         true,
}

type archListPackage struct {
	ImportPath   string
	Dir          string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

type archLayerDecl struct {
	pkg     string
	layer   int
	imports map[string]bool
}

func TestArchitecture(t *testing.T) {
	pkgs := listDrainPackages(t)

	// 1. Universal D-GR47 isolation: no package under tools/tillr-drain/... other than
	// root tillr-drain and drain itself may import drain or root tillr-drain.
	for _, pkg := range pkgs {
		if pkg.ImportPath == drainModulePath || pkg.ImportPath == drainPkgPath {
			continue
		}
		for _, imp := range allImports(pkg) {
			if imp == drainPkgPath || imp == drainModulePath {
				t.Errorf("D-GR47 violation: %s imports %s", pkg.ImportPath, imp)
			}
		}
	}

	// 2. Self-declared layer DAG in tools/tillr-drain/internal/*/doc.go (skipping internal/testinputs).
	decls := readInternalArchDecls(t)
	checkArchDAG(t, decls)
	for _, pkg := range pkgs {
		if !strings.HasPrefix(pkg.ImportPath, internalPrefix) {
			continue
		}
		short := strings.TrimPrefix(pkg.ImportPath, internalPrefix)
		if short == "testinputs" {
			continue
		}
		decl, ok := decls[short]
		if !ok {
			t.Errorf("internal package %s missing // tillr-arch declaration in doc.go", short)
			continue
		}
		for _, imp := range allImports(pkg) {
			if !strings.HasPrefix(imp, internalPrefix) {
				continue
			}
			target := strings.TrimPrefix(imp, internalPrefix)
			if target == short || target == "testinputs" {
				continue
			}
			if !decl.imports[target] {
				t.Errorf("internal/%s imports undeclared internal/%s (declare in doc.go if layer-valid)", short, target)
			}
		}
	}

	// 3. Monotonic filename allowlist and bridge/alias AST check on tools/tillr-drain/drain.
	checkDrainFiles(t)

	// 4. struct Loop field and mutex ceiling in tools/tillr-drain/drain/loop.go.
	checkLoopCeiling(t)
	checkMigratedReasonSelectionOwnership(t)

	// 5. Leaf packages cannot build or test parent drain/tillr-drain binaries without a declared go-test-edges.json edge.
	edges := loadDrainEdges(t)
	for _, pkg := range pkgs {
		if pkg.ImportPath == drainModulePath || pkg.ImportPath == drainPkgPath {
			continue
		}
		checkDrainLeafParentBuilds(t, pkg, edges)
	}

	// 6. D-SE4: no raw os.Environ or direct exec.Cmd.Env construction in production code;
	// subprocess environments must come from a typed subprocenv.SubprocessEnvSpec.
	findings, err := subprocenv.ScanModule(".")
	if err != nil {
		t.Fatalf("subprocenv.ScanModule: %v", err)
	}
	for _, f := range findings {
		t.Errorf("subprocess environment violation: %s", f.String())
	}
}

func listDrainPackages(t *testing.T) []archListPackage {
	t.Helper()
	cmd := exec.Command("go", "list", "-json", "./...")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -json ./...: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var pkgs []archListPackage
	for {
		var p archListPackage
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decoding go list output: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

func allImports(p archListPackage) []string {
	out := make([]string, 0, len(p.Imports)+len(p.TestImports)+len(p.XTestImports))
	out = append(out, p.Imports...)
	out = append(out, p.TestImports...)
	out = append(out, p.XTestImports...)
	return out
}

func readInternalArchDecls(t *testing.T) map[string]archLayerDecl {
	t.Helper()
	decls, errs, err := readInternalArchDeclsFrom("internal")
	if err != nil {
		t.Fatalf("reading internal/: %v", err)
	}
	for _, msg := range errs {
		t.Error(msg)
	}
	return decls
}

func readInternalArchDeclsFrom(internalDir string) (map[string]archLayerDecl, []string, error) {
	entries, err := os.ReadDir(internalDir)
	if err != nil {
		return nil, nil, err
	}
	decls := make(map[string]archLayerDecl)
	var errs []string
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "testinputs" {
			continue
		}
		name := entry.Name()
		pkgDir := filepath.Join(internalDir, name)
		hasGo, err := dirHasGoFiles(pkgDir)
		if err != nil {
			errs = append(errs, fmt.Sprintf("reading %s: %v", pkgDir, err))
			continue
		}
		if !hasGo {
			continue
		}
		docPath := filepath.Join(pkgDir, "doc.go")
		raw, err := os.ReadFile(docPath)
		if err != nil {
			errs = append(errs, fmt.Sprintf("missing %s: %v", docPath, err))
			continue
		}
		decl, err := parseArchHeader(name, string(raw))
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", docPath, err))
			continue
		}
		decls[name] = decl
	}
	return decls, errs, nil
}

func dirHasGoFiles(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
			return true, nil
		}
	}
	return false, nil
}

func TestReadInternalArchDeclsSkipsEmptyNonGoDirs(t *testing.T) {
	root := t.TempDir()

	// Empty directory (e.g. left behind after git moves a package) must be skipped.
	if err := os.MkdirAll(filepath.Join(root, "statepartition"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Directory with only non-Go files must also be skipped.
	nonGoDir := filepath.Join(root, "nongo")
	if err := os.MkdirAll(nonGoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonGoDir, "README.md"), []byte("notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// testinputs must be skipped even when it contains .go files without doc.go.
	testInputsDir := filepath.Join(root, "testinputs")
	if err := os.MkdirAll(testInputsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(testInputsDir, "fixture.go"), []byte("package testinputs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Valid Go package with doc.go must be parsed.
	validDir := filepath.Join(root, "validpkg")
	if err := os.MkdirAll(validDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(validDir, "doc.go"), []byte("// tillr-arch: layer=1 imports=\npackage validpkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(validDir, "valid.go"), []byte("package validpkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	decls, errs, err := readInternalArchDeclsFrom(root)
	if err != nil {
		t.Fatalf("readInternalArchDeclsFrom: %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("expected no errors for empty/non-Go/valid dirs, got: %v", errs)
	}
	if _, ok := decls["validpkg"]; !ok {
		t.Fatalf("expected validpkg in decls, got %v", decls)
	}
	if _, ok := decls["statepartition"]; ok {
		t.Fatalf("expected statepartition to be skipped, got %v", decls)
	}
	if _, ok := decls["nongo"]; ok {
		t.Fatalf("expected nongo to be skipped, got %v", decls)
	}

	// Subdirectory with .go files and no doc.go must still fail.
	missingDocDir := filepath.Join(root, "missingdoc")
	if err := os.MkdirAll(missingDocDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(missingDocDir, "code.go"), []byte("package missingdoc\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, errs, err = readInternalArchDeclsFrom(root)
	if err != nil {
		t.Fatalf("readInternalArchDeclsFrom: %v", err)
	}
	if len(errs) != 1 || !strings.Contains(errs[0], filepath.Join("missingdoc", "doc.go")) {
		t.Fatalf("expected 1 missing doc.go error for missingdoc, got: %v", errs)
	}
}

func parseArchHeader(pkg, src string) (archLayerDecl, error) {
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "// tillr-arch:") {
			continue
		}
		body := strings.TrimSpace(strings.TrimPrefix(line, "// tillr-arch:"))
		var layerSet bool
		decl := archLayerDecl{pkg: pkg, imports: map[string]bool{}}
		for _, field := range strings.Fields(body) {
			k, v, ok := strings.Cut(field, "=")
			if !ok {
				return archLayerDecl{}, fmt.Errorf("malformed tillr-arch field %q", field)
			}
			switch k {
			case "layer":
				n, err := strconv.Atoi(v)
				if err != nil {
					return archLayerDecl{}, fmt.Errorf("invalid layer %q: %v", v, err)
				}
				decl.layer = n
				layerSet = true
			case "imports":
				for _, item := range strings.Split(v, ",") {
					item = strings.TrimSpace(item)
					if item != "" {
						decl.imports[item] = true
					}
				}
			default:
				return archLayerDecl{}, fmt.Errorf("unknown tillr-arch key %q", k)
			}
		}
		if !layerSet {
			return archLayerDecl{}, fmt.Errorf("tillr-arch header missing layer=<N>")
		}
		return decl, nil
	}
	return archLayerDecl{}, fmt.Errorf("missing // tillr-arch: layer=<N> imports=<csv> header")
}

func checkArchDAG(t *testing.T, decls map[string]archLayerDecl) {
	t.Helper()
	for pkg, decl := range decls {
		for dep := range decl.imports {
			target, ok := decls[dep]
			if !ok {
				t.Errorf("internal/%s declares unknown internal import %q", pkg, dep)
				continue
			}
			sameLayerAllowed := pkg == "runhistory" && dep == "storelog" && decl.layer == target.layer
			if target.layer >= decl.layer && !sameLayerAllowed {
				t.Errorf("layer violation: internal/%s (layer %d) cannot depend on internal/%s (layer %d)", pkg, decl.layer, dep, target.layer)
			}
		}
	}
	// Cycle check via DFS.
	state := make(map[string]int, len(decls))
	var visit func(string)
	visit = func(node string) {
		state[node] = 1
		for dep := range decls[node].imports {
			switch state[dep] {
			case 1:
				t.Errorf("cycle in internal/* architecture DAG involving %s -> %s", node, dep)
			case 0:
				if _, exists := decls[dep]; exists {
					visit(dep)
				}
			}
		}
		state[node] = 2
	}
	for pkg := range decls {
		if state[pkg] == 0 {
			visit(pkg)
		}
	}
}

func checkDrainFiles(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir("drain")
	if err != nil {
		t.Fatalf("reading drain/: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if strings.HasSuffix(name, "_aliases.go") || strings.HasSuffix(name, "_bridge.go") {
			checkBridgeAST(t, fset, filepath.Join("drain", name))
			continue
		}
		if !drainAllowlist[name] {
			t.Errorf("new domain file %q added to drain/; extract into tools/tillr-drain/internal/<pkg>/ instead", name)
		}
	}
}

func checkBridgeAST(t *testing.T, fset *token.FileSet, path string) {
	t.Helper()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			switch d.Tok {
			case token.IMPORT, token.CONST, token.VAR:
			case token.TYPE:
				for _, spec := range d.Specs {
					ts := spec.(*ast.TypeSpec)
					if !ts.Assign.IsValid() {
						t.Errorf("%s: type %s must be a type alias (=), not a new type definition", path, ts.Name.Name)
					}
				}
			default:
				t.Errorf("%s: unexpected declaration token %v", path, d.Tok)
			}
		case *ast.FuncDecl:
			if d.Name.Name == "init" {
				continue
			}
			lines := fset.Position(d.End()).Line - fset.Position(d.Pos()).Line + 1
			if lines > 10 {
				t.Errorf("%s: function %s is %d lines (max 10 for bridge wrappers)", path, d.Name.Name, lines)
			}
		}
	}
}

var migratedHeldReasonNames = map[string]bool{
	"retry-circuit-breaker":     true,
	"run-link-missing":          true,
	"run-unjudged":              true,
	"repeating-call":            true,
	"stale-base":                true,
	"adapter-refused":           true,
	"ReasonRetryCircuitBreaker": true,
	"ReasonRunLinkMissing":      true,
	"ReasonRunUnjudged":         true,
	"ReasonRepeatingCall":       true,
	"ReasonStaleBase":           true,
	"ReasonAdapterRefused":      true,
}

// Positive use categories keep wire and historical compatibility explicit without
// allowing another planner switch to become a route owner.
var migratedReasonUseAllowances = map[string]string{
	"constants":                  "wire compatibility",
	"*_test.go":                  "behavior and compatibility assertions",
	"diagnostics and readback":   "operator text and historical rendering",
	"persisted-event decoding":   "durable event vocabulary",
	"declarative policy sources": "state and handler metadata",
}

var migratedReasonSelectionAllowances = map[string]string{
	"drain/item_fault.go:isRoutineDefectEscalatable": "diagnostics and readback",
	"drain/loop.go:stageDispatches":                  "generated hold-lifecycle output adapter",
	"drain/workflow_order.go:commandNodeHold":        "persisted-event decoding",
	"drain/workflow_order.go:commandNodeHolds":       "persisted-event decoding",
}

func checkMigratedReasonSelectionOwnership(t *testing.T) {
	t.Helper()
	for _, root := range []string{"internal/planner", "drain"} {
		if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					selection := false
					switch n := node.(type) {
					case *ast.AssignStmt:
						for i, lhs := range n.Lhs {
							if x, ok := lhs.(*ast.SelectorExpr); ok && x.Sel.Name == "Reason" && i < len(n.Rhs) && containsMigratedReason(n.Rhs[i]) {
								selection = true
							}
						}
					case *ast.KeyValueExpr:
						if key, ok := n.Key.(*ast.Ident); ok && key.Name == "Reason" && containsMigratedReason(n.Value) {
							selection = true
						}
					case *ast.ReturnStmt:
						for _, result := range n.Results {
							if containsMigratedReason(result) {
								selection = true
							}
						}
					case *ast.CaseClause:
						for _, item := range n.List {
							if containsMigratedReason(item) {
								selection = true
							}
						}
					}
					if selection && migratedReasonSelectionAllowances[path+":"+fn.Name.Name] == "" {
						pos := fset.Position(node.Pos())
						t.Errorf("%s:%d: function %s directly selects a migrated hold reason; route through runrecovery/holdlifecycle Step", path, pos.Line, fn.Name.Name)
					}
					return true
				})
			}
			return nil
		}); err != nil {
			t.Fatalf("scanning %s for migrated reason selection: %v", root, err)
		}
	}
}

func containsMigratedReason(expr ast.Expr) bool {
	switch n := expr.(type) {
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			value, err := strconv.Unquote(n.Value)
			return err == nil && migratedHeldReasonNames[value]
		}
	case *ast.SelectorExpr:
		return migratedHeldReasonNames[n.Sel.Name]
	case *ast.Ident:
		return migratedHeldReasonNames[n.Name]
	case *ast.BinaryExpr:
		return n.Op == token.ADD && (containsMigratedReason(n.X) || containsMigratedReason(n.Y))
	}
	return false
}

func checkLoopCeiling(t *testing.T) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join("drain", "loop.go"), nil, 0)
	if err != nil {
		t.Fatalf("parsing drain/loop.go: %v", err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			ts := spec.(*ast.TypeSpec)
			if ts.Name.Name != "Loop" {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				t.Fatalf("Loop is not a struct")
			}
			var fields, mutexes int
			for _, field := range st.Fields.List {
				n := len(field.Names)
				if n == 0 {
					n = 1
				}
				fields += n
				if isSyncMutex(field.Type) {
					mutexes += n
				}
			}
			if fields > maxLoopFields {
				t.Errorf("drain.Loop has %d fields (ceiling %d)", fields, maxLoopFields)
			}
			if mutexes > maxLoopMutexes {
				t.Errorf("drain.Loop has %d sync.Mutex/sync.RWMutex fields (ceiling %d)", mutexes, maxLoopMutexes)
			}
			return
		}
	}
	t.Fatalf("type Loop struct not found in drain/loop.go")
}

func isSyncMutex(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "sync" {
		return false
	}
	return sel.Sel.Name == "Mutex" || sel.Sel.Name == "RWMutex"
}

type drainGoTestEdge struct {
	Builds []string `json:"builds"`
}

func loadDrainEdges(t *testing.T) map[string]drainGoTestEdge {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "gate", "go-test-edges.json"))
	if err != nil {
		t.Fatalf("reading tools/gate/go-test-edges.json: %v", err)
	}
	var edges map[string]drainGoTestEdge
	if err := json.Unmarshal(raw, &edges); err != nil {
		t.Fatalf("parsing tools/gate/go-test-edges.json: %v", err)
	}
	return edges
}

func checkDrainLeafParentBuilds(t *testing.T, pkg archListPackage, edges map[string]drainGoTestEdge) {
	t.Helper()
	if slices.Contains(edges[pkg.ImportPath].Builds, drainModulePath) || slices.Contains(edges[pkg.ImportPath].Builds, drainPkgPath) {
		return
	}
	entries, err := os.ReadDir(pkg.Dir)
	if err != nil {
		t.Fatalf("reading %s: %v", pkg.Dir, err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		path := filepath.Join(pkg.Dir, entry.Name())
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", path, err)
		}
		srcBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		src := string(srcBytes)
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isDrainExecGoBuildOrTest(call) {
				return true
			}
			if drainCallTargetsParent(call, src) {
				t.Errorf("D-GR47 violation: %s (%s) invokes go build/test on parent %s without a declared tools/gate/go-test-edges.json builds edge", pkg.ImportPath, entry.Name(), drainModulePath)
			}
			return true
		})
	}
}

func isDrainExecGoBuildOrTest(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	startIdx := 0
	switch sel.Sel.Name {
	case "Command":
		startIdx = 0
	case "CommandContext":
		startIdx = 1
	default:
		return false
	}
	if len(call.Args) <= startIdx+1 {
		return false
	}
	if lit, ok := call.Args[startIdx].(*ast.BasicLit); !ok || lit.Value != `"go"` {
		return false
	}
	for _, arg := range call.Args[startIdx+1:] {
		if lit, ok := arg.(*ast.BasicLit); ok && (lit.Value == `"build"` || lit.Value == `"test"`) {
			return true
		}
	}
	return false
}

func drainCallTargetsParent(call *ast.CallExpr, src string) bool {
	for _, arg := range call.Args {
		if lit, ok := arg.(*ast.BasicLit); ok {
			val := strings.Trim(lit.Value, `"`)
			if val == drainModulePath || val == drainPkgPath || val == "tillr-drain" || strings.Contains(val, "/tillr-drain") {
				return true
			}
		}
	}
	hasDotTarget := false
	for _, arg := range call.Args {
		if lit, ok := arg.(*ast.BasicLit); ok && (lit.Value == `"."` || lit.Value == `"./..."`) {
			hasDotTarget = true
			break
		}
	}
	return hasDotTarget && (strings.Contains(src, drainModulePath) || strings.Contains(src, `"tillr-drain"`))
}
