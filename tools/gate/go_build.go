package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/checkresult"
)

var goToolDirs = []string{
	"tools/tillr", "tools/tillr-bridge", "tools/tillr-store", "tools/tillr-item",
	"tools/tillr-run", "tools/tillr-gate", "tools/tillr-view", "tools/tillr-land",
	"tools/tillr-loop", "tools/tillr-drain", "tools/tillr-cli", "tools/tillr-watch", "tools/tillr-trace",
	"tools/tillr-roll", "tools/gate", "tools/statemap",
}

var goBuildCodePaths = []string{
	"tools/gate/go_build.go",
	"tools/gate/change_common.go",
	"tools/gate/roadmap_sections.go",
	"tools/gate/main.go",
	"tools/gate/repo-gate",
}

var (
	testStatusLineRe = regexp.MustCompile(`^(ok|\?)\s+(\S+)\s+(\(cached\)|[\d.]+s|\[no test files\])(?:\s.*)?$`)
	testCoverLineRe  = regexp.MustCompile(`^(\S+)\t+coverage: (?:0(?:\.0+)?% of statements|\[no statements\])$`)
)

type goCommandFunc func(args []string, dir string, env []string) (int, string, string, error)

var defaultGoCommand goCommandFunc = func(args []string, dir string, env []string) (int, string, string, error) {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			return 0, "", "", err
		}
	}
	return code, stdout.String(), stderr.String(), nil
}

func buildEnvFrom(baseEnv []string) []string {
	var out []string
	goflags := ""
	for _, e := range baseEnv {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		if k == "CGO_ENABLED" || k == "LAND_BATCH_LIMIT" {
			continue
		}
		if k == "GOFLAGS" {
			goflags = v
			continue
		}
		out = append(out, e)
	}
	out = append(out, "CGO_ENABLED=0")
	if goflags != "" {
		out = append(out, "GOFLAGS="+goflags+" -trimpath")
	} else {
		out = append(out, "GOFLAGS=-trimpath")
	}
	return out
}

func testCacheEvidence(stdout string) map[string]string {
	cache := make(map[string]string)
	for _, line := range splitLines(stdout) {
		hasPkgField := false
		pkgField := ""
		if strings.HasPrefix(line, "{") {
			var event struct {
				Action  string `json:"Action"`
				Test    string `json:"Test"`
				Package string `json:"Package"`
				Output  string `json:"Output"`
			}
			if json.Unmarshal([]byte(line), &event) != nil {
				continue
			}
			if event.Action != "output" || event.Test != "" || event.Package == "" {
				continue
			}
			hasPkgField = true
			pkgField = event.Package
			line = strings.TrimRight(event.Output, "\n")
		}
		if m := testStatusLineRe.FindStringSubmatch(line); m != nil {
			status, pkg, detail := m[1], m[2], m[3]
			if hasPkgField && pkg != pkgField {
				continue
			}
			if status == "?" && detail == "[no test files]" {
				cache[pkg] = "not-applicable"
			} else if status == "ok" && detail != "[no test files]" {
				if detail == "(cached)" {
					cache[pkg] = "hit"
				} else {
					cache[pkg] = "miss"
				}
			}
		} else if m := testCoverLineRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			if !hasPkgField || pkgField == m[1] {
				cache[m[1]] = "not-applicable"
			}
		}
	}
	return cache
}

type packageEvidence struct {
	ImportPath string `json:"import_path"`
	TestCache  string `json:"test_cache"`
}

type moduleEvidence struct {
	Module    string            `json:"module"`
	Execution string            `json:"execution"`
	Mode      string            `json:"mode,omitempty"`
	Discovery string            `json:"discovery,omitempty"`
	Packages  []packageEvidence `json:"packages,omitempty"`
}

func writeGoBuildEvidence(outPath string, modules []moduleEvidence) {
	f, err := os.CreateTemp(filepath.Dir(outPath), ".evidence-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "go-build: could not record package evidence: %v\n", err)
		return
	}
	tmpName := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	data, err := json.Marshal(modules)
	if err != nil {
		_ = f.Close()
		fmt.Fprintf(os.Stderr, "go-build: could not record package evidence: %v\n", err)
		return
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		fmt.Fprintf(os.Stderr, "go-build: could not record package evidence: %v\n", err)
		return
	}
	if err := f.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "go-build: could not record package evidence: %v\n", err)
		return
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		fmt.Fprintf(os.Stderr, "go-build: could not record package evidence: %v\n", err)
		return
	}
	cleanup = false
}

