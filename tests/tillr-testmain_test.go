package cleanup_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// unsafeExit checks the function's own statements, not nested function literals:
// os.Exit skips its caller's defers, including deferred directory removal.
func unsafeExit(fn *ast.FuncDecl) bool {
	var exit bool
	deferredRemove, directRemove := map[string]bool{}, map[string]bool{}
	argument := func(call *ast.CallExpr) string {
		var out bytes.Buffer
		_ = printer.Fprint(&out, token.NewFileSet(), call.Args[0])
		return out.String()
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.DeferStmt:
			ast.Inspect(n.Call, func(child ast.Node) bool {
				if call, ok := child.(*ast.CallExpr); ok && osCall(call, "RemoveAll") {
					deferredRemove[argument(call)] = true
				}
				return true
			})
			return false
		case *ast.CallExpr:
			exit = exit || osCall(n, "Exit")
			if osCall(n, "RemoveAll") {
				directRemove[argument(n)] = true
			}
		}
		return true
	})
	if exit {
		for dir := range deferredRemove {
			if !directRemove[dir] {
				return true
			}
		}
	}
	return false
}

func osCall(call *ast.CallExpr, name string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "os" && sel.Sel.Name == name
}

func TestExitGuardControls(t *testing.T) {
	for _, tc := range []struct {
		body string
		bad  bool
	}{
		{`defer os.RemoveAll(dir); os.Exit(m.Run())`, true},
		{`defer func() { os.RemoveAll(dir) }(); os.Exit(1)`, true},
		{`os.Exit(runTests(m))`, false},
		{`defer os.RemoveAll(dir); return`, false},
		{`os.RemoveAll(dir); os.Exit(1)`, false},
		{`defer os.RemoveAll(dir); os.RemoveAll(dir); os.Exit(1)`, false},
		{`defer os.RemoveAll(dir); os.RemoveAll(other); os.Exit(1)`, true},
		{`defer os.RemoveAll(dir); f := func() { os.Exit(1) }; _ = f`, false},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "control.go", "package main; func TestMain() {"+tc.body+"}", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := unsafeExit(f.Decls[0].(*ast.FuncDecl)); got != tc.bad {
			t.Errorf("unsafeExit(%s) = %v, want %v", tc.body, got, tc.bad)
		}
	}
}

type probeSpec struct {
	name              string
	path              string
	pkgName           string
	src               string
	usesExec          bool
	hasExternalImport bool
}

