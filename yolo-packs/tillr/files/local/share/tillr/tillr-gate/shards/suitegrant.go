package shards

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// SuiteGrantSlug names a module in a suite grant file: its repository-relative path with "/"
// written as "__". The go shim (tools/tillr-run/shims/lib/go.sh) spells it the same way.
func SuiteGrantSlug(rel string) string {
	return strings.ReplaceAll(filepath.ToSlash(rel), "/", "__")
}

// suiteGrantPath is the loop-written file that lets run runID run module rel once:
// <loop store>/suite-grants/<run id>/<slug>.json. Only a file there counts; no environment
// variable a worker can set does (OQ-ER2).
func suiteGrantPath(store, runID, rel string) string {
	return filepath.Join(store, "suite-grants", runID, SuiteGrantSlug(rel)+".json")
}

// spendSuiteGrant renames the grant to <name>.used and reports whether there was one to spend.
func spendSuiteGrant(path string) bool {
	return os.Rename(path, path+".used") == nil
}

// workerModuleRel is the name a grant uses for module: its path from the repository root, or
// from the .forks component for a fork checkout.
func workerModuleRel(module string) string {
	resolved := resolvePath(module)
	parts := pathComponents(resolved)
	for i, p := range parts {
		if p == ".forks" {
			return strings.Join(parts[i:], "/")
		}
	}
	if root := LocateRepoRoot(resolved, false, false); root != "" {
		if rel, err := filepath.Rel(root, resolved); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(module)
}

// CheckWholeSuiteWorkerRefusal refuses a tillr-gate shards run on a repository module or under
// .forks/ when TILLR_RUN_ID is set and the loop staged no suite grant for that run and module.
// A fixture under TMPDIR or YOLO_DURABLE_DIR is unaffected. A granted run spends its grant.
// TILLR_SHIM_BYPASS_GO_WHOLE_SUITE and every other environment variable are ignored.
func CheckWholeSuiteWorkerRefusal(module string) error {
	runID := strings.TrimSpace(os.Getenv("TILLR_RUN_ID"))
	if runID == "" {
		return nil
	}
	repo, forks := workerRepositoryModule(module)
	if !repo && !forks {
		return nil
	}
	rel := workerModuleRel(module)
	if store := strings.TrimSpace(os.Getenv("TILLR_LOOP_STORE")); store != "" {
		if spendSuiteGrant(suiteGrantPath(store, runID, rel)) {
			return nil
		}
	}
	return wholeSuiteRefusal(module, rel, fmt.Sprintf("`tillr-gate shards %s` runs a whole suite outside the gate", rel))
}

// CheckProofSlotWorkerRefusal refuses the reserved proof slot class for a lane worker (TILLR_RUN_ID
// set) on a repository or .forks module. A grant never covers it: a grant is for the ordinary class.
func CheckProofSlotWorkerRefusal(module string) error {
	if strings.TrimSpace(os.Getenv("TILLR_RUN_ID")) == "" {
		return nil
	}
	repo, forks := workerRepositoryModule(module)
	if !repo && !forks {
		return nil
	}
	rel := workerModuleRel(module)
	return wholeSuiteRefusal(module, rel, fmt.Sprintf("`tillr-gate shards %s --slot-class proof` takes the slot class reserved for the trunk proof", rel))
}

// wholeSuiteRefusal logs the refusal and builds the message with the three remedies (D-ER6).
func wholeSuiteRefusal(module, rel, what string) error {
	recordWholeSuiteRefusal(rel)
	dir := resolvePath(module)
	edited := editedTestCommands(dir, rel)
	if edited == "" {
		edited = fmt.Sprintf("         cd %s && go test ./<pkg> -run '^TestName$'", rel)
	}
	repro := "         (no reproduce command is staged in $TILLR_EVIDENCE_FILE)"
	if cmds := evidenceReproduceCommands(os.Getenv("TILLR_EVIDENCE_FILE")); len(cmds) > 0 {
		repro = "         " + strings.Join(cmds, "\n         ")
	}
	return &ShardError{Message: fmt.Sprintf(
		"tillr-shim (tillr-gate/whole-suite): refused in lane worker (%s, %s): %s; the gate runs the affected suites once and returns any failing case to this session.\n"+
			"  Remedy: run one of these instead:\n"+
			"    1. Check that every package and test file compiles:\n         cd %s && go test -exec true ./...\n"+
			"    2. Run every test in the *_test.go files you edited:\n%s\n"+
			"    3. Reproduce the failure already recorded in $TILLR_EVIDENCE_FILE:\n%s",
		envOr("TILLR_LANE_ID", "?"), os.Getenv("TILLR_RUN_ID"), what, rel, edited, repro)}
}

// editedTestCommands prints one `go test -run` line per package directory whose *_test.go files the
// lane edited (committed since main, staged, modified or untracked), or "" when it edited none.
func editedTestCommands(dir, rel string) string {
	run := func(args ...string) []string {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
		if err != nil {
			return nil
		}
		return strings.Fields(string(out))
	}
	base := "HEAD"
	if mb := run("merge-base", "HEAD", "main"); len(mb) == 1 {
		base = mb[0]
	}
	files := append(run("diff", "--name-only", "--relative", base), run("ls-files", "-o", "--exclude-standard")...)
	byDir := map[string]map[string]bool{}
	var dirs []string
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			continue
		}
		d := filepath.ToSlash(filepath.Dir(f))
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			continue
		}
		for _, m := range testFuncRe.FindAllStringSubmatch(string(data), -1) {
			if byDir[d] == nil {
				byDir[d] = map[string]bool{}
				dirs = append(dirs, d)
			}
			byDir[d][m[1]] = true
		}
	}
	sort.Strings(dirs)
	var lines []string
	for _, d := range dirs {
		var names []string
		for n := range byDir[d] {
			names = append(names, n)
		}
		sort.Strings(names)
		pkg := "./" + d
		if d == "." {
			pkg = "."
		}
		lines = append(lines, fmt.Sprintf("         cd %s && go test %s -run '^(%s)$'", rel, pkg, strings.Join(names, "|")))
	}
	return strings.Join(lines, "\n")
}