func mainPackageNeedsLink(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	bctx := build.Default
	bctx.CgoEnabled = false
	fset := token.NewFileSet()
	sawMainPkg := false
	hasMainFunc := false
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		matched, err := bctx.MatchFile(dir, name)
		if err != nil {
			return true
		}
		if !matched {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return true
		}
		if f.Name.Name != "main" {
			continue
		}
		sawMainPkg = true
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				if strings.HasPrefix(c.Text, "//go:linkname") {
					return true
				}
			}
		}
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "main" {
				hasMainFunc = true
			}
		}
	}
	return sawMainPkg && !hasMainFunc
}

func findMainPackageTargets(module string) []string {
	var targets []string
	_ = filepath.WalkDir(module, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if p != module && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "node_modules") {
			return filepath.SkipDir
		}
		if p != module {
			if info, err := os.Stat(filepath.Join(p, "go.mod")); err == nil && !info.IsDir() {
				return filepath.SkipDir
			}
		}
		if mainPackageNeedsLink(p) {
			rel, err := filepath.Rel(module, p)
			if err != nil {
				targets = append(targets, p)
			} else if rel == "." {
				targets = append(targets, ".")
			} else {
				targets = append(targets, "./"+filepath.ToSlash(rel))
			}
		}
		return nil
	})
	return targets
}

const toolexecScript = "#!/bin/sh\ntool=$1\nshift\ncase ${tool##*/} in\nlink|link.exe)\n  for a in \"$@\"; do\n    case $a in\n    -V*) exec \"$tool\" \"$@\" ;;\n    esac\n  done\n  while [ $# -gt 0 ]; do\n    case $1 in\n    -o) shift; : > \"$1\"; exit 0 ;;\n    esac\n    shift\n  done\n  exit 0\n  ;;\nesac\nexec \"$tool\" \"$@\"\n"

// stableToolexecPath installs the no-op-link -toolexec wrapper at a path that
// depends only on its content, so the path go hashes into every GOCACHE action
// ID is the same on every run. Installation is atomic (temp file + rename) and
// the file is never removed, so concurrent runs are safe.
func stableToolexecPath() (string, error) {
	sum := sha256.Sum256([]byte(toolexecScript))
	name := "toolexec-noop-link-" + hex.EncodeToString(sum[:8]) + ".sh"
	var bases []string
	if c := os.Getenv("GOCACHE"); c != "" && c != "off" && filepath.IsAbs(c) {
		bases = append(bases, c)
	}
	if c, err := os.UserCacheDir(); err == nil {
		bases = append(bases, filepath.Join(c, "tillr-gate"))
	}
	bases = append(bases, filepath.Join(os.TempDir(), "tillr-gate-toolexec"))
	var lastErr error
	for _, base := range bases {
		dir := filepath.Join(base, "toolexec")
		path := filepath.Join(dir, name)
		if existing, err := os.ReadFile(path); err == nil && string(existing) == toolexecScript {
			return path, nil
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			lastErr = err
			continue
		}
		tmp, err := os.CreateTemp(dir, ".toolexec-*")
		if err != nil {
			lastErr = err
			continue
		}
		_, werr := tmp.WriteString(toolexecScript)
		cerr := tmp.Close()
		if werr == nil && cerr == nil {
			werr = os.Chmod(tmp.Name(), 0o755)
		}
		if werr != nil || cerr != nil {
			os.Remove(tmp.Name())
			lastErr = errors.Join(werr, cerr)
			continue
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			os.Remove(tmp.Name())
			lastErr = err
			continue
		}
		return path, nil
	}
	return "", lastErr
}