func TestRepositoryTestMainCleanup(t *testing.T) {
	paths, err := filepath.Glob("../tools/tillr*/*_test.go")
	if err != nil || len(paths) == 0 {
		t.Fatalf("cannot find tillr test sources: %v", err)
	}
	var specs []probeSpec
	for _, path := range paths {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "TestMain" {
				continue
			}
			name := filepath.Base(filepath.Dir(path))
			if unsafeExit(fn) {
				t.Errorf("%s: TestMain calls os.Exit but only a defer removes its directory", path)
			}
			pkgName := fmt.Sprintf("p%d", len(specs))
			src, usesExec, hasExternal := buildProbeSource(t, path, fset, file, pkgName)
			specs = append(specs, probeSpec{
				name:              name,
				path:              path,
				pkgName:           pkgName,
				src:               src,
				usesExec:          usesExec,
				hasExternalImport: hasExternal,
			})
		}
	}
	if len(specs) != 11 {
		t.Errorf("checked %d TestMain builders, want 11; update the inventory for new modules", len(specs))
	}

	dir := t.TempDir()
	writeFile := func(rel, body string, mode os.FileMode) string {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		return full
	}

	fakeGoDir := filepath.Join(dir, "fakebin")
	writeFile(filepath.Join("fakebin", "go"), "#!/bin/sh\nexit \"${BUILD_EXIT:-0}\"\n", 0o700)

	// Compile all stdlib-only probes into a single binary to avoid N separate go build invocations.
	var stdlibSpecs []probeSpec
	for _, sp := range specs {
		if !sp.hasExternalImport {
			stdlibSpecs = append(stdlibSpecs, sp)
		}
	}
	var (
		combinedOnce  sync.Once
		combinedProbe string
		combinedErr   string
	)
	buildCombined := func() (string, string) {
		combinedOnce.Do(func() {
			if len(stdlibSpecs) == 0 {
				return
			}
			writeFile("go.mod", "module probe\n", 0o600)
			var mainSrc bytes.Buffer
			mainSrc.WriteString("package main\n\nimport (\n\t\"os\"\n")
			for _, sp := range stdlibSpecs {
				writeFile(filepath.Join(sp.pkgName, "probe.go"), sp.src, 0o600)
				mainSrc.WriteString("\t\"probe/" + sp.pkgName + "\"\n")
			}
			mainSrc.WriteString(")\n\nfunc main() {\n\tswitch os.Getenv(\"PROBE_TARGET\") {\n")
			for _, sp := range stdlibSpecs {
				mainSrc.WriteString("\tcase " + fmt.Sprintf("%q", sp.name) + ":\n\t\t" + sp.pkgName + ".Run()\n")
			}
			mainSrc.WriteString("\t}\n}\n")
			writeFile("main.go", mainSrc.String(), 0o600)

			combinedProbe = filepath.Join(dir, "probe")
			if err := buildProbeBinary(dir, combinedProbe, "."); err != nil {
				combinedErr = fmt.Sprintf("building combined probe: %v", err)
			}
		})
		return combinedProbe, combinedErr
	}

	for _, sp := range specs {
		sp := sp
		t.Run(sp.name, func(t *testing.T) {
			t.Parallel()
			var probe string
			if sp.hasExternalImport {
				probe = buildExternalProbe(t, sp)
			} else {
				var errMsg string
				probe, errMsg = buildCombined()
				if errMsg != "" {
					t.Fatal(errMsg)
				}
			}
			runProbeCases(t, sp.name, probe, fakeGoDir, sp.usesExec)
		})
	}
}

func importLocalName(imp *ast.ImportSpec) string {
	if imp.Name != nil {
		return imp.Name.Name
	}
	p := strings.Trim(imp.Path.Value, `"`)
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// testbinVars returns package-level var names initialized with testbin.New(...).
func testbinVars(file *ast.File) []string {
	var names []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, val := range vs.Values {
				call, ok := val.(*ast.CallExpr)
				if !ok {
					continue
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				pkg, ok := sel.X.(*ast.Ident)
				if ok && pkg.Name == "testbin" && sel.Sel.Name == "New" && i < len(vs.Names) {
					names = append(names, vs.Names[i].Name)
				}
			}
		}
	}
	return names
}

func isExternalImportPath(importPath string) bool {
	firstSeg := importPath
	if idx := strings.IndexByte(firstSeg, '/'); idx >= 0 {
		firstSeg = firstSeg[:idx]
	}
	return strings.ContainsRune(firstSeg, '.')
}

func envGuardName(expr ast.Expr) string {
	bin, ok := expr.(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return ""
	}
	checkPair := func(callExpr, litExpr ast.Expr) string {
		lit, ok := litExpr.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING || lit.Value != `"1"` {
			return ""
		}
		call, ok := callExpr.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 || !osCall(call, "Getenv") {
			return ""
		}
		arg, ok := call.Args[0].(*ast.BasicLit)
		if !ok || arg.Kind != token.STRING {
			return ""
		}
		return strings.Trim(arg.Value, `"`)
	}
	if name := checkPair(bin.X, bin.Y); name != "" {
		return name
	}
	return checkPair(bin.Y, bin.X)
}

func blockUsesExternal(block *ast.BlockStmt, externalLocals map[string]bool) bool {
	used := false
	ast.Inspect(block, func(n ast.Node) bool {
		if used {
			return false
		}
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && externalLocals[id.Name] {
				used = true
				return false
			}
		}
		return true
	})
	return used
}

