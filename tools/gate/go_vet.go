package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

func discoverGoModules(root string) ([]string, error) {
	matches, err := filepath.Glob(filepath.Join(root, "tools", "*", "go.mod"))
	if err != nil {
		return nil, err
	}
	var modules []string
	for _, m := range matches {
		info, err := os.Stat(m)
		if err != nil || info.IsDir() {
			continue
		}
		rel, err := filepath.Rel(root, filepath.Dir(m))
		if err != nil {
			return nil, err
		}
		modules = append(modules, filepath.ToSlash(rel))
	}
	sort.Strings(modules)
	return modules, nil
}

func goModuleReplaceGraph(root string, modules []string) (map[string]map[string]bool, map[string]map[string]bool) {
	direct := make(map[string]map[string]bool, len(modules))
	modSet := make(map[string]bool, len(modules))
	for _, m := range modules {
		direct[m] = make(map[string]bool)
		modSet[m] = true
	}
	for _, mod := range modules {
		gomod := filepath.Join(root, filepath.FromSlash(mod), "go.mod")
		raw, err := os.ReadFile(gomod)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if idx := strings.Index(line, "//"); idx >= 0 {
				line = line[:idx]
			}
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "replace ") {
				line = strings.TrimPrefix(line, "replace ")
			}
			arrow := strings.Index(line, "=>")
			if arrow < 0 {
				continue
			}
			targetFields := strings.Fields(line[arrow+2:])
			if len(targetFields) == 0 {
				continue
			}
			t0 := targetFields[0]
			if !strings.HasPrefix(t0, "./") && !strings.HasPrefix(t0, "../") {
				continue
			}
			rel := path.Clean(path.Join(mod, t0))
			if modSet[rel] && rel != mod {
				direct[rel][mod] = true
			}
		}
	}
	closure := make(map[string]map[string]bool, len(modules))
	for _, target := range modules {
		seen := make(map[string]bool)
		var stack []string
		for cur := range direct[target] {
			stack = append(stack, cur)
		}
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[cur] {
				continue
			}
			seen[cur] = true
			for next := range direct[cur] {
				stack = append(stack, next)
			}
		}
		closure[target] = seen
	}
	return direct, closure
}

func reachedGoModules(modules []string, dependents map[string]map[string]bool, changedPaths []string) []string {
	reached := make(map[string]bool)
	for _, rawPath := range changedPaths {
		p := path.Clean(filepath.ToSlash(rawPath))
		if p == "." || p == "" {
			continue
		}
		if strings.HasSuffix(strings.ToLower(p), ".md") {
			continue
		}
		isTestOnly := strings.HasSuffix(p, "_test.go")
		for _, mod := range modules {
			if p == mod || strings.HasPrefix(p, mod+"/") {
				reached[mod] = true
				if !isTestOnly {
					for dep := range dependents[mod] {
						reached[dep] = true
					}
				}
			}
		}
	}
	var out []string
	for _, mod := range modules {
		if reached[mod] {
			out = append(out, mod)
		}
	}
	return out
}

func gitChangedPathsNull(root, base, head string) ([]string, error) {
	cmd := exec.Command("git", "-C", root, "diff", "--name-only", "--no-renames", "-z", base, head, "--")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = "git diff failed"
		}
		return nil, errors.New(msg)
	}
	var paths []string
	for _, part := range bytes.Split(stdout.Bytes(), []byte{0}) {
		if len(part) > 0 {
			paths = append(paths, string(part))
		}
	}
	return paths, nil
}