func buildModule(module, scratch string, runCmd goCommandFunc, evidence *moduleEvidence, publish func(moduleEvidence)) (int, string, error) {
	if runCmd == nil {
		runCmd = defaultGoCommand
	}
	env := buildEnvFrom(os.Environ())
	outputDir, err := os.MkdirTemp(scratch, "gate-go-build-")
	if err != nil {
		return 0, "", err
	}
	defer os.RemoveAll(outputDir)

	type listRow struct {
		isMain bool
		pkg    string
		dir    string
	}
	var rows []listRow
	if evidence != nil {
		listArgs := []string{"go", "list", "-f", `{{if eq .Name "main"}}M{{end}}	{{.ImportPath}}	{{.Dir}}`, "./..."}
		listCode, listOut, listErr, err := runCmd(listArgs, module, env)
		if err != nil {
			return 0, "", err
		}
		complete := listOut
		if listCode != 0 {
			if idx := strings.LastIndex(listOut, "\n"); idx >= 0 {
				complete = listOut[:idx]
			} else {
				complete = ""
			}
		}
		for _, line := range splitLines(complete) {
			marker, rest, _ := strings.Cut(line, "\t")
			pkg, dir, _ := strings.Cut(rest, "\t")
			if pkg != "" {
				rows = append(rows, listRow{isMain: marker == "M", pkg: pkg, dir: dir})
			}
		}
		evidence.Mode = "compile-only"
		if listCode != 0 {
			evidence.Discovery = "partial"
		} else {
			evidence.Discovery = "complete"
		}
		pkgs := make([]packageEvidence, 0, len(rows))
		for _, r := range rows {
			pkgs = append(pkgs, packageEvidence{ImportPath: r.pkg, TestCache: "not-started"})
		}
		evidence.Packages = pkgs
		if publish != nil {
			publish(*evidence)
		}
		if listCode != 0 {
			return listCode, listOut + listErr, nil
		}
		for i := range evidence.Packages {
			evidence.Packages[i].TestCache = "unknown"
		}
		if publish != nil {
			publish(*evidence)
		}
	}

	toolexecPath, err := stableToolexecPath()
	if err != nil {
		return 0, "", err
	}

	testArgs := []string{"go", "test", "-ldflags=-s -w", "-exec", "true", "-vet=off", "-toolexec", toolexecPath, "./..."}
	testCode, testOut, testErr, err := runCmd(testArgs, module, env)
	if err != nil {
		return 0, "", err
	}
	if evidence != nil {
		cache := testCacheEvidence(testOut)
		for i := range evidence.Packages {
			if status, ok := cache[evidence.Packages[i].ImportPath]; ok {
				evidence.Packages[i].TestCache = status
			} else {
				evidence.Packages[i].TestCache = "unknown"
			}
		}
	}
	if testCode != 0 {
		return testCode, testOut + testErr, nil
	}

	var mains []string
	if evidence != nil {
		for _, r := range rows {
			if r.isMain && (r.dir == "" || mainPackageNeedsLink(r.dir)) {
				mains = append(mains, r.pkg)
			}
		}
	} else {
		mains = findMainPackageTargets(module)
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

func goMetadata(root string, env []string, runCmd goCommandFunc) (map[string]string, string, error) {
	if runCmd == nil {
		runCmd = defaultGoCommand
	}
	code, out, errOut, err := runCmd([]string{"go", "env", "-json"}, root, env)
	if err != nil {
		return nil, "", err
	}
	vCode, vOut, vErr, err := runCmd([]string{"go", "version"}, root, env)
	if err != nil {
		return nil, "", err
	}
	if code != 0 || vCode != 0 {
		return nil, "", fmt.Errorf("could not read Go's effective environment/version: %s%s", errOut, vErr)
	}
	var settings map[string]string
	if err := json.Unmarshal([]byte(out), &settings); err != nil {
		return nil, "", err
	}
	for _, name := range []string{"GOMOD", "GOTMPDIR", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV", "GOROOT", "GOTOOLDIR", "GOGCCFLAGS"} {
		delete(settings, name)
	}
	return settings, vOut, nil
}

func stripGoModComment(line string) string {
	inDouble := false
	inBacktick := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '`' && !inDouble {
			inBacktick = !inBacktick
			continue
		}
		if c == '"' && !inBacktick {
			if i == 0 || line[i-1] != '\\' {
				inDouble = !inDouble
			}
			continue
		}
		if !inDouble && !inBacktick && c == '/' && i+1 < len(line) && line[i+1] == '/' {
			return line[:i]
		}
	}
	return line
}

func parseGoModTokens(s string) ([]string, bool) {
	var tokens []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '"' || s[i] == '`' {
			quote := s[i]
			start := i
			i++
			for i < len(s) && s[i] != quote {
				if quote == '"' && s[i] == '\\' && i+1 < len(s) {
					i += 2
					continue
				}
				i++
			}
			if i >= len(s) {
				return nil, false
			}
			i++
			raw := s[start:i]
			if quote == '"' {
				var unquoted string
				if err := json.Unmarshal([]byte(raw), &unquoted); err != nil {
					return nil, false
				}
				tokens = append(tokens, unquoted)
			} else {
				tokens = append(tokens, raw[1:len(raw)-1])
			}
			continue
		}
		start := i
		for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '\r' {
			i++
		}
		tokens = append(tokens, s[start:i])
	}
	return tokens, true
}

