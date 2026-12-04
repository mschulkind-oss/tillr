package main

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// buildPackages compiles the named packages of one module the way the whole-module
// build does: it compiles every package and its test files without running a test or
// linking, then links only the main packages that cannot be judged by compilation alone.
// pkgs is a list of import paths, or "./..." for the whole module.
func buildPackages(module string, pkgs []string, scratch string, runCmd goCommandFunc) (int, string, error) {
	if runCmd == nil {
		runCmd = defaultGoCommand
	}
	env := buildEnvFrom(os.Environ())
	outputDir, err := os.MkdirTemp(scratch, "gate-go-build-")
	if err != nil {
		return 0, "", err
	}
	defer os.RemoveAll(outputDir)

	toolexecPath, err := stableToolexecPath()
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

	listArgs := append([]string{"go", "list", "-f", `{{if eq .Name "main"}}{{.ImportPath}}	{{.Dir}}{{end}}`}, pkgs...)
	listCode, listOut, listErr, err := runCmd(listArgs, module, env)
	if err != nil {
		return 0, "", err
	}
	if listCode != 0 {
		return listCode, listOut + listErr, nil
	}
	var mains []string
	for _, line := range splitLines(listOut) {
		pkg, dir, _ := strings.Cut(line, "\t")
		if pkg != "" && (dir == "" || mainPackageNeedsLink(dir)) {
			mains = append(mains, pkg)
		}
	}
	if len(mains) > 0 {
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

// runGoBuildChange compiles, test files included, the Go packages that base..head
// changes and every package that transitively imports one (across modules joined by a
// local replace). A change that no package places, or a go.mod, go.sum, go.work or
// go.work.sum change, widens to the whole module (or every module for go.work files).
// Whole-tree compilation is the separate `go-build-tree` check.
func runGoBuildChange(root, base, head, scratch string, runCmd goCommandFunc, stdout, stderr io.Writer) int {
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
	_, dependents := goModuleReplaceGraph(root, modules)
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
	args, skipped, err := vetPackageArgs(root, modules, dependents, targets, changed, env)
	if err != nil {
		fmt.Fprintf(stderr, "go-build: %v\n", err)
		return 4
	}
	failed := 0
	built := 0
	for _, mod := range targets {
		if skipped[mod] {
			fmt.Fprintf(stdout, "go-build: no affected packages in %s\n", mod)
			continue
		}
		pkgs := args[mod]
		if len(pkgs) == 0 {
			pkgs = []string{"./..."}
		}
		code, out, err := buildPackages(filepath.Join(root, filepath.FromSlash(mod)), pkgs, scratch, runCmd)
		if err != nil {
			fmt.Fprintf(stderr, "go-build: could not judge %s: %v\n", mod, err)
			return 4
		}
		fmt.Fprintf(stdout, "go-build: compiling %s (%s)\n", mod, describeVetArgs(pkgs))
		if code != 0 {
			fmt.Fprintf(stdout, "go-build: FAIL %s (exit %d)\n%s", mod, code, out)
			if out != "" && !strings.HasSuffix(out, "\n") {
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