func runGoVet(root, base, head string, stdout, stderr io.Writer) int {
	if err := validateBaseHead(root, base, head); err != nil {
		fmt.Fprintf(stderr, "go-vet: %v\n", err)
		return 4
	}
	modules, err := discoverGoModules(root)
	if err != nil {
		fmt.Fprintf(stderr, "go-vet: %v\n", err)
		return 4
	}
	if len(modules) == 0 {
		fmt.Fprintln(stdout, "go-vet: no Go modules found")
		return 0
	}
	changed, err := gitChangedPathsNull(root, base, head)
	if err != nil {
		fmt.Fprintf(stderr, "go-vet: %v\n", err)
		return 4
	}
	direct, dependents := goModuleReplaceGraph(root, modules)
	targets := reachedGoModules(modules, dependents, changed)
	if len(targets) == 0 {
		fmt.Fprintln(stdout, "go-vet: no affected Go modules")
		return 0
	}

	env := buildEnvFrom(os.Environ())
	args, skipped, err := vetPackageArgs(root, modules, dependents, targets, changed, env)
	if err != nil {
		fmt.Fprintf(stderr, "go-vet: %v\n", err)
		return 4
	}
	var vetTargets []string
	for _, mod := range targets {
		if skipped[mod] {
			fmt.Fprintf(stdout, "go-vet: no affected packages in %s\n", mod)
			continue
		}
		vetTargets = append(vetTargets, mod)
	}
	if len(vetTargets) == 0 {
		fmt.Fprintln(stdout, "go-vet: no affected Go packages")
		return 0
	}
	if outBytes, errBytes, err, usedWork := vetModulesWithWork(root, modules, vetTargets, args, env); usedWork {
		for _, mod := range vetTargets {
			fmt.Fprintf(stdout, "go-vet: vetting %s (%s)\n", mod, describeVetArgs(args[mod]))
		}
		if len(outBytes) > 0 {
			_, _ = stdout.Write(outBytes)
		}
		if len(errBytes) > 0 {
			_, _ = stderr.Write(errBytes)
		}
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				fmt.Fprintf(stdout, "go-vet: FAIL (%d modules, exit %d)\n", len(vetTargets), ee.ExitCode())
				return 1
			}
			fmt.Fprintf(stderr, "go-vet: could not judge: %v\n", err)
			return 4
		}
		fmt.Fprintf(stdout, "go-vet: ok (%d modules)\n", len(vetTargets))
		return 0
	}
	results := vetModulesParallelArgs(root, vetTargets, direct, args, env, goVetWorkerLimit(len(vetTargets)))

	failed := 0
	for _, mod := range vetTargets {
		res := results[mod]
		fmt.Fprintf(stdout, "go-vet: vetting %s (%s)\n", mod, describeVetArgs(args[mod]))
		if len(res.stdout) > 0 {
			_, _ = stdout.Write(res.stdout)
		}
		if len(res.stderr) > 0 {
			_, _ = stderr.Write(res.stderr)
		}
		if res.err != nil {
			var ee *exec.ExitError
			if errors.As(res.err, &ee) {
				fmt.Fprintf(stdout, "go-vet: FAIL %s (exit %d)\n", mod, ee.ExitCode())
				failed++
				continue
			}
			fmt.Fprintf(stderr, "go-vet: could not judge %s: %v\n", mod, res.err)
			return 4
		}
	}
	if failed > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "go-vet: ok (%d modules)\n", len(vetTargets))
	return 0
}

func describeVetArgs(args []string) string {
	if len(args) == 1 && args[0] == "./..." {
		return "whole module"
	}
	return fmt.Sprintf("%d packages", len(args))
}

// goListPkg is the subset of `go list -json` the affected-package computation reads.
type goListPkg struct {
	ImportPath string
	Name       string
	Dir        string
	Imports    []string
	ForTest    string
	Standard   bool
	Match      []string
}

// vetChange is one changed file, as an absolute path, with the absolute directory of the
// module that holds it.
type vetChange struct {
	Abs    string
	ModDir string
}

// basePackagePath maps a `go list -test` node (a test variant or synthetic test main) back
// to the package it belongs to.
func basePackagePath(p goListPkg) string {
	ip := p.ImportPath
	if i := strings.Index(ip, " ["); i >= 0 {
		ip = ip[:i]
		if p.ForTest != "" {
			ip = strings.TrimSuffix(ip, "_test")
		}
		return ip
	}
	if p.ForTest == "" && strings.HasSuffix(ip, ".test") {
		return strings.TrimSuffix(ip, ".test")
	}
	return ip
}