func parseLocalReplacesFromGoMod(data []byte) ([]string, bool) {
	var rels []string
	inBlock := false
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(stripGoModComment(rawLine))
		if line == "" {
			continue
		}
		parseSpec := func(spec string) bool {
			_, right, ok := strings.Cut(spec, "=>")
			if !ok {
				return false
			}
			tokens, ok := parseGoModTokens(right)
			if !ok || len(tokens) == 0 || len(tokens) > 2 {
				return false
			}
			if len(tokens) == 1 && tokens[0] != "" {
				rels = append(rels, tokens[0])
			}
			return true
		}
		if inBlock {
			if line == ")" {
				inBlock = false
				continue
			}
			if !parseSpec(line) {
				return nil, false
			}
			continue
		}
		if strings.HasPrefix(line, "replace") && (len(line) == 7 || line[7] == ' ' || line[7] == '\t' || line[7] == '(') {
			rest := strings.TrimSpace(line[len("replace"):])
			if rest == "(" {
				inBlock = true
				continue
			}
			if strings.HasPrefix(rest, "(") {
				return nil, false
			}
			if !parseSpec(rest) {
				return nil, false
			}
		}
	}
	if inBlock {
		return nil, false
	}
	return rels, true
}

func localReplaces(module string, env []string, runCmd goCommandFunc) ([]string, bool) {
	data, err := os.ReadFile(filepath.Join(module, "go.mod"))
	if err != nil {
		return nil, false
	}
	if rels, ok := parseLocalReplacesFromGoMod(data); ok {
		return rels, true
	}
	if runCmd == nil {
		runCmd = defaultGoCommand
	}
	code, out, _, err := runCmd([]string{"go", "mod", "edit", "-json"}, module, env)
	if err != nil || code != 0 {
		return nil, false
	}
	var parsed struct {
		Replace []struct {
			New struct {
				Path    string `json:"Path"`
				Version string `json:"Version"`
			} `json:"New"`
		} `json:"Replace"`
	}
	if json.Unmarshal([]byte(out), &parsed) != nil {
		return nil, false
	}
	var rels []string
	for _, r := range parsed.Replace {
		if r.New.Version == "" && r.New.Path != "" {
			rels = append(rels, r.New.Path)
		}
	}
	return rels, true
}

func dependencyWaves(modules []string, moduleDeps map[string][]string) [][]string {
	if len(modules) == 0 {
		return nil
	}
	if len(modules) == 1 {
		return [][]string{{modules[0]}}
	}
	byResolved := make(map[string]string, len(modules))
	for _, m := range modules {
		if abs, err := filepath.Abs(m); err == nil {
			byResolved[abs] = m
		}
	}
	deps := make(map[string][]string, len(modules))
	for _, m := range modules {
		abs, _ := filepath.Abs(m)
		for _, target := range moduleDeps[abs] {
			if targetMod, ok := byResolved[target]; ok && target != abs {
				deps[m] = append(deps[m], targetMod)
			}
		}
	}

	index := make(map[string]int)
	lowlink := make(map[string]int)
	onStack := make(map[string]bool)
	var stack []string
	var sccs [][]string
	counter := 0

	var strongconnect func(node string)
	strongconnect = func(node string) {
		index[node] = counter
		lowlink[node] = counter
		counter++
		stack = append(stack, node)
		onStack[node] = true
		for _, dep := range deps[node] {
			if _, seen := index[dep]; !seen {
				strongconnect(dep)
				if lowlink[dep] < lowlink[node] {
					lowlink[node] = lowlink[dep]
				}
			} else if onStack[dep] {
				if index[dep] < lowlink[node] {
					lowlink[node] = index[dep]
				}
			}
		}
		if lowlink[node] == index[node] {
			var comp []string
			for {
				member := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[member] = false
				comp = append(comp, member)
				if member == node {
					break
				}
			}
			sccs = append(sccs, comp)
		}
	}

	for _, m := range modules {
		if _, seen := index[m]; !seen {
			strongconnect(m)
		}
	}

	sccOf := make(map[string]int, len(modules))
	for idx, comp := range sccs {
		for _, m := range comp {
			sccOf[m] = idx
		}
	}
	sccLevel := make(map[int]int, len(sccs))
	for idx, comp := range sccs {
		maxDep := -1
		for _, member := range comp {
			for _, dep := range deps[member] {
				if sccOf[dep] != idx && sccLevel[sccOf[dep]] > maxDep {
					maxDep = sccLevel[sccOf[dep]]
				}
			}
		}
		sccLevel[idx] = maxDep + 1
	}
	maxLevel := 0
	for _, lvl := range sccLevel {
		if lvl > maxLevel {
			maxLevel = lvl
		}
	}
	waves := make([][]string, maxLevel+1)
	for _, m := range modules {
		lvl := sccLevel[sccOf[m]]
		waves[lvl] = append(waves[lvl], m)
	}
	return waves
}

