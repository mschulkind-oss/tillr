package main

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// buildPackages compiles the named packages of one module the way the whole-module
// build does: it compiles every package and its test files without running a test or
// linking, then links only the main packages that cannot be judged by compilation alone.
// pkgs is a list of import paths, or "./..." for the whole module.
func buildPackages(module string, pkgs []string, scratch string, runCmd goCommandFunc) (int, string, error) {
	return buildPackagesWithMains(module, pkgs, nil, scratch, runCmd)
}

func buildPackagesWithMains(module string, pkgs []string, mainDirs map[string]string, scratch string, runCmd goCommandFunc) (int, string, error) {
	return buildPackagesWithTool(module, pkgs, mainDirs, scratch, runCmd, stableToolexecPath)
}

func buildPackagesWithTool(module string, pkgs []string, mainDirs map[string]string, scratch string, runCmd goCommandFunc, toolPath func() (string, error)) (int, string, error) {
	if runCmd == nil {
		runCmd = defaultGoCommand
	}
	env := buildEnvFrom(os.Environ())

	toolexecPath, err := toolPath()
	if err != nil {
		return 0, "", err
	}
	testArgs := append([]string{"go", "test", "-ldflags=-s -w", "-exec", "true", "-vet=off", "-toolexec", toolexecPath}, pkgs...)
	testCode, testOut, testErr, err := runCmd(testArgs, module, env)
	if err != nil {
		return 0, "", err
	}
	if testCode != 0 {
		return testCode, testOut + testErr, nil
	}

	var mains []string
	switch {
	case mainDirs != nil && len(pkgs) == 1 && pkgs[0] == "./...":
		for pkg, dir := range mainDirs {
			if pkg != "" && (dir == "" || mainPackageNeedsLink(dir)) {
				mains = append(mains, pkg)
			}
		}
	case mainDirs != nil:
		for _, pkg := range pkgs {
			if dir, ok := mainDirs[pkg]; ok && (dir == "" || mainPackageNeedsLink(dir)) {
				mains = append(mains, pkg)
			}
		}
	case len(pkgs) == 1 && pkgs[0] == "./...":
		mains = findMainPackageTargets(module)
	default:
		listArgs := append([]string{"go", "list", "-f", `{{if eq .Name "main"}}{{.ImportPath}}	{{.Dir}}{{end}}`}, pkgs...)
		listCode, listOut, listErr, err := runCmd(listArgs, module, env)
		if err != nil {
			return 0, "", err
		}
		if listCode != 0 {
			return listCode, listOut + listErr, nil
		}
		for _, line := range splitLines(listOut) {
			pkg, dir, _ := strings.Cut(line, "\t")
			if pkg != "" && (dir == "" || mainPackageNeedsLink(dir)) {
				mains = append(mains, pkg)
			}
		}
	}
	if len(mains) > 0 {
		outputDir, err := os.MkdirTemp(scratch, "gate-go-build-")
		if err != nil {
			return 0, "", err
		}
		defer os.RemoveAll(outputDir)
		buildArgs := append([]string{"go", "build", "-ldflags=-s -w", "-o", outputDir}, mains...)
		buildCode, buildOut, buildErr, err := runCmd(buildArgs, module, env)
		if err != nil {
			return 0, "", err
		}
		if buildCode != 0 {
			return buildCode, buildOut + buildErr, nil
		}
	}
	return 0, testOut + testErr, nil
}

// At a stall every remaining module has an incoming edge. The last DFS root
// is in a source cycle: any other component that could reach it would have
// visited it earlier. Only the sorted root order matters, not edge order.
func sourceCycleModule(targets []string, revDeps map[string][]string, scheduled map[string]bool) string {
	seen := make(map[string]bool)
	var visit func(string)
	visit = func(m string) {
		seen[m] = true
		for _, dep := range revDeps[m] {
			if !scheduled[dep] && !seen[dep] {
				visit(dep)
			}
		}
	}
	var root string
	for _, m := range targets {
		if !scheduled[m] && !seen[m] {
			root = m
			visit(m)
		}
	}
	return root
}

// runGoBuildChange compiles, test files included, the Go packages that base..head
// changes and every package that transitively imports one (across modules joined by a
// local replace). A change that no package places, or a go.mod, go.sum, go.work or
// go.work.sum change, widens to the whole module (or every module for go.work files).
// Whole-tree compilation is the separate `go-build-tree` check.
func runGoBuildChange(root, base, head, scratch string, runCmd goCommandFunc, stdout, stderr io.Writer) int {
	return runGoBuildChangeWithTool(root, base, head, scratch, runCmd, stableToolexecPath, stdout, stderr)
}