func withinDir(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// affectedVetPackages returns the import paths among own (the packages `go vet ./...` would
// cover in the module at modDir) that the changes reach: each changed package and every
// package that transitively imports it, test imports included. A test-only change reaches
// only its own package. whole reports a change inside the module that no package places, so
// the caller must vet the whole module.
func affectedVetPackages(graph []goListPkg, own []string, modDir string, changes []vetChange) (targets []string, whole bool) {
	dirPkg := make(map[string]string)
	rev := make(map[string][]string)
	plain := make(map[string][]string) // package dir -> plain node ids
	for _, n := range graph {
		if n.Standard {
			continue
		}
		if n.Dir != "" {
			dirPkg[filepath.Clean(n.Dir)] = basePackagePath(n)
			if n.ForTest == "" && !strings.Contains(n.ImportPath, " [") && !strings.HasSuffix(n.ImportPath, ".test") {
				plain[filepath.Clean(n.Dir)] = append(plain[filepath.Clean(n.Dir)], n.ImportPath)
			}
		}
		for _, imp := range n.Imports {
			rev[imp] = append(rev[imp], n.ImportPath)
		}
	}
	nodeBase := make(map[string]string, len(graph))
	for _, n := range graph {
		nodeBase[n.ImportPath] = basePackagePath(n)
	}

	affected := make(map[string]bool)
	var queue []string
	for _, c := range changes {
		dir := filepath.Dir(c.Abs)
		name := filepath.Base(c.Abs)
		d := dir
		pkg, ok := dirPkg[d]
		for !ok && d != c.ModDir && withinDir(d, c.ModDir) && !strings.HasSuffix(name, ".go") {
			d = filepath.Dir(d)
			pkg, ok = dirPkg[d]
		}
		if !ok {
			if withinDir(c.Abs, modDir) {
				return nil, true
			}
			continue
		}
		affected[pkg] = true
		if strings.HasSuffix(name, "_test.go") && d == dir {
			continue
		}
		queue = append(queue, plain[d]...)
	}
	seen := make(map[string]bool)
	for len(queue) > 0 {
		cur := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		affected[nodeBase[cur]] = true
		queue = append(queue, rev[cur]...)
	}
	for _, ip := range own {
		if affected[ip] {
			targets = append(targets, ip)
		}
	}
	sort.Strings(targets)
	return targets, false
}

func decodeGoListStream(raw []byte) ([]goListPkg, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var out []goListPkg
	for {
		var p goListPkg
		if err := dec.Decode(&p); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
}

func goListOutput(dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

// vetPackageArgs picks the `go vet` arguments for each target module: the affected
// packages, or ./... when module-wide files changed or package resolution cannot place a
// change. A module in skipped has no affected packages.
func vetPackageArgs(root string, modules []string, dependents map[string]map[string]bool, targets, changed []string, env []string) (map[string][]string, map[string]bool, error) {
	args, _, skipped, err := vetPackageArgsWithMains(root, modules, dependents, targets, changed, env)
	return args, skipped, err
}

// vetPackageArgsWithMains is like vetPackageArgs and also returns, for each target module
// whose package graph was listed, the map of main package import path -> directory.
func vetPackageArgsWithMains(root string, modules []string, dependents map[string]map[string]bool, targets, changed []string, env []string) (map[string][]string, map[string]map[string]string, map[string]bool, error) {
	absRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		absRoot = root
	}
	var moduleWide []string
	var changes []vetChange
	for _, raw := range changed {
		p := path.Clean(filepath.ToSlash(raw))
		if strings.HasSuffix(strings.ToLower(p), ".md") {
			continue
		}
		switch path.Base(p) {
		case "go.mod", "go.sum", "go.work", "go.work.sum":
			moduleWide = append(moduleWide, p)
			continue
		}
		for _, mod := range modules {
			if strings.HasPrefix(p, mod+"/") {
				changes = append(changes, vetChange{
					Abs:    filepath.Join(absRoot, filepath.FromSlash(p)),
					ModDir: filepath.Join(absRoot, filepath.FromSlash(mod)),
				})
			}
		}
	}
	wide := make(map[string]bool)
	for _, mod := range reachedGoModules(modules, dependents, moduleWide) {
		wide[mod] = true
	}

	args := make(map[string][]string, len(targets))
	mainDirs := make(map[string]map[string]string, len(targets))
	skipped := make(map[string]bool)
	whole := []string{"./..."}

	var toQuery []string
	for _, mod := range targets {
		if wide[mod] {
			args[mod] = whole
			continue
		}
		toQuery = append(toQuery, mod)
	}

	if len(toQuery) > 0 && len(changes) == 0 {
		for _, mod := range toQuery {
			skipped[mod] = true
		}
		return args, mainDirs, skipped, nil
	}

	if len(toQuery) > 0 {
		bctx := buildContextFromEnv(env)
		scanSet := make(map[string]bool, len(toQuery))
		var toScan []string
		for _, mod := range toQuery {
			if !scanSet[mod] {
				scanSet[mod] = true
				toScan = append(toScan, mod)
			}
		}
		for _, c := range changes {
			for _, mod := range modules {
				modDir := filepath.Join(absRoot, filepath.FromSlash(mod))
				if c.ModDir == modDir && !scanSet[mod] {
					scanSet[mod] = true
					toScan = append(toScan, mod)
				}
			}
		}

		type scannedMod struct {
			nodes []goListPkg
			own   []string
			mains map[string]string
			ok    bool
		}
		scanned := make(map[string]scannedMod, len(toScan))
		workers := min(6, runtime.GOMAXPROCS(0), len(toScan))
		jobs := make(chan string, len(toScan))
		for _, mod := range toScan {
			jobs <- mod
		}
		close(jobs)

		var mu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				for mod := range jobs {
					modDir := filepath.Join(absRoot, filepath.FromSlash(mod))
					nodes, own, mains, ok := scanModulePackages(modDir, bctx)
					if !ok {
						graphRaw, err := goListOutput(modDir, env, "-e", "-deps", "-test", "-json=ImportPath,Name,Dir,Imports,ForTest,Standard,Match", "./...")
						if err != nil {
							mu.Lock()
							scanned[mod] = scannedMod{ok: false}
							mu.Unlock()
							continue
						}
						graph, err := decodeGoListStream(graphRaw)
						if err != nil {
							mu.Lock()
							scanned[mod] = scannedMod{ok: false}
							mu.Unlock()
							continue
						}
						var listOwn []string
						listMains := make(map[string]string)
						for _, n := range graph {
							if len(n.Match) > 0 && n.ForTest == "" && !strings.Contains(n.ImportPath, " [") && !strings.HasSuffix(n.ImportPath, ".test") {
								listOwn = append(listOwn, n.ImportPath)
								if n.Name == "main" {
									listMains[n.ImportPath] = n.Dir
								}
							}
						}
						mu.Lock()
						scanned[mod] = scannedMod{nodes: graph, own: listOwn, mains: listMains, ok: true}
						mu.Unlock()
						continue
					}
					mu.Lock()
					scanned[mod] = scannedMod{nodes: nodes, own: own, mains: mains, ok: true}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		var combinedGraph []goListPkg
		for _, mod := range toScan {
			sm := scanned[mod]
			if sm.ok {
				combinedGraph = append(combinedGraph, sm.nodes...)
			}
		}

		for _, mod := range toQuery {
			sm := scanned[mod]
			if !sm.ok {
				args[mod] = whole
				continue
			}
			modDir := filepath.Join(absRoot, filepath.FromSlash(mod))
			pkgs, needWhole := affectedVetPackages(combinedGraph, sm.own, modDir, changes)
			switch {
			case needWhole || len(pkgs) == len(sm.own):
				args[mod] = whole
				mainDirs[mod] = sm.mains
			case len(pkgs) == 0:
				skipped[mod] = true
			default:
				args[mod] = pkgs
				mainDirs[mod] = sm.mains
			}
		}
	}
	return args, mainDirs, skipped, nil
}

func buildContextFromEnv(env []string) build.Context {
	bctx := build.Default
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		switch k {
		case "GOOS":
			if v != "" {
				bctx.GOOS = v
			}
		case "GOARCH":
			if v != "" {
				bctx.GOARCH = v
			}
		case "CGO_ENABLED":
			switch v {
			case "0":
				bctx.CgoEnabled = false
			case "1":
				bctx.CgoEnabled = true
			}
		}
	}
	return bctx
}

func readModulePath(modDir string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(modDir, "go.mod"))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "module") && len(line) > len("module") && (line[len("module")] == ' ' || line[len("module")] == '\t') {
			rest := strings.TrimSpace(line[len("module"):])
			if rest == "" {
				return "", false
			}
			if rest[0] == '"' || rest[0] == '`' {
				if u, err := strconv.Unquote(rest); err == nil {
					return u, true
				}
				return "", false
			}
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				return fields[0], true
			}
		}
	}
	return "", false
}