type moduleKey struct {
	key   string
	bound bool
}

func isRelativeTo(p, base string) bool {
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

type goMetaCache struct {
	settings      map[string]string
	versionStdout string
}

func moduleKeys(root string, modules []string, runCmd goCommandFunc) (map[string]moduleKey, map[string][]string, error) {
	return moduleKeysWithMeta(root, modules, runCmd, nil)
}

func moduleKeysWithMeta(root string, modules []string, runCmd goCommandFunc, meta *goMetaCache) (map[string]moduleKey, map[string][]string, error) {
	if len(modules) == 0 {
		return map[string]moduleKey{}, map[string][]string{}, nil
	}
	entries, err := treeEntries(root, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	code := make(map[string]string, len(goBuildCodePaths))
	codeSet := make(map[string]bool, len(goBuildCodePaths))
	for _, p := range goBuildCodePaths {
		codeSet[p] = true
		if e, ok := entries[p]; ok {
			code[p] = e.obj
		} else {
			code[p] = "absent"
		}
	}

	env := buildEnvFrom(os.Environ())
	var settings map[string]string
	var versionStdout string
	if meta != nil && meta.settings != nil {
		settings = make(map[string]string, len(meta.settings))
		for k, v := range meta.settings {
			settings[k] = v
		}
		versionStdout = meta.versionStdout
	} else {
		settings, versionStdout, err = goMetadata(root, env, runCmd)
		if err != nil {
			return nil, nil, err
		}
		if meta != nil {
			meta.settings = make(map[string]string, len(settings))
			for k, v := range settings {
				meta.settings[k] = v
			}
			meta.versionStdout = versionStdout
		}
	}
	workspace := settings["GOWORK"]
	outsideWorkspace := false
	if workspace != "" && workspace != "off" {
		absWS, err := filepath.Abs(workspace)
		if err == nil && isRelativeTo(absWS, root) {
			rel, _ := filepath.Rel(root, absWS)
			settings["GOWORK"] = filepath.ToSlash(rel)
		} else {
			outsideWorkspace = true
		}
	}
	goflags := settings["GOFLAGS"]
	fileFlags := false
	for _, flag := range []string{"-overlay", "-modfile", "-toolexec", "-pkgdir", "-asmflags", "-gcflags", "-ldflags", "-gccgoflags", "-compiler", "-C"} {
		if strings.Contains(goflags, flag) {
			fileFlags = true
			break
		}
	}

	type parsedInfo struct {
		ok          bool
		ownPrefix   string
		depPrefixes []string
	}
	parsedModules := make(map[string]parsedInfo, len(modules))
	moduleDeps := make(map[string][]string, len(modules))
	var parseMu sync.Mutex
	var wg sync.WaitGroup

	for _, mod := range modules {
		wg.Add(1)
		go func(module string) {
			defer wg.Done()
			resolved, _ := filepath.Abs(module)
			relPaths, ok := localReplaces(module, env, runCmd)
			if !ok {
				parseMu.Lock()
				parsedModules[module] = parsedInfo{ok: false}
				parseMu.Unlock()
				return
			}
			var depRoots []string
			for _, rp := range relPaths {
				absDep, _ := filepath.Abs(filepath.Join(module, rp))
				depRoots = append(depRoots, absDep)
			}
			parseMu.Lock()
			moduleDeps[resolved] = depRoots
			parseMu.Unlock()

			if workspace == "" {
				cur := resolved
				for cur != root && isRelativeTo(cur, root) {
					if info, err := os.Stat(filepath.Join(cur, "go.work")); err == nil && !info.IsDir() {
						parseMu.Lock()
						parsedModules[module] = parsedInfo{ok: false}
						parseMu.Unlock()
						return
					}
					parent := filepath.Dir(cur)
					if parent == cur {
						break
					}
					cur = parent
				}
			}

			roots := append([]string{resolved}, depRoots...)
			if workspace != "" && workspace != "off" {
				for _, m := range modules {
					absM, _ := filepath.Abs(m)
					roots = append(roots, absM)
				}
			}
			for _, p := range roots {
				if !isRelativeTo(p, root) {
					parseMu.Lock()
					parsedModules[module] = parsedInfo{ok: false}
					parseMu.Unlock()
					return
				}
			}
			ownRel, _ := filepath.Rel(root, resolved)
			ownPrefix := filepath.ToSlash(ownRel)
			depSet := make(map[string]bool)
			for _, p := range roots[1:] {
				rel, _ := filepath.Rel(root, p)
				sp := filepath.ToSlash(rel)
				if sp != ownPrefix {
					depSet[sp] = true
				}
			}
			depPrefixes := make([]string, 0, len(depSet))
			for sp := range depSet {
				depPrefixes = append(depPrefixes, sp)
			}
			sort.Strings(depPrefixes)
			parseMu.Lock()
			parsedModules[module] = parsedInfo{ok: true, ownPrefix: ownPrefix, depPrefixes: depPrefixes}
			parseMu.Unlock()
		}(mod)
	}
	wg.Wait()

	watchSet := make(map[string]bool)
	for _, p := range goBuildCodePaths {
		watchSet[p] = true
	}
	watchSet["go.work"] = true
	watchSet["go.work.sum"] = true
	for _, info := range parsedModules {
		if info.ok {
			watchSet[info.ownPrefix] = true
			for _, dp := range info.depPrefixes {
				watchSet[dp] = true
			}
		}
	}
	var watchPaths []string
	for p := range watchSet {
		if _, inEntries := entries[p]; inEntries {
			watchPaths = append(watchPaths, p)
		} else if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err == nil {
			watchPaths = append(watchPaths, p)
		}
	}
	sort.Strings(watchPaths)

	dirty := make(map[string]bool)
	if len(watchPaths) > 0 {
		args := append([]string{"status", "--porcelain", "-z", "--no-renames", "--untracked-files=all", "--"}, watchPaths...)
		statusOut, err := gitRun(root, true, args...)
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range strings.Split(statusOut, "\x00") {
			if len(entry) > 3 {
				dirty[entry[3:]] = true
			}
		}
	}

	isSymlinkOnDisk := func(p string) bool {
		fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p)))
		return err == nil && fi.Mode()&os.ModeSymlink != 0
	}

	matchesDirty := func(p, ownPrefix string, depPrefixes []string) bool {
		if codeSet[p] || p == "go.work" || p == "go.work.sum" {
			return true
		}
		if p == ownPrefix || strings.HasPrefix(p, ownPrefix+"/") {
			return true
		}
		if workspace != "" && workspace != "off" {
			for _, prefix := range depPrefixes {
				if p == prefix || strings.HasPrefix(p, prefix+"/") {
					return true
				}
			}
			return false
		}
		for _, prefix := range depPrefixes {
			if p == prefix || (strings.HasPrefix(p, prefix+"/") && (!strings.HasSuffix(p, "_test.go") || isSymlinkOnDisk(p))) {
				return true
			}
		}
		return false
	}

	matchesEntry := func(p string, e treeEntry, ownPrefix string, depPrefixes []string) bool {
		if codeSet[p] || p == "go.work" || p == "go.work.sum" {
			return true
		}
		if p == ownPrefix || strings.HasPrefix(p, ownPrefix+"/") {
			return true
		}
		if workspace != "" && workspace != "off" {
			for _, prefix := range depPrefixes {
				if p == prefix || strings.HasPrefix(p, prefix+"/") {
					return true
				}
			}
			return false
		}
		if e.kind == "tree" || (e.mode != "120000" && strings.HasSuffix(p, "_test.go")) {
			return false
		}
		for _, prefix := range depPrefixes {
			if strings.HasPrefix(p, prefix+"/") {
				return true
			}
		}
		return false
	}

	out := make(map[string]moduleKey, len(modules))
	for _, module := range modules {
		info := parsedModules[module]
		if !info.ok {
			out[module] = moduleKey{key: "", bound: false}
			continue
		}
		allPrefixes := append([]string{info.ownPrefix}, info.depPrefixes...)
		selected := make(map[string][3]string)
		for p, e := range entries {
			if matchesEntry(p, e, info.ownPrefix, info.depPrefixes) {
				selected[p] = [3]string{e.mode, e.kind, e.obj}
			}
		}
		bound := !outsideWorkspace && !(workspace != "" && workspace != "off") && !fileFlags
		if bound {
			for _, e := range selected {
				if e[0] == "120000" {
					bound = false
					break
				}
			}
		}
		if bound {
			for _, prefix := range allPrefixes {
				if _, ok := entries[prefix+"/go.mod"]; !ok {
					bound = false
					break
				}
			}
		}
		if bound {
			for p := range dirty {
				if matchesDirty(p, info.ownPrefix, info.depPrefixes) {
					bound = false
					break
				}
			}
		}
		identity := map[string]any{
			"format": "go-build-module-2",
			"module": filepath.ToSlash(module),
			"inputs": selected,
			"code":   code,
			"go":     versionStdout,
			"env":    settings,
		}
		raw, err := json.Marshal(identity)
		if err != nil {
			return nil, nil, err
		}
		sum := sha256.Sum256(raw)
		out[module] = moduleKey{key: hex.EncodeToString(sum[:]), bound: bound}
	}
	return out, moduleDeps, nil
}

