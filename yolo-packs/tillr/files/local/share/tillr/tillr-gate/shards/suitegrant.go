package shards

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	recordWholeSuiteRefusal(rel)
	return &ShardError{Message: fmt.Sprintf(
		"tillr-shim (tillr-gate/whole-suite): refused in lane worker (%s, %s): `tillr-gate shards %s` runs a whole suite outside the gate, which runs the affected suites once and returns any failing case to this session.\n"+
			"  Remedy: run `cd %s && go test -exec true ./...` to compile-check the module and `cd %s && go test ./<pkg> -run '^TestName$'` for the tests you edited. "+
			"For an explicitly granted whole-suite run, the loop stages the grant and you then run `go run -C tools/tillr-gate . shards %s -k 6` from the worktree root.",
		envOr("TILLR_LANE_ID", "?"), runID, rel, rel, rel, rel)}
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