func scanModulePackages(modDir string, bctx build.Context) ([]goListPkg, []string, map[string]string, bool) {
	modulePath, ok := readModulePath(modDir)
	if !ok {
		return nil, nil, nil, false
	}
	type dirWork struct {
		dir     string
		goFiles []string
	}
	var dirs []dirWork
	fallback := false

	err := filepath.WalkDir(modDir, func(dir string, d fs.DirEntry, err error) error {
		if err != nil {
			fallback = true
			return filepath.SkipAll
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if dir != modDir {
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "node_modules" {
				return filepath.SkipDir
			}
			if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
				return filepath.SkipDir
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			fallback = true
			return filepath.SkipAll
		}
		var goFiles []string
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			fname := entry.Name()
			if strings.HasSuffix(fname, ".go") {
				goFiles = append(goFiles, fname)
			}
		}
		if len(goFiles) > 0 {
			dirs = append(dirs, dirWork{dir: dir, goFiles: goFiles})
		}
		return nil
	})
	if err != nil || fallback {
		return nil, nil, nil, false
	}

	type dirResult struct {
		nodes    []goListPkg
		own      string
		mainPkg  string
		mainDir  string
		fallback bool
	}
	results := make([]dirResult, len(dirs))
	if len(dirs) > 0 {
		workers := runtime.GOMAXPROCS(0)
		if workers < 1 {
			workers = 1
		}
		if workers > len(dirs) {
			workers = len(dirs)
		}
		var atomicIdx int
		var idxMu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				fset := token.NewFileSet()
				workerBctx := bctx
				for {
					idxMu.Lock()
					idx := atomicIdx
					atomicIdx++
					idxMu.Unlock()
					if idx >= len(dirs) {
						return
					}
					dw := dirs[idx]
					var (
						nonTestName    string
						intTestName    string
						extTestName    string
						hasNonTest     bool
						hasIntTest     bool
						hasExtTest     bool
						pkgImports     []string
						intTestImports []string
						extTestImports []string
						dirFallback    bool
					)
					for _, fname := range dw.goFiles {
						fullPath := filepath.Join(dw.dir, fname)
						src, err := os.ReadFile(fullPath)
						if err != nil {
							dirFallback = true
							break
						}
						curPath := fullPath
						curSrc := src
						workerBctx.OpenFile = func(p string) (io.ReadCloser, error) {
							if p == curPath {
								return io.NopCloser(bytes.NewReader(curSrc)), nil
							}
							return os.Open(p)
						}
						matched, err := workerBctx.MatchFile(dw.dir, fname)
						if err != nil {
							dirFallback = true
							break
						}
						if !matched {
							continue
						}
						f, err := parser.ParseFile(fset, fullPath, src, parser.ImportsOnly)
						if err != nil {
							dirFallback = true
							break
						}
						pkgName := f.Name.Name
						var fileImports []string
						for _, imp := range f.Imports {
							if u, err := strconv.Unquote(imp.Path.Value); err == nil {
								fileImports = append(fileImports, u)
							}
						}
						if strings.HasSuffix(fname, "_test.go") {
							if strings.HasSuffix(pkgName, "_test") {
								if extTestName != "" && extTestName != pkgName {
									dirFallback = true
									break
								}
								extTestName = pkgName
								hasExtTest = true
								extTestImports = append(extTestImports, fileImports...)
							} else {
								if intTestName != "" && intTestName != pkgName {
									dirFallback = true
									break
								}
								intTestName = pkgName
								hasIntTest = true
								intTestImports = append(intTestImports, fileImports...)
							}
						} else {
							if nonTestName != "" && nonTestName != pkgName {
								dirFallback = true
								break
							}
							nonTestName = pkgName
							hasNonTest = true
							pkgImports = append(pkgImports, fileImports...)
						}
					}
					if dirFallback {
						results[idx] = dirResult{fallback: true}
						continue
					}
					if !hasNonTest && !hasIntTest && !hasExtTest {
						continue
					}
					if hasNonTest && hasIntTest && nonTestName != intTestName {
						results[idx] = dirResult{fallback: true}
						continue
					}
					baseName := nonTestName
					if baseName == "" {
						if hasIntTest {
							baseName = intTestName
						} else {
							baseName = strings.TrimSuffix(extTestName, "_test")
						}
					}
					rel, err := filepath.Rel(modDir, dw.dir)
					if err != nil {
						results[idx] = dirResult{fallback: true}
						continue
					}
					importPath := modulePath
					if rel != "." {
						importPath = modulePath + "/" + filepath.ToSlash(rel)
					}
					var res dirResult
					res.own = importPath
					if hasNonTest && baseName == "main" {
						res.mainPkg = importPath
						res.mainDir = dw.dir
					}
					res.nodes = append(res.nodes, goListPkg{
						ImportPath: importPath,
						Name:       baseName,
						Dir:        dw.dir,
						Imports:    dedupStrings(pkgImports),
						Match:      []string{importPath},
					})
					if hasIntTest {
						combined := make([]string, 0, len(pkgImports)+len(intTestImports))
						combined = append(combined, pkgImports...)
						combined = append(combined, intTestImports...)
						res.nodes = append(res.nodes, goListPkg{
							ImportPath: importPath + " [" + importPath + ".test]",
							Name:       baseName,
							Dir:        dw.dir,
							Imports:    dedupStrings(combined),
							ForTest:    importPath,
						})
					}
					if hasExtTest {
						res.nodes = append(res.nodes, goListPkg{
							ImportPath: importPath + "_test [" + importPath + ".test]",
							Name:       extTestName,
							Dir:        dw.dir,
							Imports:    dedupStrings(extTestImports),
							ForTest:    importPath,
						})
					}
					results[idx] = res
				}
			}()
		}
		wg.Wait()
	}

	var nodes []goListPkg
	var own []string
	mains := make(map[string]string)
	for _, res := range results {
		if res.fallback {
			return nil, nil, nil, false
		}
		if res.own == "" {
			continue
		}
		own = append(own, res.own)
		if res.mainPkg != "" {
			mains[res.mainPkg] = res.mainDir
		}
		nodes = append(nodes, res.nodes...)
	}
	return nodes, own, mains, true
}

