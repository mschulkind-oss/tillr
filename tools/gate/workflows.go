package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

var workflowExactTriggers = map[string]bool{
	"definition.json":                  true,
	"tools/tillr-drain/go.mod":         true,
	"tools/tillr-drain/go.sum":         true,
	"tools/gate/checks/workflows.json": true,
	"tools/gate/workflows.go":          true,
	"tools/gate/change_common.go":      true,
	"tools/gate/main.go":               true,
	"tools/gate/repo-gate":             true,
}

var workflowPrefixTriggers = []string{
	"config/tillr/",
	"config/tillr/workflows/",
	"tools/tillr-drain/cmd/workflow-check/",
	"tools/tillr-drain/workflow/",
	"tools/tillr-watch/",
	"tools/tillr-watch/rules/",
	"tools/tillr/",
	"tools/tillr-item/",
}

func isWorkflowSelected(p string) bool {
	if workflowExactTriggers[p] {
		return true
	}
	if strings.HasPrefix(p, "tools/") && (strings.HasSuffix(strings.ToLower(p), ".md") || strings.HasSuffix(p, "_test.go")) {
		return false
	}
	for _, prefix := range workflowPrefixTriggers {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func workflowGoEnv() []string {
	var out []string
	goflags := ""
	for _, e := range os.Environ() {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		if k == "CGO_ENABLED" {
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

func resolveToolModule(root, name string) string {
	candidate := filepath.Join(root, "tools", name)
	if info, err := os.Stat(filepath.Join(candidate, "go.mod")); err == nil && !info.IsDir() {
		return candidate
	}
	return filepath.Join("tools", name)
}

func copyDirRecursive(src, dst string) error {
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

func resolveWorkflowToolCacheDir() string {
	if xdg := os.Getenv("XDG_CACHE_HOME"); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "tillr", "repo-gate")
	}
	if home := os.Getenv("HOME"); home != "" && filepath.IsAbs(home) {
		return filepath.Join(home, ".cache", "tillr", "repo-gate")
	}
	return ""
}

func collectWorkflowModuleDirs(moduleDir string) ([]string, error) {
	resolvedMain, err := filepath.EvalSymlinks(moduleDir)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{resolvedMain: true}
	dirs := []string{resolvedMain}
	goModPath := filepath.Join(resolvedMain, "go.mod")
	raw, err := os.ReadFile(goModPath)
	if err != nil {
		return dirs, nil
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if idx := strings.Index(trimmed, "//"); idx >= 0 {
			trimmed = strings.TrimSpace(trimmed[:idx])
		}
		_, rhs, ok := strings.Cut(trimmed, "=>")
		if !ok {
			continue
		}
		target := strings.TrimSpace(rhs)
		if target == "" || strings.ContainsAny(target, " \t") {
			continue
		}
		cand := target
		if !filepath.IsAbs(cand) {
			cand = filepath.Join(resolvedMain, cand)
		}
		resolved, err := filepath.EvalSymlinks(cand)
		if err != nil {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() || seen[resolved] {
			continue
		}
		seen[resolved] = true
		dirs = append(dirs, resolved)
	}
	if len(dirs) > 1 {
		sort.Strings(dirs[1:])
	}
	return dirs, nil
}

func walkModuleSourceFiles(rootDir, drainAlias string, seenDirs map[string]bool) ([]string, error) {
	resolvedRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return nil, err
	}
	if seenDirs[resolvedRoot] {
		return nil, nil
	}
	seenDirs[resolvedRoot] = true

	var files []string
	err = filepath.WalkDir(resolvedRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if p != resolvedRoot && d.IsDir() {
			switch name {
			case ".git", ".tillr", "node_modules", "dist", "testdata", "examples":
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(p)
			if err != nil {
				return nil
			}
			if info.IsDir() {
				switch name {
				case ".git", ".tillr", "node_modules", "dist", "testdata", "examples":
					return nil
				}
				// Drain tests link to .. for Go's test cache. Other targets may contain source.
				if p == drainAlias {
					target, err := os.Readlink(p)
					if err != nil {
						return err
					}
					if target == ".." {
						return nil
					}
				}
				sub, err := walkModuleSourceFiles(p, drainAlias, seenDirs)
				if err != nil {
					return err
				}
				files = append(files, sub...)
				return nil
			}
			if !info.Mode().IsRegular() {
				return nil
			}
		} else if !d.Type().IsRegular() {
			return nil
		}
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".md") {
			return nil
		}
		files = append(files, p)
		return nil
	})
	return files, err
}

func hashWorkflowToolSources(toolName string, moduleDirs []string, env []string) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "tool:%s\ngo:%s\n", toolName, runtime.Version())
	for _, e := range env {
		if strings.HasPrefix(e, "CGO_ENABLED=") || strings.HasPrefix(e, "GOFLAGS=") {
			fmt.Fprintf(h, "env:%s\n", e)
		}
	}
	seenDirs := make(map[string]bool)
	for i, dir := range moduleDirs {
		var drainAlias string
		if i == 0 && toolName == "tillr-workflow-check" && filepath.Base(dir) == "tillr-drain" {
			drainAlias = filepath.Join(dir, ".sibling-inputs")
		}
		files, err := walkModuleSourceFiles(dir, drainAlias, seenDirs)
		if err != nil {
			return "", err
		}
		sort.Strings(files)
		for _, f := range files {
			rel, err := filepath.Rel(dir, f)
			if err != nil {
				rel = f
			}
			data, err := os.ReadFile(f)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(h, "m%d:%s:%d\n", i, filepath.ToSlash(rel), len(data))
			h.Write(data)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func ensureWorkflowToolBinary(toolName, moduleDir string, env []string, tmpFallbackDir string) (string, error) {
	return ensureWorkflowToolPackage(toolName, moduleDir, ".", env, tmpFallbackDir)
}

// ensureWorkflowToolPackage builds pkg (a package path relative to moduleDir) into the
// digest-keyed cache. A narrow pkg links fewer packages, so a cold build costs less.
func ensureWorkflowToolPackage(toolName, moduleDir, pkg string, env []string, tmpFallbackDir string) (string, error) {
	moduleDirs, err := collectWorkflowModuleDirs(moduleDir)
	if err != nil {
		return "", err
	}
	cacheDir := resolveWorkflowToolCacheDir()
	if cacheDir != "" {
		digest, err := hashWorkflowToolSources(toolName, moduleDirs, env)
		if err == nil {
			cachedBin := filepath.Join(cacheDir, toolName+"-"+digest)
			if info, statErr := os.Stat(cachedBin); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				return cachedBin, nil
			}
			if mkErr := os.MkdirAll(cacheDir, 0o755); mkErr == nil {
				tmpFile, tmpErr := os.CreateTemp(cacheDir, toolName+"-"+digest+".tmp-*")
				if tmpErr == nil {
					tmpPath := tmpFile.Name()
					_ = tmpFile.Close()
					build := exec.Command("go", "build", "-ldflags=-s -w", "-o", tmpPath, pkg)
					build.Dir = moduleDirs[0]
					build.Env = env
					build.Stdout = os.Stdout
					build.Stderr = os.Stderr
					if err := build.Run(); err != nil {
						_ = os.Remove(tmpPath)
						return "", err
					}
					if err := os.Rename(tmpPath, cachedBin); err != nil {
						_ = os.Remove(tmpPath)
						return "", err
					}
					return cachedBin, nil
				}
			}
		}
	}

	outBin := filepath.Join(tmpFallbackDir, toolName)
	build := exec.Command("go", "build", "-ldflags=-s -w", "-o", outBin, pkg)
	build.Dir = moduleDirs[0]
	build.Env = env
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return "", err
	}
	return outBin, nil
}

func cmdWorkflows(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "workflows: supply base and head arguments")
		return 4
	}
	base, head := args[0], args[1]
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "workflows: %v\n", err)
		return 4
	}
	if err := validateBaseHead(root, base, head); err != nil {
		fmt.Fprintf(os.Stderr, "workflows: %v\n", err)
		return 4
	}
	changedOut, err := gitRun(root, true, "diff", "--name-only", "--no-renames", base, head)
	if err != nil {
		fmt.Fprintf(os.Stderr, "workflows: %v\n", err)
		return 4
	}
	selected := false
	for _, p := range splitLines(changedOut) {
		if isWorkflowSelected(p) {
			selected = true
			break
		}
	}
	if !selected {
		return 0
	}

	env := workflowGoEnv()
	drainModule := resolveToolModule(root, "tillr-drain")
	watchModule := resolveToolModule(root, "tillr-watch")

	workflowsDir := filepath.Join(root, "config", "tillr", "workflows")
	wfInfo, wfErr := os.Stat(workflowsDir)
	runWorkflowCheck := wfErr == nil && wfInfo.IsDir()

	configDir := filepath.Join(root, "config", "tillr")
	policies, _ := filepath.Glob(filepath.Join(configDir, "backend-policy*.json"))
	sort.Strings(policies)
	defInfo, defErr := os.Stat(filepath.Join(root, "definition.json"))
	watchInfo, watchErr := os.Stat(filepath.Join(configDir, "watch"))
	runRootLint := (defErr == nil && !defInfo.IsDir()) || len(policies) > 0 || (watchErr == nil && watchInfo.IsDir())

	recordedVerdict := filepath.Join(root, "tools", "tillr", "examples", "recorded-verdict")
	rvDef, rvDefErr := os.Stat(filepath.Join(recordedVerdict, "definition.json"))
	rvPrep, rvPrepErr := os.Stat(filepath.Join(recordedVerdict, "prepare.sh"))
	runExampleLint := (rvDefErr == nil && !rvDef.IsDir()) && (rvPrepErr == nil && !rvPrep.IsDir())
	runWatchLint := runRootLint || runExampleLint

	var tmp string
	if runWorkflowCheck || runWatchLint {
		scratchDir := os.Getenv("YOLO_DURABLE_DIR")
		if scratchDir != "" {
			if err := os.MkdirAll(scratchDir, 0o755); err != nil {
				fmt.Fprintf(os.Stderr, "workflows: %v\n", err)
				return 4
			}
		}
		var err error
		tmp, err = os.MkdirTemp(scratchDir, "workflows-gate-")
		if err != nil {
			fmt.Fprintf(os.Stderr, "workflows: %v\n", err)
			return 4
		}
		defer os.RemoveAll(tmp)
	}

	var drainBin, watchBin string
	var drainBuildErr, watchBuildErr error
	var wg sync.WaitGroup
	if runWorkflowCheck {
		wg.Add(1)
		go func() {
			defer wg.Done()
			drainBin, drainBuildErr = ensureWorkflowToolPackage("tillr-workflow-check", drainModule, "./cmd/workflow-check", env, tmp)
		}()
	}
	if runWatchLint {
		wg.Add(1)
		go func() {
			defer wg.Done()
			watchBin, watchBuildErr = ensureWorkflowToolBinary("tillr-watch", watchModule, env, tmp)
		}()
	}
	wg.Wait()

	if runWorkflowCheck {
		if drainBuildErr != nil {
			fmt.Fprintf(os.Stderr, "workflows: build tillr-drain: %v\n", drainBuildErr)
			return 1
		}
		cmd := exec.Command(drainBin, root, workflowsDir)
		cmd.Dir = root
		cmd.Env = env
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return 1
		}
	}

	if err := validateChecklistsDir(root); err != nil {
		fmt.Fprintf(os.Stderr, "workflows: %v\n", err)
		return 1
	}

	if runWatchLint {
		if watchBuildErr != nil {
			fmt.Fprintf(os.Stderr, "workflows: build tillr-watch: %v\n", watchBuildErr)
			return 1
		}

		if runRootLint {
			lintArgs := []string{"lint", root}
			for _, pol := range policies {
				lintArgs = append(lintArgs, "--policy", pol)
			}
			lintRoot := exec.Command(watchBin, lintArgs...)
			lintRoot.Dir = root
			lintRoot.Env = env
			lintRoot.Stdout = os.Stdout
			lintRoot.Stderr = os.Stderr
			if err := lintRoot.Run(); err != nil {
				return 1
			}
		}

		if runExampleLint {
			exampleCopy := filepath.Join(tmp, "recorded-verdict")
			if err := copyDirRecursive(recordedVerdict, exampleCopy); err != nil {
				fmt.Fprintf(os.Stderr, "workflows: %v\n", err)
				return 4
			}
			prep := exec.Command("sh", "prepare.sh")
			prep.Dir = exampleCopy
			prep.Stdout = os.Stdout
			prep.Stderr = os.Stderr
			if err := prep.Run(); err != nil {
				return 1
			}
			lintExample := exec.Command(watchBin, "lint", exampleCopy)
			lintExample.Dir = exampleCopy
			lintExample.Env = env
			lintExample.Stdout = os.Stdout
			lintExample.Stderr = os.Stderr
			if err := lintExample.Run(); err != nil {
				return 1
			}
		}
	}

	return 0
}