var testFuncRe = regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]*)\(`)

// evidenceReproduceCommands reads the "reproduce" strings from the staged evidence snapshot, if any.
func evidenceReproduceCommands(path string) []string {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc any
	if json.Unmarshal(data, &doc) != nil {
		return nil
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				if s, ok := e.(string); ok && k == "reproduce" && s != "" {
					out = append(out, s)
				} else {
					walk(e)
				}
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(doc)
	sort.Strings(out)
	return out
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// recordWholeSuiteRefusal appends one kind "shim.refusal" line to the run's shim refusal log. A
// failed write does not stop the refusal.
func recordWholeSuiteRefusal(rel string) {
	logPath := os.Getenv("TILLR_SHIM_LOG")
	if logPath == "" {
		dir := os.Getenv("TILLR_TRACE_DIR")
		if dir == "" {
			return
		}
		logPath = filepath.Join(dir, "shim-refusals.jsonl")
	}
	cwd, _ := os.Getwd()
	line, err := json.Marshal(map[string]any{
		"v":       1,
		"kind":    "shim.refusal",
		"ts":      float64(time.Now().UnixMilli()) / 1000,
		"run_id":  os.Getenv("TILLR_RUN_ID"),
		"lane_id": os.Getenv("TILLR_LANE_ID"),
		"item_id": os.Getenv("TILLR_ITEM_ID"),
		"tool":    "tillr-gate",
		"rule":    "whole-suite",
		"cwd":     cwd,
		"argv":    append([]string{"shards"}, os.Args[1:]...),
		"target":  rel,
	})
	if err != nil {
		return
	}
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}