// buildProbeSource extracts the setup functions into a compilable package. The fake go
// command replaces only the child binary build; the real Go compiler builds this probe.
// suite.Run models successful/failed tests and a panic on the setup goroutine. An
// unrecovered panic on a separate testing goroutine terminates the process without
// unwinding TestMain, and is deliberately not claimed to be recoverable here.
func buildProbeSource(t *testing.T, path string, fset *token.FileSet, file *ast.File, pkgName string) (string, bool, bool) {
	t.Helper()
	var extracted []*ast.FuncDecl
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || (fn.Name.Name != "TestMain" && fn.Name.Name != "runTests" && fn.Name.Name != "scratchRoot") {
			continue
		}
		extracted = append(extracted, fn)
	}

	externalLocals := map[string]bool{}
	for _, imp := range file.Imports {
		importPath := strings.Trim(imp.Path.Value, `"`)
		if isExternalImportPath(importPath) {
			local := importLocalName(imp)
			if local != "_" && local != "." {
				externalLocals[local] = true
			}
		}
	}

	// Elide helper-process dispatch branches (`if os.Getenv("...") == "1" { ... }`)
	// that reference external packages and are never enabled by runProbeCases, so
	// compiling the probe does not pull in heavy external dependency trees (e.g. sqlite).
	type savedBody struct {
		stmt *ast.IfStmt
		body *ast.BlockStmt
	}
	var saved []savedBody
	defer func() {
		for _, s := range saved {
			s.stmt.Body = s.body
		}
	}()
	declared := fileDeclaredNames(file)
	for _, fn := range extracted {
		ast.Inspect(fn, func(n ast.Node) bool {
			ifStmt, ok := n.(*ast.IfStmt)
			if !ok || ifStmt.Else != nil {
				return true
			}
			name := ""
			if ifStmt.Init == nil {
				name = envGuardName(ifStmt.Cond)
			}
			if name == "RUN_OUTPUT_HELPER" || name == "TILLR_HELPER_KILL" {
				return true
			}
			// A guard either compares one Getenv value directly, or binds a Getenv value in its
			// init statement. Both are helper dispatch when they call code the probe cannot carry.
			if name == "" && !(ifStmt.Init != nil && containsGetenv(ifStmt.Init)) {
				return true
			}
			if !blockUsesExternal(ifStmt.Body, externalLocals) && !blockCallsForeign(ifStmt.Body, declared) {
				return true
			}
			saved = append(saved, savedBody{stmt: ifStmt, body: ifStmt.Body})
			ifStmt.Body = &ast.BlockStmt{
				List: []ast.Stmt{
					&ast.ExprStmt{
						X: &ast.CallExpr{
							Fun: ast.NewIdent("panic"),
							Args: []ast.Expr{
								&ast.BasicLit{Kind: token.STRING, Value: `"unexpected helper env"`},
							},
						},
					},
				},
			}
			return false
		})
	}

	var usesExec, usesCleanupBuiltUtilities, usesCleanupTemplates, usesSiblingBinaries bool
	usedSelectors := map[string]bool{}
	usedIdents := map[string]bool{}
	var extractedConsts []*ast.GenDecl
	for _, fn := range extracted {
		ast.Inspect(fn, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if id, ok := node.X.(*ast.Ident); ok {
					usedSelectors[id.Name] = true
				}
			case *ast.Ident:
				usedIdents[node.Name] = true
				switch node.Name {
				case "cleanupBuiltUtilities":
					usesCleanupBuiltUtilities = true
				case "cleanupTemplates":
					usesCleanupTemplates = true
				case "siblingBinaries":
					usesSiblingBinaries = true
				}
			}
			return true
		})
	}

	// Same-file constants used by the extracted functions travel with them.
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		used := false
		for _, spec := range gen.Specs {
			for _, id := range spec.(*ast.ValueSpec).Names {
				used = used || usedIdents[id.Name]
			}
		}
		if used {
			extractedConsts = append(extractedConsts, gen)
		}
	}

	lazyBins := testbinVars(file)
	lazySet := make(map[string]bool, len(lazyBins))
	for _, name := range lazyBins {
		lazySet[name] = true
	}

	var hasExternalImport bool
	var source bytes.Buffer
	source.WriteString("package " + pkgName + "\nimport (\n\t\"os\"\n")
	for _, imp := range file.Imports {
		importPath := strings.Trim(imp.Path.Value, `"`)
		if importPath == "os" || importPath == "testing" {
			continue
		}
		local := importLocalName(imp)
		if local == "_" || local == "." || !usedSelectors[local] || lazySet[local] {
			continue
		}
		if importPath == "os/exec" {
			usesExec = true
		}
		if isExternalImportPath(importPath) {
			hasExternalImport = true
		}
		if imp.Name != nil {
			source.WriteString("\t" + imp.Name.Name + " " + imp.Path.Value + "\n")
		} else {
			source.WriteString("\t" + imp.Path.Value + "\n")
		}
	}
	source.WriteString(")\n")

	var strVars []string
	for _, name := range []string{
		"bin", "binDir", "gateBin", "itemBin", "wrapperBin", "viewBin",
		"testBinPath", "testDefaultTraceDir", "testRepoRoot",
	} {
		if !lazySet[name] {
			strVars = append(strVars, name)
		}
	}
	if len(strVars) > 0 {
		source.WriteString("var " + strings.Join(strVars, ", ") + " string\n")
	}

	source.WriteString(`type probeBin struct {
	name string
	dir  string
}
var probeBins []*probeBin
func newProbeBin(name string) *probeBin {
	b := &probeBin{name: name}
	probeBins = append(probeBins, b)
	return b
}
func (b *probeBin) allocate() {
	dir, err := os.MkdirTemp("", "testbin-"+b.name+"-")
	if err != nil {
		panic(err)
	}
	b.dir = dir
}
func (b *probeBin) Cleanup() {
	if b.dir != "" {
		_ = os.RemoveAll(b.dir)
		b.dir = ""
	}
}
`)
	for _, name := range lazyBins {
		source.WriteString("var " + name + " = newProbeBin(\"" + name + "\")\n")
	}
	if usesCleanupBuiltUtilities {
		source.WriteString("var probeBuiltUtility = newProbeBin(\"builtUtility\")\n")
		source.WriteString("func cleanupBuiltUtilities() { probeBuiltUtility.Cleanup() }\n")
	}
	if usesCleanupTemplates {
		source.WriteString("var probeTemplateDir = newProbeBin(\"template\")\n")
		source.WriteString("func cleanupTemplates() { probeTemplateDir.Cleanup() }\n")
	}
	if usesSiblingBinaries {
		source.WriteString("var siblingBinaries = map[string]*probeBin{\"sibling\": newProbeBin(\"sibling\")}\n")
	}

	// Model directories created by tests in other files before runTests cleans them up.
	cleanupDirs := []struct{ name, prefix string }{
		{"charterTemplateDir", "tillr-item-charter-"},
		{"judgeCandidateRoot", "judge-candidate-"},
	}
	for _, dir := range cleanupDirs {
		if usedIdents[dir.name] {
			fmt.Fprintf(&source, "var %s string\n", dir.name)
		}
	}

	source.WriteString(`type suite struct{}
func (*suite) Run() int {
	if os.Getenv("RUN_OUTPUT_HELPER") != "1" && os.Getenv("TILLR_HELPER_KILL") == "" {
		for _, b := range probeBins {
			b.allocate()
		}
`)
	for _, dir := range cleanupDirs {
		if usedIdents[dir.name] {
			fmt.Fprintf(&source, `		{
			dir, err := os.MkdirTemp("", %q)
			if err != nil {
				panic(err)
			}
			%s = dir
		}
`, dir.prefix, dir.name)
		}
	}
	source.WriteString(`	}
	switch os.Getenv("PROBE_MODE") {
	case "fail":
		return 7
	case "panic":
		panic("cleanup probe")
	}
	return 0
}
func Run() { TestMain(&suite{}) }
`)
	for _, gen := range extractedConsts {
		var body bytes.Buffer
		if err := printer.Fprint(&body, fset, gen); err != nil {
			t.Fatal(err)
		}
		source.WriteString(body.String())
		source.WriteString("\n")
	}
	for _, fn := range extracted {
		var body bytes.Buffer
		if err := printer.Fprint(&body, fset, fn); err != nil {
			t.Fatal(err)
		}
		source.WriteString(strings.ReplaceAll(body.String(), "*testing.M", "*suite"))
		source.WriteString("\n")
	}
	return source.String(), usesExec, hasExternalImport
}