const (
	checklistVersion         = 1
	maxChecklistSteps        = 8
	maxChecklistSummaryBytes = 300
	maxChecklistStepBytes    = 500
)

var (
	checklistNamePattern   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	checklistStepIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	checklistOwnerRe       = regexp.MustCompile(`(?i)^owner decision recorded\b`)
	validChecklistClaims   = map[string]bool{
		"verification-only": true,
		"live-run":          true,
		"red-gate-triage":   true,
		"direction":         true,
		"owner-only":        true,
	}
)

type gateChecklistStep struct {
	ID         string `json:"id,omitempty"`
	Text       string `json:"text"`
	ClaimClass string `json:"claim_class,omitempty"`
}

type gateChecklist struct {
	Checklist string              `json:"checklist"`
	Version   int                 `json:"version"`
	Summary   string              `json:"summary,omitempty"`
	Steps     []gateChecklistStep `json:"steps"`
}

func validateChecklistsDir(root string) error {
	checklistsDir := filepath.Join(root, "config", "tillr", "checklists")
	info, err := os.Lstat(checklistsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("checklists: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("config/tillr/checklists must be a directory")
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolving repository root %q: %w", root, err)
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return fmt.Errorf("resolving repository root %q: %w", root, err)
	}

	entries, err := os.ReadDir(checklistsDir)
	if err != nil {
		return fmt.Errorf("reading config/tillr/checklists: %w", err)
	}

	var errs []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		relPath := filepath.ToSlash(filepath.Join("config", "tillr", "checklists", name))
		stem := strings.TrimSuffix(name, ".json")
		if !checklistNamePattern.MatchString(stem) {
			errs = append(errs, fmt.Sprintf("%s: checklist-name: filename stem %q must match ^[a-z][a-z0-9-]{0,62}$", relPath, stem))
			continue
		}

		fullPath := filepath.Join(checklistsDir, name)
		evalFile, err := filepath.EvalSymlinks(fullPath)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: checklist-name: %v", relPath, err))
			continue
		}
		rel, err := filepath.Rel(evalRoot, evalFile)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			errs = append(errs, fmt.Sprintf("%s: checklist-name: escapes repository root", relPath))
			continue
		}
		fileInfo, err := os.Stat(evalFile)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", relPath, err))
			continue
		}
		if fileInfo.IsDir() || !fileInfo.Mode().IsRegular() {
			errs = append(errs, fmt.Sprintf("%s: checklist-name: not a regular file", relPath))
			continue
		}
		raw, err := os.ReadFile(evalFile)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", relPath, err))
			continue
		}
		if err := validateChecklistBytes(stem, relPath, raw); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "\n"))
	}
	return nil
}