func dedupStrings(in []string) []string {
	if len(in) <= 1 {
		return in
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

type vetModuleResult struct {
	mod    string
	stdout []byte
	stderr []byte
	err    error
}

func vetModulesParallel(root string, targets []string, direct map[string]map[string]bool, env []string, maxWorkers int) map[string]vetModuleResult {
	return vetModulesParallelArgs(root, targets, direct, nil, env, maxWorkers)
}

// vetModulesParallelArgs vets each module with its entry in args, or ./... when it has none.
func goVetWorkerLimit(count int) int {
	return min(4, runtime.GOMAXPROCS(0), count)
}

func vetModulesParallelArgs(root string, targets []string, direct map[string]map[string]bool, args map[string][]string, env []string, maxWorkers int) map[string]vetModuleResult {
	maxWorkers = min(maxWorkers, runtime.GOMAXPROCS(0), len(targets))
	if maxWorkers < 1 {
		maxWorkers = 1
	}
	if maxWorkers > len(targets) {
		maxWorkers = len(targets)
	}

	targetSet := make(map[string]bool, len(targets))
	inDegree := make(map[string]int, len(targets))
	revDeps := make(map[string][]string, len(targets))
	for _, mod := range targets {
		targetSet[mod] = true
	}
	for _, mod := range targets {
		for dep := range direct[mod] {
			if targetSet[dep] && dep != mod {
				inDegree[dep]++
				revDeps[mod] = append(revDeps[mod], dep)
			}
		}
	}

	var ready []string
	for _, mod := range targets {
		if inDegree[mod] == 0 {
			ready = append(ready, mod)
		}
	}

	results := make(map[string]vetModuleResult, len(targets))
	scheduled := make(map[string]bool, len(targets))
	doneCh := make(chan vetModuleResult, len(targets))
	inFlight := 0

	launch := func(mod string) {
		scheduled[mod] = true
		inFlight++
		go func() {
			var outBuf, errBuf bytes.Buffer
			vetArgs := args[mod]
			if len(vetArgs) == 0 {
				vetArgs = []string{"./..."}
			}
			cmd := exec.Command("go", append([]string{"vet", "-p=1"}, vetArgs...)...)
			cmd.Dir = filepath.Join(root, filepath.FromSlash(mod))
			cmd.Env = env
			cmd.Stdout = &outBuf
			cmd.Stderr = &errBuf
			err := cmd.Run()
			doneCh <- vetModuleResult{
				mod:    mod,
				stdout: outBuf.Bytes(),
				stderr: errBuf.Bytes(),
				err:    err,
			}
		}()
	}

	for len(results) < len(targets) {
		// Until the first module finishes, run it alone: concurrent cold modules
		// would each compile the same shared dependencies, because Go does not
		// deduplicate in-flight build cache actions.
		limit := maxWorkers
		if len(results) == 0 {
			limit = 1
		}
		for len(ready) > 0 && inFlight < limit {
			mod := ready[0]
			ready = ready[1:]
			if !scheduled[mod] {
				launch(mod)
			}
		}
		if inFlight == 0 {
			for _, mod := range targets {
				if !scheduled[mod] {
					ready = append(ready, mod)
					break
				}
			}
			continue
		}
		res := <-doneCh
		inFlight--
		results[res.mod] = res
		for _, dep := range revDeps[res.mod] {
			inDegree[dep]--
			if inDegree[dep] == 0 && !scheduled[dep] {
				ready = append(ready, dep)
			}
		}
	}
	return results
}

func vetModulesWithWork(root string, modules, vetTargets []string, args map[string][]string, env []string) (stdout []byte, stderr []byte, err error, usedWork bool) {
	if len(vetTargets) <= 1 {
		return nil, nil, nil, false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, nil, nil, false
	}
	modPaths := make(map[string]string, len(modules))
	maxGoVer := "1.21"
	for _, mod := range modules {
		modDir := filepath.Join(absRoot, filepath.FromSlash(mod))
		mp, goVer, hasNonLocalReplace, ok := parseGoModForWork(modDir)
		if !ok || hasNonLocalReplace {
			return nil, nil, nil, false
		}
		modPaths[mod] = mp
		if compareGoVersions(goVer, maxGoVer) > 0 {
			maxGoVer = goVer
		}
	}
	vetArgs := make([]string, 0, len(vetTargets)+2)
	vetArgs = append(vetArgs, "vet", "-p=1")
	for _, mod := range vetTargets {
		mp := modPaths[mod]
		if mp == "" {
			return nil, nil, nil, false
		}
		modArgs := args[mod]
		if len(modArgs) == 0 || (len(modArgs) == 1 && modArgs[0] == "./...") {
			vetArgs = append(vetArgs, mp+"/...")
		} else {
			vetArgs = append(vetArgs, modArgs...)
		}
	}

	workDir, err := os.MkdirTemp("", "go-vet-work-*")
	if err != nil {
		return nil, nil, nil, false
	}
	defer os.RemoveAll(workDir)

	var buf strings.Builder
	buf.WriteString("go ")
	buf.WriteString(maxGoVer)
	buf.WriteString("\n\nuse (\n")
	for _, mod := range modules {
		buf.WriteString("\t")
		buf.WriteString(filepath.Join(absRoot, filepath.FromSlash(mod)))
		buf.WriteString("\n")
	}
	buf.WriteString(")\n")
	workFile := filepath.Join(workDir, "go.work")
	if err := os.WriteFile(workFile, []byte(buf.String()), 0o600); err != nil {
		return nil, nil, nil, false
	}

	cmd := exec.Command("go", vetArgs...)
	cmd.Dir = absRoot
	cmd.Env = withEnvVar(env, "GOWORK", workFile)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	runErr := cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), runErr, true
}

func parseGoModForWork(modDir string) (modulePath, goVer string, hasNonLocalReplace, ok bool) {
	raw, err := os.ReadFile(filepath.Join(modDir, "go.mod"))
	if err != nil {
		return "", "", false, false
	}
	goVer = "1.21"
	inReplaceBlock := false
	for _, line := range strings.Split(string(raw), "\n") {
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if inReplaceBlock {
			if line == ")" {
				inReplaceBlock = false
				continue
			}
			if replaceHasNonLocalTarget(line) {
				hasNonLocalReplace = true
			}
			continue
		}
		if strings.HasPrefix(line, "replace") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "replace"))
			if strings.HasPrefix(rest, "(") {
				inReplaceBlock = true
				continue
			}
			if replaceHasNonLocalTarget(rest) {
				hasNonLocalReplace = true
			}
			continue
		}
		if strings.HasPrefix(line, "module") && len(line) > len("module") && (line[len("module")] == ' ' || line[len("module")] == '\t') {
			rest := strings.TrimSpace(line[len("module"):])
			if rest != "" {
				if rest[0] == '"' || rest[0] == '`' {
					if u, err := strconv.Unquote(rest); err == nil {
						modulePath = u
					}
				} else if fields := strings.Fields(rest); len(fields) > 0 {
					modulePath = fields[0]
				}
			}
			continue
		}
		if strings.HasPrefix(line, "go") && len(line) > len("go") && (line[len("go")] == ' ' || line[len("go")] == '\t') {
			if fields := strings.Fields(line[len("go"):]); len(fields) > 0 {
				goVer = fields[0]
			}
		}
	}
	if modulePath == "" {
		return "", "", false, false
	}
	return modulePath, goVer, hasNonLocalReplace, true
}