// fileDeclaredNames returns the top-level names the test file declares or imports.
func fileDeclaredNames(file *ast.File) map[string]bool {
	declared := map[string]bool{}
	for _, imp := range file.Imports {
		declared[importLocalName(imp)] = true
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				declared[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch sp := spec.(type) {
				case *ast.ValueSpec:
					for _, id := range sp.Names {
						declared[id.Name] = true
					}
				case *ast.TypeSpec:
					declared[sp.Name.Name] = true
				}
			}
		}
	}
	return declared
}

var probeBuiltinFuncs = map[string]bool{
	"append": true, "cap": true, "clear": true, "close": true, "complex": true, "copy": true,
	"delete": true, "imag": true, "len": true, "make": true, "max": true, "min": true, "new": true,
	"panic": true, "print": true, "println": true, "real": true, "recover": true,
	"bool": true, "byte": true, "error": true, "float32": true, "float64": true, "int": true,
	"int8": true, "int16": true, "int32": true, "int64": true, "rune": true, "string": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true, "uintptr": true,
	"any": true,
}

// blockCallsForeign reports whether a block calls a function the probe does not carry,
// such as a package-level helper defined in another source file of the package.
func blockCallsForeign(block *ast.BlockStmt, declared map[string]bool) bool {
	foreign := false
	ast.Inspect(block, func(n ast.Node) bool {
		if foreign {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && !declared[id.Name] && !probeBuiltinFuncs[id.Name] {
				foreign = true
			}
		}
		return true
	})
	return foreign
}