func validateChecklistBytes(stem, relPath string, raw []byte) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("%s: checklist-invalid: content must be valid UTF-8", relPath)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var rawObj json.RawMessage
	if err := dec.Decode(&rawObj); err != nil {
		return fmt.Errorf("%s: checklist-invalid: invalid JSON: %v", relPath, err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("%s: checklist-invalid: expected one JSON object, found trailing tokens", relPath)
		}
		return fmt.Errorf("%s: checklist-invalid: trailing data: %v", relPath, err)
	}
	if err := checkChecklistJSONKeys(rawObj, reflect.TypeFor[gateChecklist](), "checklist"); err != nil {
		return fmt.Errorf("%s: checklist-invalid: %v", relPath, err)
	}
	var cl gateChecklist
	strict := json.NewDecoder(bytes.NewReader(rawObj))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&cl); err != nil {
		return fmt.Errorf("%s: checklist-invalid: %v", relPath, err)
	}
	if cl.Checklist != stem {
		return fmt.Errorf("%s: checklist-invalid: \"checklist\" must equal %q (got %q)", relPath, stem, cl.Checklist)
	}
	if cl.Version != checklistVersion {
		return fmt.Errorf("%s: checklist-invalid: \"version\" must equal %d (got %d)", relPath, checklistVersion, cl.Version)
	}
	summary := strings.TrimSpace(cl.Summary)
	if strings.ContainsAny(summary, "\r\n") || len(summary) > maxChecklistSummaryBytes {
		return fmt.Errorf("%s: checklist-invalid: \"summary\" must be a single line of at most %d bytes", relPath, maxChecklistSummaryBytes)
	}
	if len(cl.Steps) == 0 || len(cl.Steps) > maxChecklistSteps {
		return fmt.Errorf("%s: checklist-invalid: \"steps\" must contain 1..%d entries (got %d)", relPath, maxChecklistSteps, len(cl.Steps))
	}
	seenIDs := make(map[string]bool, len(cl.Steps))
	seenTexts := make(map[string]bool, len(cl.Steps))
	for i, st := range cl.Steps {
		if st.ID != "" {
			if !checklistStepIDPattern.MatchString(st.ID) {
				return fmt.Errorf("%s: checklist-invalid: steps[%d].id %q must match ^[a-z][a-z0-9-]{0,31}$", relPath, i, st.ID)
			}
			if seenIDs[st.ID] {
				return fmt.Errorf("%s: checklist-invalid: steps[%d].id %q is duplicated", relPath, i, st.ID)
			}
			seenIDs[st.ID] = true
		}
		text := strings.TrimSpace(st.Text)
		if text == "" || len(text) > maxChecklistStepBytes || strings.ContainsAny(text, "\r\n") {
			return fmt.Errorf("%s: checklist-invalid: steps[%d].text must be a non-empty single line of at most %d bytes", relPath, i, maxChecklistStepBytes)
		}
		if strings.Contains(text, "{{") {
			return fmt.Errorf("%s: checklist-invalid: steps[%d].text carries literal `{{`, which the brief template reads as a placeholder", relPath, i)
		}
		if seenTexts[text] {
			return fmt.Errorf("%s: checklist-invalid: steps[%d].text duplicates an earlier step", relPath, i)
		}
		seenTexts[text] = true
		if st.ClaimClass != "" {
			if st.ClaimClass == "qa-verification" {
				return fmt.Errorf("%s: checklist-invalid: steps[%d].claim_class %q is retired", relPath, i, st.ClaimClass)
			}
			if !validChecklistClaims[st.ClaimClass] {
				return fmt.Errorf("%s: checklist-invalid: steps[%d].claim_class %q is invalid", relPath, i, st.ClaimClass)
			}
		}
		if checklistOwnerRe.MatchString(text) && st.ClaimClass != "owner-only" {
			return fmt.Errorf("%s: owner-criterion-untyped: steps[%d] is an owner decision criterion and must have claim_class \"owner-only\"", relPath, i)
		}
	}
	return nil
}