func runGoBuildChangeWithTool(root, base, head, scratch string, runCmd goCommandFunc, toolPath func() (string, error), stdout, stderr io.Writer) int {
	if err := validateBaseHead(root, base, head); err != nil {
		fmt.Fprintf(stderr, "go-build: %v\n", err)
		return 4
	}
	modules, err := discoverGoModules(root)
	if err != nil {
		fmt.Fprintf(stderr, "go-build: %v\n", err)
		return 4
	}
	changed, err := gitChangedPathsNull(root, base, head)
	if err != nil {
		fmt.Fprintf(stderr, "go-build: %v\n", err)
		return 4
	}
	direct, dependents := goModuleReplaceGraph(root, modules)
	targets := reachedGoModules(modules, dependents, changed)
	for _, p := range changed {
		if b := path.Base(p); path.Dir(p) == "." && (b == "go.work" || b == "go.work.sum") {
			targets = modules
			break
		}
	}
	if len(targets) == 0 {
		fmt.Fprintln(stdout, "go-build: no affected Go modules")
		return 0
	}
	env := buildEnvFrom(os.Environ())
	args, mainDirs, skipped, err := vetPackageArgsWithMains(root, modules, dependents, targets, changed, env)
	if err != nil {
		fmt.Fprintf(stderr, "go-build: %v\n", err)
		return 4
	}
	var buildTargets []string
	for _, mod := range targets {
		if !skipped[mod] {
			buildTargets = append(buildTargets, mod)
		}
	}

	type modResult struct {
		code int
		out  string
		err  error
	}
	results := make(map[string]modResult, len(buildTargets))
	if len(buildTargets) > 0 {
		targetSet := make(map[string]bool, len(buildTargets))
		inDegree := make(map[string]int, len(buildTargets))
		revDeps := make(map[string][]string, len(buildTargets))
		for _, m := range buildTargets {
			targetSet[m] = true
		}
		for _, m := range buildTargets {
			for dep := range direct[m] {
				if targetSet[dep] && dep != m {
					inDegree[dep]++
					revDeps[m] = append(revDeps[m], dep)
				}
			}
		}
		var ready []string
		for _, m := range buildTargets {
			if inDegree[m] == 0 {
				ready = append(ready, m)
			}
		}
		type modDone struct {
			mod string
			res modResult
		}
		doneCh := make(chan modDone, len(buildTargets))
		scheduled := make(map[string]bool, len(buildTargets))
		inFlight := 0
		maxWorkers := min(4, runtime.GOMAXPROCS(0), len(buildTargets))
		launch := func(m string) {
			scheduled[m] = true
			inFlight++
			go func(mod string) {
				pkgs := args[mod]
				if len(pkgs) == 0 {
					pkgs = []string{"./..."}
				}
				code, out, err := buildPackagesWithTool(filepath.Join(root, filepath.FromSlash(mod)), pkgs, mainDirs[mod], scratch, runCmd, toolPath)
				doneCh <- modDone{mod: mod, res: modResult{code: code, out: out, err: err}}
			}(m)
		}
		for len(results) < len(buildTargets) {
			for len(ready) > 0 && inFlight < maxWorkers {
				m := ready[0]
				ready = ready[1:]
				if !scheduled[m] {
					launch(m)
				}
			}
			if inFlight == 0 {
				ready = append(ready, sourceCycleModule(buildTargets, revDeps, scheduled))
				continue
			}
			d := <-doneCh
			inFlight--
			results[d.mod] = d.res
			for _, dep := range revDeps[d.mod] {
				inDegree[dep]--
				if inDegree[dep] == 0 && !scheduled[dep] {
					ready = append(ready, dep)
				}
			}
		}
	}

	failed := 0
	built := 0
	for _, mod := range targets {
		if skipped[mod] {
			fmt.Fprintf(stdout, "go-build: no affected packages in %s\n", mod)
			continue
		}
		res := results[mod]
		if res.err != nil {
			fmt.Fprintf(stderr, "go-build: could not judge %s: %v\n", mod, res.err)
			return 4
		}
		pkgs := args[mod]
		if len(pkgs) == 0 {
			pkgs = []string{"./..."}
		}
		fmt.Fprintf(stdout, "go-build: compiling %s (%s)\n", mod, describeVetArgs(pkgs))
		if res.code != 0 {
			fmt.Fprintf(stdout, "go-build: FAIL %s (exit %d)\n%s", mod, res.code, res.out)
			if res.out != "" && !strings.HasSuffix(res.out, "\n") {
				fmt.Fprintln(stdout)
			}
			failed++
			continue
		}
		built++
	}
	if failed > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "go-build: ok (%d modules)\n", built)
	return 0
}

func cmdGoBuild(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "go-build: supply base and head arguments")
		return 4
	}
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "go-build: %v\n", err)
		return 4
	}
	scratch := os.Getenv("YOLO_DURABLE_DIR")
	if scratch == "" {
		fmt.Fprintln(os.Stderr, "go-build: could not judge: YOLO_DURABLE_DIR is not set")
		return 4
	}
	return runGoBuildChange(root, args[0], args[1], scratch, nil, os.Stdout, os.Stderr)
}