// containsGetenv reports whether a statement reads the environment through os.Getenv.
func containsGetenv(node ast.Node) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && osCall(call, "Getenv") {
			found = true
		}
		return !found
	})
	return found
}

func buildProbeBinary(workDir, outPath, target string) error {
	var once sync.Once
	var buildErr error
	once.Do(func() {
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", outPath, target)
		cmd.Dir = workDir
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("%v\n%s", err, out)
		}
	})
	return buildErr
}

func buildExternalProbe(t *testing.T, sp probeSpec) string {
	t.Helper()
	subDir := t.TempDir()
	probeFile := filepath.Join(subDir, "probe.go")
	body := strings.Replace(sp.src, "package "+sp.pkgName, "package main", 1) + "\nfunc main() { Run() }\n"
	if err := os.WriteFile(probeFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(subDir, "probe")
	if err := buildProbeBinary(filepath.Dir(sp.path), probe, probeFile); err != nil {
		t.Fatalf("building probe: %v", err)
	}
	return probe
}

func runProbeCases(t *testing.T, name, probe, fakeGoDir string, usesExec bool) {
	t.Helper()
	cases := []struct {
		mode, build string
		code        int
	}{
		{"pass", "0", 0}, {"fail", "0", 7}, {"panic", "0", 2},
	}
	if usesExec {
		cases = append(cases, struct {
			mode, build string
			code        int
		}{"build-fail", "1", 1})
	}
	if name == "tillr-drain" {
		// The deliberately killed process helper must reuse its parent's resources.
		cases = append(cases, struct {
			mode, build string
			code        int
		}{"helper", "1", 0})
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			root := t.TempDir()
			cmd := exec.Command(probe)
			helper := "0"
			if tc.mode == "helper" {
				helper = "1"
			}
			cmd.Env = append(os.Environ(), "YOLO_DURABLE_DIR="+root, "TMPDIR="+root,
				"PATH="+fakeGoDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"PROBE_TARGET="+name,
				"PROBE_MODE="+tc.mode, "BUILD_EXIT="+tc.build, "RUN_OUTPUT_HELPER="+helper)
			out, err := cmd.CombinedOutput()
			code := 0
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					code = exit.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			if code != tc.code {
				t.Errorf("exit %d, want %d: %s", code, tc.code, out)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				t.Errorf("setup left scratch entry %s behind", entry.Name())
			}
		})
	}
}