func checkChecklistJSONKeys(raw json.RawMessage, shape reflect.Type, key string) error {
	if shape.Kind() == reflect.Pointer {
		shape = shape.Elem()
	}
	switch shape.Kind() {
	case reflect.String, reflect.Int, reflect.Bool:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: null is not a %s", key, shape.Kind())
		}
	case reflect.Struct:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: expected an object, got null", key)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		opening, err := dec.Token()
		if err != nil || opening != json.Delim('{') {
			return fmt.Errorf("%s: expected an object", key)
		}
		fields := make(map[string]reflect.Type, shape.NumField())
		for i := 0; i < shape.NumField(); i++ {
			field := shape.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			fields[name] = field.Type
		}
		seen := make(map[string]bool, len(fields))
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			name, ok := tok.(string)
			if !ok {
				return fmt.Errorf("%s: expected a key", key)
			}
			if seen[name] {
				return fmt.Errorf("%s: duplicate key %q", key, name)
			}
			seen[name] = true
			fieldType, ok := fields[name]
			if !ok {
				return fmt.Errorf("%s: unknown key %q", key, name)
			}
			var val json.RawMessage
			if err := dec.Decode(&val); err != nil {
				return fmt.Errorf("%s.%s: %w", key, name, err)
			}
			if err := checkChecklistJSONKeys(val, fieldType, key+"."+name); err != nil {
				return err
			}
		}
	case reflect.Slice:
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s: expected an array, got null", key)
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		for i, entry := range entries {
			if err := checkChecklistJSONKeys(entry, shape.Elem(), fmt.Sprintf("%s[%d]", key, i)); err != nil {
				return err
			}
		}
	}
	return nil
}