func replaceHasNonLocalTarget(line string) bool {
	arrow := strings.Index(line, "=>")
	if arrow < 0 {
		return false
	}
	fields := strings.Fields(line[arrow+2:])
	if len(fields) == 0 {
		return false
	}
	t0 := fields[0]
	return !strings.HasPrefix(t0, "./") && !strings.HasPrefix(t0, "../") && !filepath.IsAbs(t0)
}

func compareGoVersions(a, b string) int {
	pa := parseGoVersionParts(a)
	pb := parseGoVersionParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] < pb[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func parseGoVersionParts(v string) [3]int {
	var parts [3]int
	for i, seg := range strings.SplitN(v, ".", 3) {
		n := 0
		for j := 0; j < len(seg); j++ {
			if seg[j] < '0' || seg[j] > '9' {
				break
			}
			n = n*10 + int(seg[j]-'0')
		}
		parts[i] = n
	}
	return parts
}

func withEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		if !strings.HasPrefix(e, prefix) {
			out = append(out, e)
		}
	}
	return append(out, prefix+value)
}

func cmdGoVet(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "go-vet: supply base and head arguments")
		return 4
	}
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "go-vet: %v\n", err)
		return 4
	}
	return runGoVet(root, args[0], args[1], os.Stdout, os.Stderr)
}