type goBuildOptions struct {
	toolDirs     []string
	memoryStore  string
	runCmd       goCommandFunc
	cwd          string
	scratch      string
	evidencePath string
}

func runGoBuild(toolDirs []string, memoryStore string, runCmd goCommandFunc) int {
	return runGoBuildWithOptions(goBuildOptions{
		toolDirs:    toolDirs,
		memoryStore: memoryStore,
		runCmd:      runCmd,
	})
}

func runGoBuildWithOptions(opts goBuildOptions) int {
	toolDirs := opts.toolDirs
	memoryStore := opts.memoryStore
	runCmd := opts.runCmd
	failJudge := func(err error) int {
		fmt.Fprintf(os.Stderr, "go-build: could not judge: %v\n", err)
		return 4
	}
	scratch := opts.scratch
	if scratch == "" {
		scratch = os.Getenv("YOLO_DURABLE_DIR")
	}
	if scratch == "" {
		return failJudge(errors.New("YOLO_DURABLE_DIR is not set"))
	}
	var modules []string
	for _, dir := range toolDirs {
		if info, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil || info.IsDir() {
			return failJudge(fmt.Errorf("%s/go.mod is missing", dir))
		}
		var found []string
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && d.Name() == "go.mod" {
				found = append(found, filepath.Dir(p))
			}
			return nil
		})
		if err != nil {
			return failJudge(err)
		}
		sort.Strings(found)
		modules = append(modules, found...)
	}

	cwd := opts.cwd
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return failJudge(err)
		}
	}
	root, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		root = cwd
	}
	inside := true
	for _, m := range modules {
		absM, _ := filepath.Abs(m)
		if evalM, err := filepath.EvalSymlinks(absM); err == nil {
			absM = evalM
		}
		if !isRelativeTo(absM, root) {
			inside = false
			break
		}
	}

	var keys map[string]moduleKey
	var moduleDeps map[string][]string
	var meta goMetaCache
	if inside {
		keys, moduleDeps, err = moduleKeysWithMeta(root, modules, runCmd, &meta)
		if err != nil {
			return failJudge(err)
		}
	} else {
		keys = map[string]moduleKey{}
		moduleDeps = map[string][]string{}
	}

	store := memoryStore
	if store == "" {
		store, err = resultStoreDir(root)
		if err != nil {
			return failJudge(err)
		}
	}
	tree := ""
	if inside {
		tOut, err := gitRun(root, true, "rev-parse", "HEAD^{tree}")
		if err != nil {
			return failJudge(err)
		}
		tree = strings.TrimSpace(tOut)
	}

	evidencePath := opts.evidencePath
	if evidencePath == "" {
		evidencePath = os.Getenv("TILLR_GO_BUILD_EVIDENCE_OUT")
	}
	snapshots := make(map[string]moduleEvidence)
	var evidenceMu sync.Mutex
	publish := func(observed moduleEvidence) {
		evidenceMu.Lock()
		defer evidenceMu.Unlock()
		snapshots[observed.Module] = observed
		var ordered []moduleEvidence
		for _, m := range modules {
			if s, ok := snapshots[filepath.ToSlash(m)]; ok {
				ordered = append(ordered, s)
			}
		}
		writeGoBuildEvidence(evidencePath, ordered)
	}

	type moduleResult struct {
		code       int
		hasCode    bool
		output     string
		remembered bool
		durationMS int64
		err        error
	}

	judge := func(module string) moduleResult {
		mk := keys[module]
		if mk.bound && readStoredResult(store, mk.key, "pass", "go-build") != nil && readStoredResult(store, mk.key, "fail", "go-build") == nil {
			if evidencePath != "" {
				publish(moduleEvidence{Module: filepath.ToSlash(module), Execution: "reused"})
			}
			return moduleResult{remembered: true}
		}
		if !mk.bound {
			fmt.Fprintf(os.Stderr, "go-build: %s: inputs not bound to the committed tree; not remembered\n", module)
		}
		started := time.Now()
		var code int
		var output string
		var err error
		if evidencePath != "" {
			observed := moduleEvidence{Module: filepath.ToSlash(module), Execution: "ran"}
			code, output, err = buildModule(module, scratch, runCmd, &observed, publish)
			publish(observed)
		} else {
			code, output, err = buildModule(module, scratch, runCmd, nil, nil)
		}
		if err != nil {
			return moduleResult{err: err}
		}
		return moduleResult{
			code:       code,
			hasCode:    true,
			output:     output,
			durationMS: time.Since(started).Milliseconds(),
		}
	}

	resultsByModule := make(map[string]moduleResult, len(modules))
	var resMu sync.Mutex
	for _, wave := range dependencyWaves(modules, moduleDeps) {
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for _, mod := range wave {
			wg.Add(1)
			go func(m string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				res := judge(m)
				resMu.Lock()
				resultsByModule[m] = res
				resMu.Unlock()
			}(mod)
		}
		wg.Wait()
	}

	hasRan := false
	for _, m := range modules {
		res := resultsByModule[m]
		if res.err != nil {
			return failJudge(res.err)
		}
		if !res.remembered {
			hasRan = true
		}
	}

	var fresh map[string]moduleKey
	if inside && hasRan {
		fresh, _, err = moduleKeysWithMeta(root, modules, runCmd, &meta)
		if err != nil {
			return failJudge(err)
		}
	} else {
		fresh = keys
	}

	var unjudged []string
	failed := false
	for _, m := range modules {
		res := resultsByModule[m]
		outcome := checkresult.Pass
		if !res.remembered {
			c := res.code
			ans := checkresult.Classify(checkresult.Observation{
				Check:    "go-build",
				Source:   checkresult.GoModuleBuild,
				ExitCode: &c,
			})
			outcome = ans.Outcome
		}
		if outcome != checkresult.Pass && outcome != checkresult.Fail {
			unjudged = append(unjudged, m)
			if res.output != "" && !strings.HasSuffix(res.output, "\n") {
				fmt.Println(res.output)
			} else {
				fmt.Print(res.output)
			}
			continue
		}
		mk := keys[m]
		if !res.remembered && mk.bound && fresh[m] == (moduleKey{key: mk.key, bound: true}) {
			storeResultVerb := string(outcome)
			writeStoredResult(store, mk.key, storeResultVerb, res.durationMS, tree, "go-build-module-2", "go-build")
		}
		statusLabel := "built and test files compiled"
		if res.remembered {
			statusLabel = "remembered pass"
		} else if outcome == checkresult.Fail {
			statusLabel = "FAILED"
		}
		fmt.Printf("go-build: %s: %s\n", m, statusLabel)
		if outcome == checkresult.Fail {
			failed = true
			if res.output != "" && !strings.HasSuffix(res.output, "\n") {
				fmt.Println(res.output)
			} else {
				fmt.Print(res.output)
			}
		}
	}
	if len(unjudged) > 0 {
		return failJudge(fmt.Errorf("no Go build verdict for %s", strings.Join(unjudged, ", ")))
	}
	if failed {
		return 1
	}
	return 0
}

func cmdGoBuildTree(args []string) int {
	return runGoBuild(goToolDirs, "", nil)
}
