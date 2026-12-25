package goaffected_test

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
)

const excerptLines = 60

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == landlock.ExecFace {
		os.Exit(landlock.Exec("", os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == landlock.GoCacheOverlayFace {
		os.Exit(landlock.RunGoCacheOverlay(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == goaffected.InvocationGuardFlag {
		if len(os.Args) < 5 || os.Args[3] != "--" {
			fmt.Fprintln(os.Stderr, "go-affected: invalid --invocation-guard arguments")
			os.Exit(2)
		}
		fd, err := strconv.Atoi(os.Args[2])
		if err != nil {
			fmt.Fprintf(os.Stderr, "go-affected: invalid lifeline fd %q: %v\n", os.Args[2], err)
			os.Exit(2)
		}
		os.Exit(goaffected.InvocationGuardMain(fd, os.Args[4:]))
	}
	os.Exit(m.Run())
}

var (
	goFailLineRE        = regexp.MustCompile(`^\s*--- FAIL: (?P<name>\S+) \(`)
	goLocationLineRE    = regexp.MustCompile(`^\s+(?P<file>[\w./-]+_test\.go):(?P<line>\d+): `)
	goPackageFailLineRE = regexp.MustCompile(`^FAIL\t(?P<package>\S+)`)
)

type goFailureCase struct {
	Name    string
	File    string
	Line    int
	Package string
}

func goFailureCases(output string) []goFailureCase {
	var cases []goFailureCase
	var openIdx []int
	curIdx := -1
	for _, line := range strings.Split(output, "\n") {
		if m := goFailLineRE.FindStringSubmatch(line); m != nil {
			cases = append(cases, goFailureCase{Name: m[1]})
			curIdx = len(cases) - 1
			openIdx = append(openIdx, curIdx)
			continue
		}
		if curIdx >= 0 && cases[curIdx].File == "" {
			if m := goLocationLineRE.FindStringSubmatch(line); m != nil {
				lineNum, _ := strconv.Atoi(m[2])
				cases[curIdx].File = m[1]
				cases[curIdx].Line = lineNum
				continue
			}
		}
		if m := goPackageFailLineRE.FindStringSubmatch(line); m != nil {
			for _, idx := range openIdx {
				cases[idx].Package = m[1]
			}
			openIdx = nil
			curIdx = -1
		}
	}
	return cases
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	// tools/tillr-gate/goaffected -> repo root is 3 levels up.
	root := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "tools", "gate", "go-test-edges.json")); err != nil {
		t.Fatalf("unexpected repo root %s: %v", root, err)
	}
	return root
}

func scratchRoot(t *testing.T) string {
	t.Helper()
	if d := strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR")); d != "" {
		if err := os.MkdirAll(d, 0o755); err == nil {
			return d
		}
	}
	return t.TempDir()
}

func freshNonce(t *testing.T) string {
	t.Helper()
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return hex.EncodeToString(buf[:])
}

var (
	sharedGocacheOnce sync.Once
	sharedGocacheDir  string
)

func sharedGocache(t *testing.T) string {
	t.Helper()
	sharedGocacheOnce.Do(func() {
		cand := strings.TrimSpace(os.Getenv("GOCACHE"))
		if cand == "" {
			if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
				cand = strings.TrimSpace(string(out))
			}
		}
		if cand != "" && cand != "off" {
			if err := os.MkdirAll(cand, 0o755); err == nil {
				probe := filepath.Join(cand, ".write-probe-"+strconv.Itoa(os.Getpid()))
				if err := os.WriteFile(probe, []byte("ok"), 0o644); err == nil {
					_ = os.Remove(probe)
					sharedGocacheDir = cand
					return
				}
			}
		}
		tmp, err := os.MkdirTemp("", "go-affected-gocache-")
		if err == nil {
			sharedGocacheDir = tmp
		}
	})
	if sharedGocacheDir == "" {
		return t.TempDir()
	}
	return sharedGocacheDir
}

var (
	rootGraphOnce sync.Once
	rootGraphVal  *goaffected.Graph
	rootGraphErr  error
)

func getRootGraph(t *testing.T) *goaffected.Graph {
	t.Helper()
	root := repoRoot(t)
	rootGraphOnce.Do(func() {
		rootGraphVal, rootGraphErr = goaffected.LoadTillrGraph(root, nil)
	})
	if rootGraphErr != nil {
		t.Fatalf("LoadTillrGraph: %v", rootGraphErr)
	}
	return rootGraphVal
}

func clearGitRepoEnv(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_GRAFT_FILE",
			"GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS",
			"GIT_PREFIX", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(clearGitRepoEnv(os.Environ()),
		"GIT_AUTHOR_NAME=Fixture",
		"GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture",
		"GIT_COMMITTER_EMAIL=fixture@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestDiscoverModules(t *testing.T) {
	mods, err := goaffected.DiscoverTillrModules(repoRoot(t))
	if err != nil {
		t.Fatalf("DiscoverTillrModules: %v", err)
	}
	expected := []string{
		"tools/tillr",
		"tools/tillr-bridge",
		"tools/tillr-cli",
		"tools/tillr-drain",
		"tools/tillr-gate",
		"tools/tillr-item",
		"tools/tillr-land",
		"tools/tillr-loop",
		"tools/tillr-roll",
		"tools/tillr-run",
		"tools/tillr-store",
		"tools/tillr-trace",
		"tools/tillr-view",
		"tools/tillr-watch",
	}
	if !reflect.DeepEqual(mods, expected) {
		t.Fatalf("got %v, want %v", mods, expected)
	}
}

func TestBuildEnvStripsOuterGateVars(t *testing.T) {
	polluted := map[string]string{
		"TILLR_FORK_DRIFT":            "1",
		"PI_FORKS_ROOT":               "/workspace",
		"PI_FORKS_SERIES_ROOT":        "/workspace",
		"LAND_BATCH_LIMIT":            "4",
		"TILLR_RUN_ID":                "run-outer-1",
		"TILLR_GATE_SPANS_OUT":        "/workspace/spans.json",
		"TILLR_GO_VERDICTS_IN":        "/workspace/verdicts-in.json",
		"TILLR_GO_VERDICTS_OUT":       "/workspace/verdicts-out.json",
		"TILLR_SELF_SUITE_TIMING_OUT": "/workspace/self-suite.json",
		"GO_TEST_SHARDS_HOLDER":       "gate:run-outer-1",
		"TILLR_LAUNCHER":              "/home/agent/.local/share/tillr/bin/tillr-drain",
		"GIT_DIR":                     "/workspace/.git",
		"GIT_WORK_TREE":               "/workspace",
	}
	for k, v := range polluted {
		t.Setenv(k, v)
	}
	envSlice := goaffected.BuildEnv()
	env := make(map[string]string, len(envSlice))
	for _, kv := range envSlice {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	for k := range polluted {
		if _, exists := env[k]; exists {
			t.Fatalf("%s leaked into BuildEnv()", k)
		}
	}
	if env["CGO_ENABLED"] != "0" {
		t.Fatalf("CGO_ENABLED = %q, want 0", env["CGO_ENABLED"])
	}
	if !slices.Contains(strings.Fields(env["GOFLAGS"]), "-trimpath") {
		t.Fatalf("-trimpath missing from GOFLAGS=%q", env["GOFLAGS"])
	}
}

func TestBuildEnvRespectsTrimpathOptOut(t *testing.T) {
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("TILLR_GATE_TRIMPATH", "0")
	env := make(map[string]string)
	for _, kv := range goaffected.BuildEnv() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	if env["GOFLAGS"] != "-mod=mod" {
		t.Fatalf("GOFLAGS = %q, want -mod=mod when TILLR_GATE_TRIMPATH=0", env["GOFLAGS"])
	}
}

func TestBuildEnvStripsLaneShimsAndBashEnv(t *testing.T) {
	shimBin := filepath.Join(t.TempDir(), "shims", "bin")
	if err := os.MkdirAll(shimBin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"git", "just", "mv"} {
		body := "#!/bin/sh\n# Lane shim: " + name + " refuses lane action\nexit 1\n"
		if err := os.WriteFile(filepath.Join(shimBin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", shimBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BASH_ENV", "/workspace/tools/tillr-trace/bash-shim.sh")
	t.Setenv("TILLR_SEAT_BASH_ENV", "/tmp/lane-bash-env.sh")
	t.Setenv("TILLR_SHIM_BIN", shimBin)
	t.Setenv("TILLR_SHIM_DIR", filepath.Dir(shimBin))
	t.Setenv("TILLR_SHIM_LOG", "/tmp/shim-refusals.jsonl")

	envSlice := goaffected.BuildEnv()
	env := make(map[string]string, len(envSlice))
	for _, kv := range envSlice {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	for _, k := range []string{"BASH_ENV", "TILLR_SEAT_BASH_ENV", "TILLR_SHIM_BIN", "TILLR_SHIM_DIR", "TILLR_SHIM_LOG"} {
		if v, exists := env[k]; exists {
			t.Fatalf("%s leaked into BuildEnv(): %q", k, v)
		}
	}
	if slices.Contains(filepath.SplitList(env["PATH"]), shimBin) {
		t.Fatalf("lane shim dir %q remained in BuildEnv() PATH=%q", shimBin, env["PATH"])
	}
}

func TestSelectionRules(t *testing.T) {
	root := repoRoot(t)
	rootGraph := getRootGraph(t)

	byImportPath := func(sel *goaffected.Selection) map[string]goaffected.SelectedPackage {
		m := make(map[string]goaffected.SelectedPackage, len(sel.Selected))
		for _, item := range sel.Selected {
			m[item.ImportPath] = item
		}
		return m
	}

	// 1. Unrelated file selects nothing (exercises uncached entry path too).
	sel, err := goaffected.SelectAffectedPackages(root, []string{"README.md"}, nil, nil, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(README.md): %v", err)
	}
	if len(sel.Selected) != 0 {
		t.Fatalf("expected empty selection for README.md, got %+v", sel.Selected)
	}

	// 2. Pack-sync mirror and non-tillr Go tools are excluded.
	for _, excluded := range []string{
		"yolo-packs/tillr/files/local/share/tillr/tillr-drain/main.go",
		"tools/dotmod/main.go",
		"tools/bedrock-spend/main.go",
	} {
		sel, err := goaffected.SelectAffectedPackages(root, []string{excluded}, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", excluded, err)
		}
		if len(sel.Selected) != 0 {
			t.Fatalf("%s: expected empty selection, got %+v", excluded, sel.Selected)
		}
	}

	// 3. Drain package change selects non-deferred drain packages and tillr-view (via import or builds edge),
	// while omitting deferred tillr-drain/drain pre-merge unless dropPackages is empty.
	sel, err = goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/drain/loop.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(drain/loop.go): %v", err)
	}
	byPkg := byImportPath(sel)
	if sp, ok := byPkg["github.com/mschulkind-oss/tillr-drain/drain"]; ok && !sameStringSet(sp.SelectedTests, drainTestsIn(t, root, "loop_test.go")) {
		t.Fatalf("expected deferred drain to run only targeted tests pre-merge, got %+v", sp)
	}
	if byPkg["github.com/mschulkind-oss/tillr-drain"].Reason != "import" {
		t.Fatalf("expected import for tillr-drain, got %+v", byPkg)
	}
	viewItem, ok := byPkg["github.com/mschulkind-oss/tillr-view"]
	if !ok || (viewItem.Reason != "import" && viewItem.Reason != "edge") {
		t.Fatalf("expected tillr-view with import/edge, got %+v", byPkg)
	}
	selAll, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{"tools/tillr-drain/drain/loop.go"}, nil, map[string]bool{}, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackagesWithDrop(drain/loop.go): %v", err)
	}
	if byImportPath(selAll)["github.com/mschulkind-oss/tillr-drain/drain"].Reason != "changed" {
		t.Fatalf("expected changed for drain with dropPackages={}, got %+v", byImportPath(selAll))
	}

	// 4. Item package change: tillr-item/item is post-merge deferred, while pre-merge still
	// selects fast consumers (tillr-item and tillr-view); dropPackages={} includes tillr-item/item.
	sel, err = goaffected.SelectAffectedPackages(root, []string{"tools/tillr-item/item/doc_triage.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(doc_triage.go): %v", err)
	}
	byPkg = byImportPath(sel)
	if _, ok := byPkg["github.com/mschulkind-oss/tillr-item/item"]; ok {
		t.Fatalf("deferred tillr-item/item should not be selected pre-merge, got %+v", byPkg)
	}
	if !slices.Contains(sel.DeferredPostMerge, "github.com/mschulkind-oss/tillr-item/item") {
		t.Fatalf("expected tillr-item/item in DeferredPostMerge, got %v", sel.DeferredPostMerge)
	}
	viewItem, ok = byPkg["github.com/mschulkind-oss/tillr-view"]
	if !ok || (viewItem.Reason != "import" && viewItem.Reason != "edge") {
		t.Fatalf("expected tillr-view with import/edge, got %+v", byPkg)
	}
	selItemAll, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{"tools/tillr-item/item/doc_triage.go"}, nil, map[string]bool{}, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackagesWithDrop(doc_triage.go): %v", err)
	}
	if byImportPath(selItemAll)["github.com/mschulkind-oss/tillr-item/item"].Reason != "changed" {
		t.Fatalf("expected changed for tillr-item/item with dropPackages={}, got %+v", byImportPath(selItemAll))
	}

	// 5. Unplaceable go.mod change triggers floor for module and replacing modules.
	// tillr-watch and tillr-land no longer replace tillr-drain, so they are not floored.
	sel, err = goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/go.mod"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(tillr-drain/go.mod): %v", err)
	}
	floorMods := make(map[string]bool, len(sel.FloorModules))
	for _, fm := range sel.FloorModules {
		floorMods[fm] = true
	}
	for _, wantMod := range []string{
		"tools/tillr-cli",
		"tools/tillr-drain",
		"tools/tillr-store",
		"tools/tillr-view",
	} {
		if !floorMods[wantMod] {
			t.Fatalf("floor_modules %v missing %s", sel.FloorModules, wantMod)
		}
	}
	if floorMods["tools/tillr-land"] {
		t.Fatalf("floor_modules %v unexpectedly includes tools/tillr-land", sel.FloorModules)
	}
	for _, item := range sel.Selected {
		if floorMods[item.Module] {
			wholeOrPostMergeFiltered := item.Reason == "edge" && item.HasEdge && (len(item.SelectedTests) == 0 || len(sel.DeferredPostMergeTests[item.ImportPath]) > 0)
			if item.Reason != "floor" && !wholeOrPostMergeFiltered {
				t.Fatalf("expected floor (or whole-package edge) reason for %s, got %+v", item.Module, item)
			}
		} else if item.Reason != "edge" {
			t.Fatalf("expected edge reason for non-floor %s, got %+v", item.Module, item)
		}
	}

	// 6. Deleted package path triggers floor.
	sel, err = goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/deletedpkg/foo.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(deletedpkg): %v", err)
	}
	if !slices.Contains(sel.FloorModules, "tools/tillr-drain") {
		t.Fatalf("expected tools/tillr-drain in floor_modules, got %v", sel.FloorModules)
	}

	// 7. drop_modules excludes tools/tillr when go-substrate covers it.
	sel, err = goaffected.SelectAffectedPackages(
		root,
		[]string{"tools/tillr/event/event.go"},
		map[string]bool{"tools/tillr": true},
		rootGraph,
		nil,
	)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(drop_modules): %v", err)
	}
	for _, item := range sel.Selected {
		if item.Module == "tools/tillr" {
			t.Fatalf("tools/tillr should have been dropped: %+v", sel.Selected)
		}
	}
	if len(sel.Selected) == 0 {
		t.Fatalf("expected non-empty selection after dropping tools/tillr")
	}

	// 8. Sibling/cross-package builds edges (including drain/item main -> tillr-view).
	sel, err = goaffected.SelectAffectedPackages(root, []string{"tools/tillr-store/main.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(tillr-store/main.go): %v", err)
	}
	byPkg = byImportPath(sel)
	for _, want := range []string{
		"github.com/mschulkind-oss/tillr-store",
		"github.com/mschulkind-oss/tillr-watch",
		"github.com/mschulkind-oss/tillr-item",
	} {
		if _, ok := byPkg[want]; !ok {
			t.Fatalf("tillr-store/main.go missing %s in %+v", want, byPkg)
		}
	}

	sel, err = goaffected.SelectAffectedPackages(root, []string{"tools/tillr-view/main.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(tillr-view/main.go): %v", err)
	}
	byPkg = byImportPath(sel)
	for _, want := range []string{
		"github.com/mschulkind-oss/tillr-view",
		"github.com/mschulkind-oss/tillr-store",
	} {
		if _, ok := byPkg[want]; !ok {
			t.Fatalf("tillr-view/main.go missing %s in %+v", want, byPkg)
		}
	}

	sel, err = goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/main.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(tillr-drain/main.go): %v", err)
	}
	byPkg = byImportPath(sel)
	for _, want := range []string{
		"github.com/mschulkind-oss/tillr-drain",
		"github.com/mschulkind-oss/tillr-view",
	} {
		if _, ok := byPkg[want]; !ok {
			t.Fatalf("tillr-drain/main.go missing %s in %+v", want, byPkg)
		}
	}
	if _, ok := byPkg["github.com/mschulkind-oss/tillr-drain/drain"]; ok {
		t.Fatalf("tillr-drain/main.go should omit deferred tillr-drain/drain pre-merge")
	}
	if byPkg["github.com/mschulkind-oss/tillr-view"].Reason != "edge" {
		t.Fatalf("expected edge for tillr-view, got %+v", byPkg["github.com/mschulkind-oss/tillr-view"])
	}

	sel, err = goaffected.SelectAffectedPackages(root, []string{"tools/tillr-item/main.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(tillr-item/main.go): %v", err)
	}
	byPkg = byImportPath(sel)
	rootEdges, err := goaffected.LoadEdges(root)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	if byPkg["github.com/mschulkind-oss/tillr-view"].Reason != "edge" {
		t.Fatalf("expected edge for tillr-view on item/main.go, got %+v", byPkg["github.com/mschulkind-oss/tillr-view"])
	}
	// A change to tillr-item/main.go selects the tests scoped to the tillr-item build
	// and the tests scoped to any declared read that covers the changed file.
	viewEdge := rootEdges["github.com/mschulkind-oss/tillr-view"]
	wantView := append([]string(nil), viewEdge.BuildTests["github.com/mschulkind-oss/tillr-item"]...)
	for read, tests := range viewEdge.ReadTests {
		if read == "tools/tillr-item/main.go" || (strings.HasSuffix(read, "/") && strings.HasPrefix("tools/tillr-item/main.go", read)) {
			for _, name := range tests {
				if !slices.Contains(wantView, name) {
					wantView = append(wantView, name)
				}
			}
		}
	}
	if !sameStringSet(byPkg["github.com/mschulkind-oss/tillr-view"].SelectedTests, wantView) {
		t.Fatalf("tillr-view SelectedTests = %v, want %v", byPkg["github.com/mschulkind-oss/tillr-view"].SelectedTests, wantView)
	}

	// High-fanout builds edges in go-test-edges.json narrow to the tests that build each sibling.
	deferredPkgs, _, _ := goaffected.ResolveDeferredPackages(root)
	for _, bc := range []struct {
		changedSib  string
		consumerPkg string
		sibIP       string
	}{
		{"tools/tillr-view/main.go", "github.com/mschulkind-oss/tillr-drain/drain", "github.com/mschulkind-oss/tillr-view"},
		{"tools/tillr-store/main.go", "github.com/mschulkind-oss/tillr-item", "github.com/mschulkind-oss/tillr-store"},
		{"tools/tillr-gate/main.go", "github.com/mschulkind-oss/tillr-land", "github.com/mschulkind-oss/tillr-gate"},
	} {
		var dropPkgs map[string]bool
		if deferredPkgs[bc.consumerPkg] {
			dropPkgs = map[string]bool{}
		}
		sel, err = goaffected.SelectAffectedPackagesWithDrop(root, []string{bc.changedSib}, nil, dropPkgs, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", bc.changedSib, err)
		}
		byPkg = byImportPath(sel)
		if byPkg[bc.consumerPkg].Reason != "edge" {
			t.Fatalf("%s: %s reason=%q, want edge", bc.changedSib, bc.consumerPkg, byPkg[bc.consumerPkg].Reason)
		}
		want := rootEdges[bc.consumerPkg].BuildTests[bc.sibIP]
		if !sameStringSet(byPkg[bc.consumerPkg].SelectedTests, want) {
			t.Fatalf("%s: %s SelectedTests=%v, want %v", bc.changedSib, bc.consumerPkg, byPkg[bc.consumerPkg].SelectedTests, want)
		}
	}

	// 9. Non-Go reads edges: non-deferred readers select under default; deferred readers
	// (tillr-drain/drain) stay out of pre-merge selection and select when dropPackages is empty.
	readCases := []struct {
		changed  string
		expected []string
	}{
		{"tools/tillr-run/backends/pi/extract-report", []string{
			"github.com/mschulkind-oss/tillr-run",
			"github.com/mschulkind-oss/tillr-run/run",
		}},
		{"tools/go-test-durations.json", []string{
			"github.com/mschulkind-oss/tillr-gate/shards",
		}},
		{"config/tillr/backend-policy.json", []string{
			"github.com/mschulkind-oss/tillr-drain",
			"github.com/mschulkind-oss/tillr-drain/drain",
		}},
		{"tools/tillr-loop/drain-argv.json", []string{"github.com/mschulkind-oss/tillr-drain/drain"}},
		{"yolo-packs/tillr/pack.json", []string{"github.com/mschulkind-oss/tillr-drain/drain"}},
		{"tools/tillr/examples/recorded-verdict/definition.json", []string{
			"github.com/mschulkind-oss/tillr-drain/drain",
			"github.com/mschulkind-oss/tillr-watch",
		}},
		{"tools/gate/checks/go-build.py", []string{"github.com/mschulkind-oss/tillr-gate"}},
	}
	// A read the edges file narrows with read_tests selects only the declared tests, so the
	// unscoped assertion below does not apply to the packages named here.
	narrowedReads := map[string][]string{
		"config/tillr/backend-policy.json": {"github.com/mschulkind-oss/tillr-drain"},
		"tools/gate/checks/go-build.py":    {"github.com/mschulkind-oss/tillr-gate"},
		"tools/tillr-run/backends/pi/extract-report": {
			"github.com/mschulkind-oss/tillr-run",
			"github.com/mschulkind-oss/tillr-run/run",
		},
	}
	for _, rc := range readCases {
		sel, err := goaffected.SelectAffectedPackages(root, []string{rc.changed}, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", rc.changed, err)
		}
		byPkg = byImportPath(sel)
		var preMergeExpected, deferredExpected []string
		for _, want := range rc.expected {
			if deferredPkgs[want] {
				deferredExpected = append(deferredExpected, want)
			} else {
				preMergeExpected = append(preMergeExpected, want)
			}
		}
		for _, want := range preMergeExpected {
			if _, ok := byPkg[want]; !ok {
				t.Fatalf("%s: missing %s in %+v", rc.changed, want, byPkg)
			}
		}
		for _, def := range deferredExpected {
			if _, ok := byPkg[def]; ok {
				t.Fatalf("%s: deferred %s should not be selected pre-merge in %+v", rc.changed, def, byPkg)
			}
		}
		for _, item := range sel.Selected {
			if slices.Contains(preMergeExpected, item.ImportPath) && !slices.Contains(narrowedReads[rc.changed], item.ImportPath) && item.SelectedTests != nil {
				t.Fatalf("unscoped read %s narrowed %+v", rc.changed, item)
			}
		}
		if len(deferredExpected) > 0 {
			selAll, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{rc.changed}, nil, map[string]bool{}, rootGraph, nil)
			if err != nil {
				t.Fatalf("SelectAffectedPackagesWithDrop(%s): %v", rc.changed, err)
			}
			byAll := byImportPath(selAll)
			for _, want := range rc.expected {
				if _, ok := byAll[want]; !ok {
					t.Fatalf("%s (dropPackages={}): missing %s in %+v", rc.changed, want, byAll)
				}
			}
		}
	}

	// 10. Scoped read_tests on one read path select only the reading packages and narrow
	// each to its reader tests, whether the path changes alone or beside an unrelated file.
	scopedRead := "tools/go-test-shards.py"
	drainPkg := "github.com/mschulkind-oss/tillr-drain/drain"
	gatePkg := "github.com/mschulkind-oss/tillr-gate"
	rawDrainTests, err := goaffected.ScanPackageTests(root, "tools/tillr-drain/drain", nil)
	if err != nil {
		t.Fatalf("ScanPackageTests(drain): %v", err)
	}
	rawGateTests, err := goaffected.ScanPackageTests(root, "tools/tillr-gate", nil)
	if err != nil {
		t.Fatalf("ScanPackageTests(gate): %v", err)
	}
	var drainReaders, gateReaders []string
	for _, name := range rawDrainTests {
		if name != "TestEdgeInputs" && len(drainReaders) < 13 {
			drainReaders = append(drainReaders, name)
		}
	}
	for _, name := range rawGateTests {
		if name != "TestEdgeInputs" && len(gateReaders) < 9 {
			gateReaders = append(gateReaders, name)
		}
	}
	if len(drainReaders) == 0 || len(gateReaders) == 0 {
		t.Fatalf("expected non-empty reader tests: drain=%v gate=%v", drainReaders, gateReaders)
	}

	baseEdges, err := goaffected.LoadEdges(root)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	scopedEdges := make(map[string]goaffected.EdgeSpec, len(baseEdges))
	for ip, spec := range baseEdges {
		var reads []string
		for _, r := range spec.Reads {
			if r != scopedRead {
				reads = append(reads, r)
			}
		}
		var rt map[string][]string
		if len(spec.ReadTests) > 0 {
			rt = make(map[string][]string, len(spec.ReadTests))
			for k, v := range spec.ReadTests {
				if k != scopedRead {
					rt[k] = slices.Clone(v)
				}
			}
		}
		var bt map[string][]string
		if len(spec.BuildTests) > 0 {
			bt = make(map[string][]string, len(spec.BuildTests))
			for k, v := range spec.BuildTests {
				bt[k] = slices.Clone(v)
			}
		}
		scopedEdges[ip] = goaffected.EdgeSpec{
			Builds:     slices.Clone(spec.Builds),
			BuildTests: bt,
			Reads:      reads,
			ReadTests:  rt,
		}
	}
	setScoped := func(pkg string, readers []string) {
		e := scopedEdges[pkg]
		e.Reads = append(e.Reads, scopedRead)
		if e.ReadTests == nil {
			e.ReadTests = make(map[string][]string)
		}
		e.ReadTests[scopedRead] = slices.Clone(readers)
		scopedEdges[pkg] = e
	}
	setScoped(drainPkg, drainReaders)
	setScoped(gatePkg, gateReaders)

	for _, scopedChanged := range [][]string{
		{scopedRead},
		{scopedRead, "README.md"},
	} {
		sel, err := goaffected.SelectAffectedPackagesWithDrop(root, scopedChanged, nil, map[string]bool{}, rootGraph, scopedEdges)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%v): %v", scopedChanged, err)
		}
		byPkg = byImportPath(sel)
		if len(byPkg) != 2 {
			t.Fatalf("%v: got %d packages, want 2: %+v", scopedChanged, len(byPkg), byPkg)
		}
		for _, ip := range []string{drainPkg, gatePkg} {
			item, ok := byPkg[ip]
			if !ok {
				t.Fatalf("%v: missing %s", scopedChanged, ip)
			}
			if item.Reason != "edge" {
				t.Fatalf("%s: reason=%q, want edge", ip, item.Reason)
			}
			if slices.Contains(item.SelectedTests, "TestEdgeInputs") {
				t.Fatalf("%s: TestEdgeInputs leaked into SelectedTests", ip)
			}
		}
		if !reflect.DeepEqual(byPkg[drainPkg].SelectedTests, drainReaders) {
			t.Fatalf("drain SelectedTests = %v, want %v", byPkg[drainPkg].SelectedTests, drainReaders)
		}
		if !reflect.DeepEqual(byPkg[gatePkg].SelectedTests, gateReaders) {
			t.Fatalf("gate SelectedTests = %v, want %v", byPkg[gatePkg].SelectedTests, gateReaders)
		}
	}

	// 11. Pairing the scoped read path with a Go package edit, a builds-edge edit, an unscoped
	// reads edit, or a module floor trigger widens affected packages back to whole-package
	// execution (SelectedTests==nil) while unaffected reading packages stay narrowed.
	selGo, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{scopedRead, "tools/tillr-drain/drain/loop.go"}, nil, map[string]bool{}, rootGraph, scopedEdges)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(selGo): %v", err)
	}
	byPkg = byImportPath(selGo)
	if byPkg[drainPkg].Reason != "changed" || byPkg[drainPkg].SelectedTests != nil {
		t.Fatalf("selGo drain: %+v", byPkg[drainPkg])
	}
	if byPkg["github.com/mschulkind-oss/tillr-drain"].Reason != "import" || byPkg["github.com/mschulkind-oss/tillr-drain"].SelectedTests != nil {
		t.Fatalf("selGo root drain: %+v", byPkg["github.com/mschulkind-oss/tillr-drain"])
	}
	var gateUnionWant []string
	gateUnionWant = append(gateUnionWant, gateReaders...)
	gateUnionWant = append(gateUnionWant, scopedEdges[gatePkg].ReadTests["tools/tillr-drain/"]...)
	if !sameStringSet(byPkg[gatePkg].SelectedTests, gateUnionWant) {
		t.Fatalf("selGo gate: %+v, want union %v", byPkg[gatePkg], gateUnionWant)
	}

	// Pairing a scoped read path with a scoped builds edge narrows to the union of both.
	scopedBothEdges := make(map[string]goaffected.EdgeSpec, len(scopedEdges))
	for ip, spec := range scopedEdges {
		bt := make(map[string][]string, len(spec.BuildTests))
		for k, v := range spec.BuildTests {
			bt[k] = slices.Clone(v)
		}
		if ip == drainPkg {
			bt["github.com/mschulkind-oss/tillr-view"] = []string{"TestTheComposedPipelineRunsEndToEndOnAFixture"}
		}
		scopedBothEdges[ip] = goaffected.EdgeSpec{
			Builds:     slices.Clone(spec.Builds),
			BuildTests: bt,
			Reads:      slices.Clone(spec.Reads),
			ReadTests:  spec.ReadTests,
		}
	}
	selScopedBoth, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{scopedRead, "tools/tillr-view/main.go"}, nil, map[string]bool{}, rootGraph, scopedBothEdges)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(selScopedBoth): %v", err)
	}
	byPkg = byImportPath(selScopedBoth)
	viewBuilders := scopedBothEdges[drainPkg].BuildTests["github.com/mschulkind-oss/tillr-view"]
	var unionWant []string
	unionWant = append(unionWant, drainReaders...)
	unionWant = append(unionWant, viewBuilders...)
	if !sameStringSet(byPkg[drainPkg].SelectedTests, unionWant) {
		t.Fatalf("selScopedBoth drain SelectedTests = %v, want union %v", byPkg[drainPkg].SelectedTests, unionWant)
	}
	if !reflect.DeepEqual(byPkg[gatePkg].SelectedTests, gateReaders) {
		t.Fatalf("selScopedBoth gate: %+v", byPkg[gatePkg])
	}

	// Pairing with an unscoped builds edge widens back to whole-package execution.
	unscopedBuildEdges := make(map[string]goaffected.EdgeSpec, len(scopedBothEdges))
	for ip, spec := range scopedBothEdges {
		var bt map[string][]string
		if len(spec.BuildTests) > 0 {
			bt = make(map[string][]string, len(spec.BuildTests))
			for k, v := range spec.BuildTests {
				if ip == drainPkg && k == "github.com/mschulkind-oss/tillr-view" {
					continue
				}
				bt[k] = slices.Clone(v)
			}
		}
		unscopedBuildEdges[ip] = goaffected.EdgeSpec{
			Builds:     slices.Clone(spec.Builds),
			BuildTests: bt,
			Reads:      slices.Clone(spec.Reads),
			ReadTests:  spec.ReadTests,
		}
	}
	selBuilds, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{scopedRead, "tools/tillr-view/main.go"}, nil, map[string]bool{}, rootGraph, unscopedBuildEdges)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(selBuilds): %v", err)
	}
	byPkg = byImportPath(selBuilds)
	wantDrainRoot := []string{"TestArchitecture", "TestRecordedVerdictExampleREADME"}
	if pkg := byPkg["github.com/mschulkind-oss/tillr-drain"]; !slices.Equal(pkg.SelectedTests, wantDrainRoot) {
		t.Fatalf("selBuilds tillr-drain should be narrowed to %v: %+v", wantDrainRoot, pkg)
	}
	if byPkg[drainPkg].SelectedTests != nil {
		t.Fatalf("selBuilds drain should not be narrowed: %+v", byPkg[drainPkg])
	}
	if !reflect.DeepEqual(byPkg[gatePkg].SelectedTests, gateReaders) {
		t.Fatalf("selBuilds gate: %+v", byPkg[gatePkg])
	}

	selUnscoped, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{scopedRead, "config/tillr/backend-policy.json"}, nil, map[string]bool{}, rootGraph, scopedEdges)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(selUnscoped): %v", err)
	}
	byPkg = byImportPath(selUnscoped)
	// The edges file narrows the backend-policy read for the drain root package, so the root is
	// selected with its declared tests; the drain subpackage stays unscoped.
	if byPkg["github.com/mschulkind-oss/tillr-drain"].SelectedTests == nil || byPkg[drainPkg].SelectedTests != nil {
		t.Fatalf("selUnscoped drain root should be narrowed and the subpackage unscoped: %+v", byPkg)
	}
	if !reflect.DeepEqual(byPkg[gatePkg].SelectedTests, gateReaders) {
		t.Fatalf("selUnscoped gate: %+v", byPkg[gatePkg])
	}

	selFloor, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{scopedRead, "tools/tillr-drain/go.mod"}, nil, map[string]bool{}, rootGraph, scopedEdges)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(selFloor): %v", err)
	}
	byPkg = byImportPath(selFloor)
	if byPkg["github.com/mschulkind-oss/tillr-drain"].SelectedTests != nil || byPkg[drainPkg].SelectedTests != nil {
		t.Fatalf("selFloor drain should not be narrowed: %+v", byPkg)
	}

	// 12. Alert rule changes under tools/tillr-watch/rules/ (alone or with tools/tillr-watch/)
	// select tillr-watch and tillr/watch and at most the tillr-drain root package narrowed to its declared rule tests, while every config/tillr/
	// path read by tillr-drain tests still selects that package.
	for _, watchChanged := range [][]string{
		{"tools/tillr-watch/rules/fast-gate-slow.toml", "tools/tillr-watch/main_test.go"},
		{"tools/tillr-watch/rules/new-alert-rule.toml", "tools/tillr-watch/new_alert_rule_test.go"},
		{"tools/tillr-watch/rules/fast-gate-slow.toml"},
	} {
		selWatch, err := goaffected.SelectAffectedPackages(root, watchChanged, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%v): %v", watchChanged, err)
		}
		byPkg = byImportPath(selWatch)
		if _, ok := byPkg["github.com/mschulkind-oss/tillr-watch"]; !ok {
			t.Fatalf("%v: missing tillr-watch in %+v", watchChanged, byPkg)
		}
		if _, ok := byPkg["github.com/mschulkind-oss/tillr/watch"]; !ok {
			t.Fatalf("%v: missing tillr/watch in %+v", watchChanged, byPkg)
		}
		// The only drain package a rule change may select is the root package,
		// narrowed to the declared tests that run shipped rules against the real
		// producers (read_tests of tools/tillr-watch/rules/ in go-test-edges.json).
		for ip, item := range byPkg {
			if ip == "github.com/mschulkind-oss/tillr-drain" {
				if len(item.SelectedTests) == 0 {
					t.Fatalf("%v selected the whole tillr-drain package, want only its declared rule tests: %+v", watchChanged, item)
				}
				continue
			}
			if strings.HasPrefix(ip, "github.com/mschulkind-oss/tillr-drain/") {
				t.Fatalf("%v selected tillr-drain package %s", watchChanged, ip)
			}
		}
		if slices.Contains(selWatch.FloorModules, "tools/tillr-drain") {
			t.Fatalf("%v triggered floor for tools/tillr-drain", watchChanged)
		}
	}

	policyMatches, err := filepath.Glob(filepath.Join(root, "config", "tillr", "backend-policy*.json"))
	if err != nil || len(policyMatches) == 0 {
		t.Fatalf("expected config/tillr/backend-policy*.json files: %v", err)
	}
	for _, m := range policyMatches {
		rel, _ := filepath.Rel(root, m)
		rel = filepath.ToSlash(rel)
		selPol, err := goaffected.SelectAffectedPackages(root, []string{rel}, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", rel, err)
		}
		byPkg = byImportPath(selPol)
		if _, ok := byPkg["github.com/mschulkind-oss/tillr-drain"]; !ok {
			t.Fatalf("%s: missing github.com/mschulkind-oss/tillr-drain", rel)
		}
		if _, ok := byPkg["github.com/mschulkind-oss/tillr-drain/drain"]; ok {
			t.Fatalf("%s: deferred tillr-drain/drain should not be selected pre-merge", rel)
		}
		selPolAll, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{rel}, nil, map[string]bool{}, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackagesWithDrop(%s): %v", rel, err)
		}
		byAll := byImportPath(selPolAll)
		if _, ok := byAll["github.com/mschulkind-oss/tillr-drain/drain"]; !ok {
			t.Fatalf("%s (dropPackages={}): missing tillr-drain/drain", rel)
		}
	}

	wfMatches, err := filepath.Glob(filepath.Join(root, "config", "tillr", "workflows", "*.json"))
	if err != nil || len(wfMatches) == 0 {
		t.Fatalf("expected config/tillr/workflows/*.json files: %v", err)
	}
	var wfPaths []string
	for _, m := range wfMatches {
		rel, _ := filepath.Rel(root, m)
		wfPaths = append(wfPaths, filepath.ToSlash(rel))
	}
	wfPaths = append(wfPaths, "config/tillr/workflows/new-workflow@v1.json")
	for _, p := range wfPaths {
		selWf, err := goaffected.SelectAffectedPackages(root, []string{p}, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", p, err)
		}
		byPkg = byImportPath(selWf)
		if _, ok := byPkg["github.com/mschulkind-oss/tillr-drain/drain"]; ok {
			t.Fatalf("%s: deferred tillr-drain/drain should not be selected pre-merge", p)
		}
		if _, ok := byPkg["github.com/mschulkind-oss/tillr-item/item"]; ok {
			t.Fatalf("%s: deferred tillr-item/item should not be selected pre-merge", p)
		}
		if _, ok := byPkg["github.com/mschulkind-oss/tillr-item"]; !ok {
			t.Fatalf("%s: missing github.com/mschulkind-oss/tillr-item", p)
		}
		selWfAll, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{p}, nil, map[string]bool{}, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackagesWithDrop(%s): %v", p, err)
		}
		byAll := byImportPath(selWfAll)
		for _, want := range []string{
			"github.com/mschulkind-oss/tillr-drain/drain",
			"github.com/mschulkind-oss/tillr-item/item",
		} {
			if _, ok := byAll[want]; !ok {
				t.Fatalf("%s (dropPackages={}): missing %s", p, want)
			}
		}
	}

	// These are read only by tillr-drain/drain (dropped pre-merge) and not by goaffected,
	// so pre-merge selects nothing and post-merge (dropPackages={}) selects drain.
	drainOnlyReadPaths := []string{
		"config/tillr/commands.json",
		"config/tillr/plan-guidance.md",
	}
	// These are also read by the packages that test them directly, so a change
	// selects exactly those pre-merge (their scoped tests) and drain after merge.
	for p, want := range map[string][]string{
		"config/tillr/deny-list.json":   {"github.com/mschulkind-oss/tillr-drain/internal/boundary"},
		"config/tillr/gate-policy.json": {"github.com/mschulkind-oss/tillr-gate", "github.com/mschulkind-oss/tillr-watch"},
	} {
		selCfg, err := goaffected.SelectAffectedPackages(root, []string{p}, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", p, err)
		}
		var got []string
		for _, s := range selCfg.Selected {
			if s.Reason != "edge" || len(s.SelectedTests) == 0 {
				t.Fatalf("%s: %s selected as %s with tests %v, want scoped edge tests", p, s.ImportPath, s.Reason, s.SelectedTests)
			}
			got = append(got, s.ImportPath)
		}
		if !sameStringSet(got, want) {
			t.Fatalf("%s: pre-merge selected %v, want %v", p, got, want)
		}
	}
	for _, p := range drainOnlyReadPaths {
		selCfg, err := goaffected.SelectAffectedPackages(root, []string{p}, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", p, err)
		}
		if len(selCfg.Selected) != 0 {
			t.Fatalf("%s: expected 0 selected packages pre-merge, got %+v", p, selCfg.Selected)
		}
		selCfgAll, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{p}, nil, map[string]bool{}, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackagesWithDrop(%s): %v", p, err)
		}
		byAll := byImportPath(selCfgAll)
		if _, ok := byAll["github.com/mschulkind-oss/tillr-drain/drain"]; !ok {
			t.Fatalf("%s (dropPackages={}): missing tillr-drain/drain", p)
		}
	}
}

const drainPkg = "github.com/mschulkind-oss/tillr-drain/drain"

// drainTestsIn returns the top-level Test* names declared in the named drain test files.
func drainTestsIn(t *testing.T, root string, files ...string) []string {
	t.Helper()
	var out []string
	for _, f := range files {
		raw, err := os.ReadFile(filepath.Join(root, "tools", "tillr-drain", "drain", f))
		if err != nil {
			continue
		}
		for _, m := range regexp.MustCompile(`(?m)^func (Test\w*)\(\w+ \*testing\.T\)`).FindAllStringSubmatch(string(raw), -1) {
			if m[1] != "TestMain" {
				out = append(out, m[1])
			}
		}
	}
	return out
}

func TestOverBudgetPackageRunsTargetedTestsPreMerge(t *testing.T) {
	byImportPath := func(sel *goaffected.Selection) map[string]goaffected.SelectedPackage {
		m := make(map[string]goaffected.SelectedPackage, len(sel.Selected))
		for _, sp := range sel.Selected {
			m[sp.ImportPath] = sp
		}
		return m
	}

	// Synthetic repo with an over-budget (non-post-merge) package verifies targeted
	// pre-merge test selection on changed files and paired <stem>_test.go files.
	synRoot := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(synRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("config/tillr/gate-policy.json", `{
  "test_budgets": {
    "pre_gate_budget_ms": 120000,
    "post_merge_packages": []
  }
}`)
	writeFile("tools/go-test-durations.json", `{
  "example.com/tillr-heavy/heavy": {"TestLoopA": 80.0, "TestLoopB": 60.0, "TestBlocked": 50.0}
}`)
	writeFile("tools/gate/go-test-edges.json", `{}`)
	writeFile("tools/tillr-heavy/go.mod", "module example.com/tillr-heavy\n\ngo 1.24\n")
	writeFile("tools/tillr-heavy/heavy/loop.go", "package heavy\n")
	writeFile("tools/tillr-heavy/heavy/loop_test.go", "package heavy\nimport \"testing\"\nfunc TestLoopA(t *testing.T) {}\nfunc TestLoopB(t *testing.T) {}\n")
	writeFile("tools/tillr-heavy/heavy/blocked_test.go", "package heavy\nimport \"testing\"\nfunc TestBlocked(t *testing.T) {}\n")
	writeFile("tools/tillr-heavy/heavy/unpaired.go", "package heavy\n")
	writeFile("tools/tillr-other/go.mod", "module example.com/tillr-other\n\ngo 1.24\n")
	writeFile("tools/tillr-other/other.go", "package other\n")

	const heavyPkg = "example.com/tillr-heavy/heavy"
	wantSyn := []string{"TestLoopA", "TestLoopB"}
	selSyn := func(changed ...string) *goaffected.Selection {
		t.Helper()
		s, err := goaffected.SelectAffectedPackages(synRoot, changed, nil, nil, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%v): %v", changed, err)
		}
		return s
	}

	// A changed test file selects only its own tests.
	got, ok := byImportPath(selSyn("tools/tillr-heavy/heavy/loop_test.go"))[heavyPkg]
	if !ok || !sameStringSet(got.SelectedTests, wantSyn) {
		t.Fatalf("changed loop_test.go: got %+v, want %v", got, wantSyn)
	}

	// A changed source selects the tests of its paired <stem>_test.go only.
	got, ok = byImportPath(selSyn("tools/tillr-heavy/heavy/loop.go"))[heavyPkg]
	if !ok || !sameStringSet(got.SelectedTests, wantSyn) {
		t.Fatalf("changed loop.go: got %+v, want %v", got, wantSyn)
	}
	if slices.Contains(got.SelectedTests, "TestBlocked") {
		t.Fatalf("unrelated test TestBlocked selected pre-merge")
	}

	// A changed source with no paired test file stays deferred to post-merge.
	sSyn := selSyn("tools/tillr-heavy/heavy/unpaired.go")
	if sp, ok := byImportPath(sSyn)[heavyPkg]; ok {
		t.Fatalf("unpaired.go has no paired tests; expected heavy deferred, got %+v", sp)
	}
	if !slices.Contains(sSyn.DeferredOverBudget, heavyPkg) {
		t.Fatalf("expected %s in DeferredOverBudget, got %v", heavyPkg, sSyn.DeferredOverBudget)
	}

	// An unchanged over-budget package stays skipped.
	sSyn = selSyn("tools/tillr-other/other.go")
	if sp, ok := byImportPath(sSyn)[heavyPkg]; ok {
		t.Fatalf("heavy selected though unchanged: %+v", sp)
	}

	// In the actual repository, tillr-drain/drain is explicitly listed in post_merge_packages
	// so even direct edits stay deferred to post-merge proofs.
	root := repoRoot(t)
	graph := getRootGraph(t)
	sel := func(changed ...string) *goaffected.Selection {
		t.Helper()
		s, err := goaffected.SelectAffectedPackages(root, changed, nil, graph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%v): %v", changed, err)
		}
		return s
	}
	for _, changed := range []string{
		"tools/tillr-drain/drain/loop_test.go",
		"tools/tillr-drain/drain/loop.go",
		"tools/tillr-drain/drain/already_on_trunk.go",
	} {
		s := sel(changed)
		if sp, ok := byImportPath(s)[drainPkg]; ok {
			t.Fatalf("%s: expected post-merge drain deferred, got %+v", changed, sp)
		}
		if !slices.Contains(s.DeferredPostMerge, drainPkg) {
			t.Fatalf("%s: expected %s in DeferredPostMerge, got %v", changed, drainPkg, s.DeferredPostMerge)
		}
	}

	// An unchanged deferred package stays skipped.
	s := sel("tools/tillr-gate/goaffected/select.go")
	if _, ok := byImportPath(s)[drainPkg]; ok {
		t.Fatalf("drain selected though unchanged: %+v", byImportPath(s)[drainPkg])
	}
}

func TestEdgesFileHonestAndEnvRead(t *testing.T) {
	root := repoRoot(t)
	edges, err := goaffected.LoadEdges(root)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	if len(edges) == 0 {
		t.Fatal("go-test-edges.json must not be empty")
	}

	modules, err := goaffected.DiscoverTillrModules(root)
	if err != nil {
		t.Fatalf("DiscoverTillrModules: %v", err)
	}

	goBuildRunRE := regexp.MustCompile(`"go",\s*"(?:build|run)"`)
	siblingDirRE := regexp.MustCompile(`"(?:\.\./)+(tillr-[a-z]+)"`)
	siblingPkgRE := regexp.MustCompile(`"github\.com/mschulkind-oss/(tillr-[a-z]+)"`)
	parentBuildRE := regexp.MustCompile(`exec\.Command\("go",\s*"build"[^)]*"\.\."\)`)
	helperJoinRE := regexp.MustCompile(`filepath\.Join\((?:"\.\.",\s*)+"tillr-"\s*\+`)
	buildUtilRE := regexp.MustCompile(`buildUtility\([^)]*"([a-z]+)"\)`)
	sliceBodyRE := regexp.MustCompile(`\[\]string\{([^}]+)\}`)
	quotedWordRE := regexp.MustCompile(`"([a-z]+)"`)

	for _, mod := range modules {
		modName := strings.SplitN(mod, "/", 2)[1]
		modRoot := filepath.Join(root, filepath.FromSlash(mod))
		err := filepath.WalkDir(modRoot, func(path string, d os.DirEntry, werr error) error {
			if werr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), "_test.go") {
				return werr
			}
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			text := string(raw)
			if !strings.Contains(text, "go") || !goBuildRunRE.MatchString(text) {
				return nil
			}
			relDir, _ := filepath.Rel(modRoot, filepath.Dir(path))
			pkgRel := filepath.ToSlash(relDir)
			pkgImport := "github.com/mschulkind-oss/" + modName
			if pkgRel != "." {
				pkgImport += "/" + pkgRel
			}
			foundTargets := make(map[string]bool)
			for _, m := range siblingDirRE.FindAllStringSubmatch(text, -1) {
				if m[1] != modName {
					foundTargets["github.com/mschulkind-oss/"+m[1]] = true
				}
			}
			for _, m := range siblingPkgRE.FindAllStringSubmatch(text, -1) {
				if m[1] != modName {
					foundTargets["github.com/mschulkind-oss/"+m[1]] = true
				}
			}
			if pkgRel != "." && parentBuildRE.MatchString(text) {
				parentRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(pkgRel)))
				parentImport := "github.com/mschulkind-oss/" + modName
				if parentRel != "." {
					parentImport += "/" + parentRel
				}
				foundTargets[parentImport] = true
			}
			if helperJoinRE.MatchString(text) {
				for _, m := range buildUtilRE.FindAllStringSubmatch(text, -1) {
					name := m[1]
					if "tillr-"+name != modName {
						if info, serr := os.Stat(filepath.Join(root, "tools", "tillr-"+name)); serr == nil && info.IsDir() {
							foundTargets["github.com/mschulkind-oss/tillr-"+name] = true
						}
					}
				}
				for _, lb := range sliceBodyRE.FindAllStringSubmatch(text, -1) {
					for _, qm := range quotedWordRE.FindAllStringSubmatch(lb[1], -1) {
						name := qm[1]
						if "tillr-"+name != modName {
							if info, serr := os.Stat(filepath.Join(root, "tools", "tillr-"+name)); serr == nil && info.IsDir() {
								foundTargets["github.com/mschulkind-oss/tillr-"+name] = true
							}
						}
					}
				}
			}
			if len(foundTargets) > 0 {
				spec, ok := edges[pkgImport]
				if !ok {
					t.Fatalf("%s: missing entry for %s in go-test-edges.json", path, pkgImport)
				}
				declared := make(map[string]bool, len(spec.Builds))
				for _, b := range spec.Builds {
					declared[b] = true
				}
				for tgt := range foundTargets {
					if !declared[tgt] {
						t.Fatalf("%s: %s missing builds edge %s", path, pkgImport, tgt)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("WalkDir(%s): %v", modRoot, err)
		}
	}

	// Scan *_test.go for cross-module Go source walks/parses without a declared read.
	undeclaredWalks, err := goaffected.UndeclaredCrossModuleGoReads(root, edges)
	if err != nil {
		t.Fatalf("UndeclaredCrossModuleGoReads(root): %v", err)
	}
	if len(undeclaredWalks) != 0 {
		t.Fatalf("undeclared cross-module Go reads:\n%s", strings.Join(undeclaredWalks, "\n"))
	}

	// Prove the honesty check fails when a test walks Go source outside its own module
	// without a declared read, and passes once the read is declared.
	walkRepo := filepath.Join(scratchRoot(t), "ga-honest-walk-"+freshNonce(t))
	t.Cleanup(func() { _ = os.RemoveAll(walkRepo) })
	writeWalkFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(walkRepo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile(%s): %v", full, err)
		}
	}
	writeWalkFile("tools/tillr-alpha/go.mod", "module github.com/mschulkind-oss/tillr-alpha\n\ngo 1.22\n")
	writeWalkFile("tools/tillr-beta/go.mod", "module github.com/mschulkind-oss/tillr-beta\n\ngo 1.22\n")
	writeWalkFile("tools/tillr-alpha/scan_test.go",
		"package alpha\n\nimport (\n\t\"io/fs\"\n\t\"path/filepath\"\n\t\"strings\"\n\t\"testing\"\n)\n\n"+
			"func TestScanBeta(t *testing.T) {\n"+
			"\t_ = filepath.WalkDir(filepath.Join(\"..\", \"..\", \"tools/tillr-beta\"), func(p string, d fs.DirEntry, err error) error {\n"+
			"\t\tif strings.HasSuffix(p, \".go\") { return nil }\n"+
			"\t\treturn nil\n"+
			"\t})\n"+
			"}\n")
	writeWalkFile("tools/gate/go-test-edges.json", "{}\n")
	missingWalk, err := goaffected.UndeclaredCrossModuleGoReads(walkRepo, nil)
	if err != nil {
		t.Fatalf("UndeclaredCrossModuleGoReads(walkRepo): %v", err)
	}
	if len(missingWalk) != 1 || !strings.Contains(missingWalk[0], "tools/tillr-alpha/scan_test.go") || !strings.Contains(missingWalk[0], "tools/tillr-beta") {
		t.Fatalf("unexpected missingWalk: %v", missingWalk)
	}
	writeWalkFile("tools/gate/go-test-edges.json", `{"github.com/mschulkind-oss/tillr-alpha":{"builds":[],"reads":["tools/tillr-beta/"],"read_tests":{"tools/tillr-beta/":["TestScanBeta"]}}}`+"\n")
	clearedWalk, err := goaffected.UndeclaredCrossModuleGoReads(walkRepo, nil)
	if err != nil {
		t.Fatalf("UndeclaredCrossModuleGoReads(walkRepo cleared): %v", err)
	}
	if len(clearedWalk) != 0 {
		t.Fatalf("expected no undeclared walks after declaring read, got %v", clearedWalk)
	}

	// Every package listed in go-test-edges.json must read TILLR_GATE_EDGE_INPUTS in its tests.
	const prefix = "github.com/mschulkind-oss/"
	for pkgImport, spec := range edges {
		if !strings.HasPrefix(pkgImport, prefix) {
			t.Fatalf("unexpected import path %q", pkgImport)
		}
		rel := strings.TrimPrefix(pkgImport, prefix)
		if rel == "tillr-repo-gate" {
			rel = "gate"
		} else if sub, ok := strings.CutPrefix(rel, "tillr-repo-gate/"); ok {
			rel = "gate/" + sub
		}
		pkgDir := filepath.Join(root, "tools", filepath.FromSlash(rel))
		info, err := os.Stat(pkgDir)
		if err != nil || !info.IsDir() {
			t.Fatalf("%s: directory %s not found", pkgImport, pkgDir)
		}
		testFiles, err := filepath.Glob(filepath.Join(pkgDir, "*_test.go"))
		if err != nil || len(testFiles) == 0 {
			t.Fatalf("%s: no *_test.go files", pkgImport)
		}
		readsEnv := false
		for _, tf := range testFiles {
			raw, rerr := os.ReadFile(tf)
			if rerr == nil && strings.Contains(string(raw), "TILLR_GATE_EDGE_INPUTS") {
				readsEnv = true
				break
			}
		}
		if !readsEnv {
			t.Fatalf("%s: no *_test.go reads TILLR_GATE_EDGE_INPUTS", pkgImport)
		}

		readRules := make(map[string]bool, len(spec.Reads))
		for _, rule := range spec.Reads {
			readRules[rule] = true
			if strings.HasSuffix(rule, "/") {
				p := filepath.Join(root, filepath.FromSlash(strings.TrimRight(rule, "/")))
				if st, serr := os.Stat(p); serr != nil || !st.IsDir() {
					t.Fatalf("%s: directory reads rule %q missing on disk", pkgImport, rule)
				}
			} else {
				p := filepath.Join(root, filepath.FromSlash(rule))
				if st, serr := os.Stat(p); serr != nil || st.IsDir() {
					t.Fatalf("%s: file reads rule %q missing on disk", pkgImport, rule)
				}
			}
		}

		pkgTests, err := goaffected.ScanPackageTests(root, "tools/"+rel, nil)
		if err != nil {
			t.Fatalf("ScanPackageTests(%s): %v", pkgImport, err)
		}
		pkgTestSet := make(map[string]bool, len(pkgTests))
		for _, n := range pkgTests {
			pkgTestSet[n] = true
		}
		buildRules := make(map[string]bool, len(spec.Builds))
		for _, b := range spec.Builds {
			buildRules[b] = true
		}
		for _, check := range []struct {
			mapKey      string
			scopedTests map[string][]string
			allowed     map[string]bool
		}{
			{"build_tests", spec.BuildTests, buildRules},
			{"read_tests", spec.ReadTests, readRules},
		} {
			for rule, names := range check.scopedTests {
				if !check.allowed[rule] {
					t.Fatalf("%s: %s key %q missing from declaration list", pkgImport, check.mapKey, rule)
				}
				if len(names) == 0 {
					t.Fatalf("%s: %s[%q] must be non-empty", pkgImport, check.mapKey, rule)
				}
				if slices.Contains(names, "TestEdgeInputs") {
					t.Fatalf("%s: omit TestEdgeInputs from %s[%q]", pkgImport, check.mapKey, rule)
				}
				for _, n := range names {
					if !pkgTestSet[n] {
						t.Fatalf("%s: %s[%q] names test %q absent from package", pkgImport, check.mapKey, rule, n)
					}
				}
			}
		}
	}

	// LoadEdges refuses invalid build_tests and read_tests declarations.
	badCases := []string{
		`{"github.com/mschulkind-oss/tillr-gate": {"reads": ["a.py"], "read_tests": ["bad"]}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"reads": ["a.py"], "read_tests": {"other.py": ["TestX"]}}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"reads": ["a.py"], "read_tests": {"a.py": []}}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"reads": ["a.py"], "read_tests": {"a.py": [123]}}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"reads": ["a.py"], "read_tests": {"a.py": [""]}}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"builds": ["example.com/a"], "build_tests": ["bad"]}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"builds": ["example.com/a"], "build_tests": {"example.com/b": ["TestX"]}}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"builds": ["example.com/a"], "build_tests": {"example.com/a": []}}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"builds": ["example.com/a"], "build_tests": {"example.com/a": [123]}}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"builds": ["example.com/a"], "build_tests": {"example.com/a": [""]}}}`,
		`{"github.com/mschulkind-oss/tillr-gate": {"builds": ["example.com/a"], "build_tests": {"example.com/a": [" TestX "]}}}`,
	}
	for _, bad := range badCases {
		badRepo := filepath.Join(scratchRoot(t), "bad-edges-"+freshNonce(t))
		if err := os.MkdirAll(filepath.Join(badRepo, "tools", "gate"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(badRepo, "tools", "gate", "go-test-edges.json"), []byte(bad), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, err := goaffected.LoadEdges(badRepo); err == nil {
			t.Fatalf("LoadEdges accepted invalid read_tests: %s", bad)
		}
	}
}

func TestEdgeCacheInvalidation(t *testing.T) {
	tmp := filepath.Join(scratchRoot(t), "go-affected-cache-"+freshNonce(t))
	repo := filepath.Join(tmp, "repo")
	for _, d := range []string{
		filepath.Join(repo, "tools", "tillr-sib"),
		filepath.Join(repo, "tools", "tillr-consumer"),
		filepath.Join(repo, "tools", "gate"),
		filepath.Join(repo, "config", "watch"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-sib", "go.mod"),
		[]byte("module github.com/mschulkind-oss/tillr-sib\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sibMain := filepath.Join(repo, "tools", "tillr-sib", "main.go")
	if err := os.WriteFile(sibMain,
		[]byte("package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"ok\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	nonce := freshNonce(t)
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-consumer", "go.mod"),
		[]byte("module github.com/mschulkind-oss/tillr-consumer\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	consumerTest := `package main
import (
  "os"
  "os/exec"
  "path/filepath"
  "strings"
  "testing"
)
func TestEdgeInputs(t *testing.T) {
  if t.Name() == "` + nonce + `" { t.Fatal() }
  _ = os.Getenv("TILLR_GATE_EDGE_INPUTS")
}
func TestBuildsEdge(t *testing.T) {
  bin := filepath.Join(t.TempDir(), "sib")
  b := exec.Command("go", "buil"+"d", "-o", bin, ".")
  b.Dir = "../tillr-sib"
  if out, err := b.CombinedOutput(); err != nil { t.Fatalf("build: %v: %s", err, out) }
  out, err := exec.Command(bin).CombinedOutput()
  if err != nil { t.Fatalf("run: %v: %s", err, out) }
  if strings.TrimSpace(string(out)) != "ok" { t.Fatalf("got %q", out) }
}
func TestReadsEdge(t *testing.T) {
  raw, err := os.ReadFile("../../config/watch/rule.txt")
  if err != nil { t.Fatal(err) }
  if strings.TrimSpace(string(raw)) != "allow" { t.Fatalf("got %q", raw) }
}
`
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-consumer", "consumer_test.go"),
		[]byte(consumerTest), 0o644); err != nil {
		t.Fatal(err)
	}
	ruleFile := filepath.Join(repo, "config", "watch", "rule.txt")
	if err := os.WriteFile(ruleFile, []byte("allow\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edgesJSON := `{
  "github.com/mschulkind-oss/tillr-consumer": {
    "builds": ["github.com/mschulkind-oss/tillr-sib"],
    "reads": ["config/watch/"]
  }
}`
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"),
		[]byte(edgesJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	evFile := filepath.Join(tmp, "evidence.json")
	durable := filepath.Join(tmp, "durable")
	if err := os.MkdirAll(durable, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOCACHE", sharedGocache(t))
	t.Setenv("YOLO_DURABLE_DIR", durable)

	runOnce := func(changed []string) (int, string, *goaffected.Evidence) {
		sel, err := goaffected.SelectAffectedPackages(repo, changed, nil, nil, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages: %v", err)
		}
		rc, out, ev, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
			EvidencePath:    evFile,
			DisableProgress: true,
		})
		if err != nil {
			t.Fatalf("RunSelectedTests: %v", err)
		}
		return rc, out, ev
	}

	// 1. Warm run via builds edge.
	rc, warmOut, ev := runOnce([]string{"tools/tillr-sib/main.go"})
	if rc != 0 || len(ev.Packages) != 1 || ev.Packages[0].Cached {
		t.Fatalf("warm run: rc=%d ev=%+v\nout:\n%s", rc, ev, warmOut)
	}

	// 2. Second run with same inputs -> cached hit!
	rc, _, ev = runOnce([]string{"tools/tillr-sib/main.go"})
	if rc != 0 || !ev.Packages[0].Cached {
		t.Fatalf("cached run: rc=%d ev=%+v", rc, ev)
	}

	// 3. Break sibling main -> digest changes -> cache miss, test fails, evidence + triage case recorded!
	if err := os.WriteFile(sibMain,
		[]byte("package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"broken\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, out, ev := runOnce([]string{"tools/tillr-sib/main.go"})
	if rc == 0 || ev.Packages[0].Cached {
		t.Fatalf("expected failure and uncached: rc=%d ev=%+v", rc, ev)
	}
	rawEv, err := os.ReadFile(evFile)
	if err != nil {
		t.Fatalf("ReadFile(evFile): %v", err)
	}
	var writtenEv goaffected.Evidence
	if err := json.Unmarshal(rawEv, &writtenEv); err != nil {
		t.Fatalf("Unmarshal(evFile): %v", err)
	}
	if !reflect.DeepEqual(&writtenEv, ev) {
		t.Fatalf("written evidence mismatch:\ngot:  %+v\nwant: %+v", writtenEv, ev)
	}
	cases := goFailureCases(out)
	if !slices.ContainsFunc(cases, func(c goFailureCase) bool {
		return c.Name == "TestBuildsEdge" && c.File == "consumer_test.go" && c.Package == "github.com/mschulkind-oss/tillr-consumer"
	}) {
		t.Fatalf("expected TestBuildsEdge in cases=%+v\nout:\n%s", cases, out)
	}

	// 4. Restore sibling main -> passes, uncached first, then cached!
	if err := os.WriteFile(sibMain,
		[]byte("package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"ok\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, _, _ = runOnce([]string{"tools/tillr-sib/main.go"})
	if rc != 0 {
		t.Fatalf("restore run failed: rc=%d", rc)
	}
	rc, _, ev = runOnce([]string{"tools/tillr-sib/main.go"})
	if rc != 0 || !ev.Packages[0].Cached {
		t.Fatalf("post-restore cached run: rc=%d ev=%+v", rc, ev)
	}

	// 5. Break reads edge input -> digest changes -> cache miss and test fails!
	if err := os.WriteFile(ruleFile, []byte("deny\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, out, ev = runOnce([]string{"config/watch/rule.txt"})
	if rc == 0 || ev.Packages[0].Cached {
		t.Fatalf("reads break: rc=%d ev=%+v", rc, ev)
	}
	cases = goFailureCases(out)
	if !slices.ContainsFunc(cases, func(c goFailureCase) bool {
		return c.Name == "TestReadsEdge" && c.File == "consumer_test.go" && c.Package == "github.com/mschulkind-oss/tillr-consumer"
	}) {
		t.Fatalf("expected TestReadsEdge in cases=%+v\nout:\n%s", cases, out)
	}
}

func TestFailedModuleFloorFallback(t *testing.T) {
	tmp := filepath.Join(scratchRoot(t), "go-affected-fail-"+freshNonce(t))
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "tools", "tillr-broken"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "tools", "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-broken", "go.mod"),
		[]byte("module github.com/mschulkind-oss/tillr-broken\n\nbad_directive\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-broken", "main.go"),
		[]byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sel, err := goaffected.SelectAffectedPackages(repo, []string{"tools/tillr-broken/main.go"}, nil, nil, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages: %v", err)
	}
	if !slices.Contains(sel.FloorModules, "tools/tillr-broken") {
		t.Fatalf("expected tools/tillr-broken in floor_modules, got %v", sel.FloorModules)
	}
	if !slices.ContainsFunc(sel.Selected, func(p goaffected.SelectedPackage) bool {
		return p.Module == "tools/tillr-broken" && p.ImportPath == "./..." && p.Reason == "floor"
	}) {
		t.Fatalf("expected ./... floor entry in %+v", sel.Selected)
	}

	t.Setenv("GOCACHE", sharedGocache(t))
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(tmp, "durable"))
	rc, out, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{DisableProgress: true})
	if err != nil {
		t.Fatalf("RunSelectedTests: %v", err)
	}
	if rc == 0 {
		t.Fatalf("expected nonzero rc on broken module, got 0:\n%s", out)
	}
}

func TestCheckDeclarationsCoverSelectionInputs(t *testing.T) {
	root := repoRoot(t)
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	rawDecl, err := os.ReadFile(filepath.Join(checksDir, "go-affected.json"))
	if err != nil {
		t.Fatalf("read go-affected.json: %v", err)
	}
	var decl struct {
		ID      string   `json:"id"`
		Scope   string   `json:"scope"`
		Tier    string   `json:"tier"`
		Tools   []string `json:"tools"`
		Command []string `json:"command"`
		Reads   []string `json:"reads"`
	}
	if err := json.Unmarshal(rawDecl, &decl); err != nil {
		t.Fatalf("unmarshal go-affected.json: %v", err)
	}
	if decl.ID != "go-affected" || decl.Scope != "change" || decl.Tier != "heavy" {
		t.Fatalf("unexpected decl metadata: %+v", decl)
	}
	for _, tool := range []string{"sh", "go", "git"} {
		if !slices.Contains(decl.Tools, tool) {
			t.Fatalf("go-affected.json tools %v missing %s", decl.Tools, tool)
		}
	}
	if len(decl.Command) < 3 || decl.Command[0] != "sh" || decl.Command[1] != "-c" {
		t.Fatalf("unexpected command: %v", decl.Command)
	}
	prefersPrebuilt := strings.Contains(decl.Command[2], "command -v tillr-gate") &&
		strings.Contains(decl.Command[2], "exec tillr-gate go-affected")
	isGoRun := strings.Contains(decl.Command[2], "go run -C tools/tillr-gate . go-affected") &&
		strings.Contains(decl.Command[2], `--root "$PWD"`)
	if !prefersPrebuilt ||
		!isGoRun ||
		!strings.Contains(decl.Command[2], `--base "$1"`) ||
		!strings.Contains(decl.Command[2], `--head "$2"`) ||
		strings.Contains(decl.Command[2], "--drop-module") {
		t.Fatalf("unexpected command[2]: %q", decl.Command[2])
	}

	sortedUnique := slices.Clone(decl.Reads)
	sort.Strings(sortedUnique)
	sortedUnique = slices.Compact(sortedUnique)
	if !reflect.DeepEqual(decl.Reads, sortedUnique) {
		t.Fatalf("go-affected.json reads must be sorted and unique")
	}
	for _, rule := range decl.Reads {
		if strings.HasSuffix(rule, "/") {
			p := filepath.Join(root, filepath.FromSlash(strings.TrimRight(rule, "/")))
			if st, serr := os.Stat(p); serr != nil || !st.IsDir() {
				t.Fatalf("go-affected.json reads %q missing dir on disk", rule)
			}
		} else {
			p := filepath.Join(root, filepath.FromSlash(rule))
			if st, serr := os.Stat(p); serr != nil || st.IsDir() {
				t.Fatalf("go-affected.json reads %q missing file on disk", rule)
			}
		}
	}

	covered := func(p string, rules []string) bool {
		for _, r := range rules {
			if goaffected.PathMatchesRead(p, r) {
				return true
			}
		}
		return false
	}

	edges, err := goaffected.LoadEdges(root)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	modules, err := goaffected.DiscoverTillrModules(root)
	if err != nil {
		t.Fatalf("DiscoverTillrModules: %v", err)
	}
	selectionInputs := []string{
		"tools/gate/go-test-edges.json",
		"tools/gate/checks/go-affected.json",
	}
	for _, mod := range modules {
		selectionInputs = append(selectionInputs, mod+"/go.mod", mod+"/synthetic_trigger_test.go")
	}
	for _, entry := range edges {
		selectionInputs = append(selectionInputs, entry.Reads...)
	}
	for _, p := range selectionInputs {
		if !covered(p, decl.Reads) {
			t.Fatalf("go-affected.json reads do not cover %s", p)
		}
	}
	for _, outside := range []string{
		"README.md",
		"tools/dotmod/main_test.go",
		"yolo-packs/tillr/files/local/share/tillr/tillr-drain/drain/gate_timing_test.go",
	} {
		if covered(outside, decl.Reads) {
			t.Fatalf("go-affected.json reads cover %s", outside)
		}
	}

	if _, serr := os.Stat(filepath.Join(checksDir, "go-affected-test.json")); !os.IsNotExist(serr) {
		t.Fatalf("go-affected-test.json should be deleted, got stat err=%v", serr)
	}
	{
		rawSuite, rerr := os.ReadFile(filepath.Join(checksDir, "go-test-tillr-gate.json"))
		if rerr != nil {
			t.Fatalf("read go-test-tillr-gate.json: %v", rerr)
		}
		var suiteDecl struct {
			ID    string   `json:"id"`
			Scope string   `json:"scope"`
			Tier  string   `json:"tier"`
			Reads []string `json:"reads"`
		}
		if uerr := json.Unmarshal(rawSuite, &suiteDecl); uerr != nil {
			t.Fatalf("unmarshal go-test-tillr-gate.json: %v", uerr)
		}
		if suiteDecl.ID != "go-test-tillr-gate" || suiteDecl.Scope != "tree" || suiteDecl.Tier != "heavy" {
			t.Fatalf("unexpected go-test-tillr-gate.json metadata: %+v", suiteDecl)
		}
		suiteInputs := []string{
			"tools/tillr-gate/goaffected/selection_test.go",
			"tools/gate/go-test-edges.json",
		}
		// A module's directory is read from its go.mod, never guessed from its name:
		// the repository's own gate module (tillr-repo-gate) lives in tools/gate.
		moduleDirs := map[string]string{}
		gomods, _ := filepath.Glob(filepath.Join(root, "tools", "*", "go.mod"))
		for _, gomod := range gomods {
			if data, rerr := os.ReadFile(gomod); rerr == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if mp, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
						moduleDirs[strings.Trim(strings.TrimSpace(mp), `"`)] = filepath.Base(filepath.Dir(gomod))
						break
					}
				}
			}
		}
		for pkg, entry := range edges {
			for _, imp := range append([]string{pkg}, entry.Builds...) {
				if strings.HasPrefix(imp, "github.com/mschulkind-oss/") {
					modName := strings.SplitN(strings.TrimPrefix(imp, "github.com/mschulkind-oss/"), "/", 2)[0]
					dir, ok := moduleDirs["github.com/mschulkind-oss/"+modName]
					if !ok {
						t.Fatalf("edge names %s, whose module is in no tools/*/go.mod", imp)
					}
					suiteInputs = append(suiteInputs, "tools/"+dir+"/go.mod")
				}
			}
		}
		for _, p := range suiteInputs {
			if !covered(p, suiteDecl.Reads) {
				t.Fatalf("go-test-tillr-gate.json reads do not cover %s", p)
			}
		}
	}
	{
		rawTillrDecl, terr := os.ReadFile(filepath.Join(checksDir, "go-test-tillr.json"))
		if terr != nil {
			t.Fatalf("read go-test-tillr.json: %v", terr)
		}
		var tillrDecl struct {
			ID    string   `json:"id"`
			Scope string   `json:"scope"`
			Tier  string   `json:"tier"`
			Reads []string `json:"reads"`
		}
		if uerr := json.Unmarshal(rawTillrDecl, &tillrDecl); uerr != nil {
			t.Fatalf("unmarshal go-test-tillr.json: %v", uerr)
		}
		if tillrDecl.ID != "go-test-tillr" || tillrDecl.Scope != "tree" || tillrDecl.Tier != "heavy" {
			t.Fatalf("unexpected go-test-tillr.json metadata: %+v", tillrDecl)
		}
		for _, p := range []string{
			"tools/tillr-watch/rules/gate-verdict-overdue.toml",
			"tools/tillr/watch/variables_test.go",
		} {
			if !covered(p, tillrDecl.Reads) {
				t.Fatalf("go-test-tillr.json reads do not cover %s", p)
			}
		}
	}

	// After-merge proof for deferred packages (D-GR53, D-GR54): each deferred package's
	// heavy tree check (go-test-tillr-drain.json for tillr-drain, go-test-tillr.json for
	// tillr) must cover every builds module directory and every reads rule declared for it
	// in go-test-edges.json.
	{
		loadHeavyReads := func(filename string) []string {
			raw, err := os.ReadFile(filepath.Join(checksDir, filename))
			if err != nil {
				t.Fatalf("read %s: %v", filename, err)
			}
			var decl struct {
				Scope string   `json:"scope"`
				Tier  string   `json:"tier"`
				Reads []string `json:"reads"`
			}
			if err := json.Unmarshal(raw, &decl); err != nil {
				t.Fatalf("unmarshal %s: %v", filename, err)
			}
			if decl.Scope != "tree" || decl.Tier != "heavy" {
				t.Fatalf("unexpected %s metadata: %+v", filename, decl)
			}
			sorted := slices.Clone(decl.Reads)
			sort.Strings(sorted)
			sorted = slices.Compact(sorted)
			if !reflect.DeepEqual(decl.Reads, sorted) {
				t.Fatalf("%s reads must be sorted and unique", filename)
			}
			return decl.Reads
		}
		drainReads := loadHeavyReads("go-test-tillr-drain.json")
		tillrReads := loadHeavyReads("go-test-tillr.json")
		for deferredPkg := range goaffected.DeferredProofPackages {
			checkName := "go-test-tillr-drain.json"
			checkReads := drainReads
			if strings.HasPrefix(deferredPkg, "github.com/mschulkind-oss/tillr/") {
				checkName = "go-test-tillr.json"
				checkReads = tillrReads
			}
			edge := edges[deferredPkg]
			for _, target := range edge.Builds {
				parts := strings.Split(target, "/")
				if len(parts) < 3 {
					continue
				}
				probePath := "tools/" + parts[2] + "/main.go"
				if !covered(probePath, checkReads) {
					t.Fatalf("%s reads do not cover builds target %s (%s)", checkName, target, probePath)
				}
			}
			for _, rule := range edge.Reads {
				if !covered(rule, checkReads) {
					t.Fatalf("%s reads do not cover reads rule %q of %s", checkName, rule, deferredPkg)
				}
			}
		}
	}

	// Run the declared command against a synthetic two-commit repo with tools/tillr and tools/tillr-gate staged.
	tmp := filepath.Join(scratchRoot(t), "go-affected-decl-"+freshNonce(t))
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "tools", "tillr-watch"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "tools", "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	stageNonTestModule := func(modRel string) {
		srcMod := filepath.Join(root, filepath.FromSlash(modRel))
		dstMod := filepath.Join(repo, filepath.FromSlash(modRel))
		werr := filepath.WalkDir(srcMod, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			name := d.Name()
			if d.IsDir() {
				if name != "." && (strings.HasPrefix(name, ".") || name == "testdata") {
					return filepath.SkipDir
				}
				return nil
			}
			isNonTestGo := strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
			if !isNonTestGo && name != "go.mod" && name != "go.sum" && name != "landing.json" && name != "support-revision" {
				return nil
			}
			rel, rerr := filepath.Rel(srcMod, path)
			if rerr != nil {
				return rerr
			}
			dstPath := filepath.Join(dstMod, rel)
			if merr := os.MkdirAll(filepath.Dir(dstPath), 0o755); merr != nil {
				return merr
			}
			data, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			return os.WriteFile(dstPath, data, 0o644)
		})
		if werr != nil {
			t.Fatalf("stage %s: %v", modRel, werr)
		}
	}
	stageNonTestModule("tools/tillr")
	stageNonTestModule("tools/tillr-gate")
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-watch", "go.mod"),
		[]byte("module github.com/mschulkind-oss/tillr-watch\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nonce := freshNonce(t)
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-watch", "main.go"),
		[]byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-watch", "main_test.go"),
		[]byte("package main\n\nimport \"testing\"\n\nfunc TestWatch(t *testing.T) { if t.Name() == \""+nonce+"\" { t.Fatal() } }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q", "-b", "main")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "base")
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-watch", "main.go"),
		[]byte("package main\nfunc main() { println(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "change")

	args := append(slices.Clone(decl.Command[1:]), "HEAD~1", "HEAD")
	cmd := exec.Command(decl.Command[0], args...)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(),
		"GOCACHE="+sharedGocache(t),
		"YOLO_DURABLE_DIR="+filepath.Join(tmp, "durable"),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("declared command failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "go-affected: 1 package(s)") {
		t.Fatalf("expected 'go-affected: 1 package(s)' in output:\n%s", out)
	}
}

func TestHeavyFailuresReplay(t *testing.T) {
	root := repoRoot(t)
	rootGraph := getRootGraph(t)

	cases := []struct {
		sha         string
		expectedPkg string
	}{
		{"9628978cfc", "github.com/mschulkind-oss/tillr-view"},
		{"9cadb24d06", ""},
		{"129509992c", "github.com/mschulkind-oss/tillr-drain"},
		{"68fb25f77d", "github.com/mschulkind-oss/tillr-view"},
		{"315a213fe4", "github.com/mschulkind-oss/tillr-drain"},
		{"a0b415fc3d", "github.com/mschulkind-oss/tillr-view"},
		{"9298e19241", "github.com/mschulkind-oss/tillr-drain/drain"},
		{"cc31e10d8b", ""},
		{"2838315c85", ""},
		{"dcd11d187a", "github.com/mschulkind-oss/tillr-drain"},
		{"9434198857", ""},
		{"5514f6eda3", "github.com/mschulkind-oss/tillr-run/run"},
		{"a427c165a3", "github.com/mschulkind-oss/tillr-item"},
	}

	probe := exec.Command("git", "-C", root, "cat-file", "-e", cases[0].sha+"^{commit}")
	if err := probe.Run(); err != nil {
		t.Skip("shallow or synthetic fixture clone without historical trunk commits")
	}

	goHits := 0
	deferredHits := 0
	for _, c := range cases {
		changed, err := goaffected.GitChangedPaths(root, c.sha+"~1", c.sha)
		if err != nil {
			t.Fatalf("GitChangedPaths(%s): %v", c.sha, err)
		}
		sel, err := goaffected.SelectAffectedPackages(root, changed, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", c.sha, err)
		}
		if c.expectedPkg != "" {
			found := slices.ContainsFunc(sel.Selected, func(p goaffected.SelectedPackage) bool {
				return p.ImportPath == c.expectedPkg
			})
			if goaffected.DeferredProofPackages[c.expectedPkg] {
				if found {
					t.Fatalf("%s: deferred %s should not be selected pre-merge in %+v", c.sha, c.expectedPkg, sel.Selected)
				}
				selAll, err := goaffected.SelectAffectedPackagesWithDrop(root, changed, nil, map[string]bool{}, rootGraph, nil)
				if err != nil {
					t.Fatalf("SelectAffectedPackagesWithDrop(%s): %v", c.sha, err)
				}
				foundAll := slices.ContainsFunc(selAll.Selected, func(p goaffected.SelectedPackage) bool {
					return p.ImportPath == c.expectedPkg
				})
				if !foundAll {
					t.Fatalf("%s (dropPackages={}): expected %s in %+v", c.sha, c.expectedPkg, selAll.Selected)
				}
				deferredHits++
			} else {
				if !found {
					t.Fatalf("%s: expected %s in %+v", c.sha, c.expectedPkg, sel.Selected)
				}
				goHits++
			}
		}
	}
	if goHits != 8 {
		t.Fatalf("goHits = %d, want 8", goHits)
	}
	if deferredHits != 1 {
		t.Fatalf("deferredHits = %d, want 1", deferredHits)
	}
}

func TestFailureRefusalNamesPackagesAndTestsFarAboveTail(t *testing.T) {
	pkgMain := "github.com/mschulkind-oss/tillr-drain"
	pkgDrain := "github.com/mschulkind-oss/tillr-drain/drain"
	pkgBroken := "github.com/mschulkind-oss/tillr-broken"

	events := []map[string]any{
		{"Action": "run", "Package": pkgMain, "Test": "TestEarlyMainFailure"},
		{"Action": "output", "Package": pkgMain, "Test": "TestEarlyMainFailure",
			"Output": "=== RUN   TestEarlyMainFailure\n"},
		{"Action": "output", "Package": pkgMain, "Test": "TestEarlyMainFailure",
			"Output": "    hook_test.go:42: expected directory match\n"},
		{"Action": "output", "Package": pkgMain, "Test": "TestEarlyMainFailure",
			"Output": "--- FAIL: TestEarlyMainFailure (0.12s)\n"},
		{"Action": "fail", "Package": pkgMain, "Test": "TestEarlyMainFailure", "Elapsed": 0.12},
		{"Action": "run", "Package": pkgMain, "Test": "TestEdgeInputs"},
		{"Action": "output", "Package": pkgMain, "Test": "TestEdgeInputs",
			"Output": "    edge_inputs_test.go:10: main edge mismatch\n"},
		{"Action": "output", "Package": pkgMain, "Test": "TestEdgeInputs",
			"Output": "--- FAIL: TestEdgeInputs (0.01s)\n"},
		{"Action": "fail", "Package": pkgMain, "Test": "TestEdgeInputs", "Elapsed": 0.01},

		{"Action": "run", "Package": pkgDrain, "Test": "TestEarlyDrainFailure"},
		{"Action": "output", "Package": pkgDrain, "Test": "TestEarlyDrainFailure",
			"Output": "    fixer_test.go:99: expected named check\n"},
		{"Action": "output", "Package": pkgDrain, "Test": "TestEarlyDrainFailure",
			"Output": "--- FAIL: TestEarlyDrainFailure (0.25s)\n"},
		{"Action": "fail", "Package": pkgDrain, "Test": "TestEarlyDrainFailure", "Elapsed": 0.25},
		{"Action": "run", "Package": pkgDrain, "Test": "TestEdgeInputs"},
		{"Action": "output", "Package": pkgDrain, "Test": "TestEdgeInputs",
			"Output": "    edge_inputs_test.go:10: drain edge mismatch\n"},
		{"Action": "output", "Package": pkgDrain, "Test": "TestEdgeInputs",
			"Output": "--- FAIL: TestEdgeInputs (0.01s)\n"},
		{"Action": "fail", "Package": pkgDrain, "Test": "TestEdgeInputs", "Elapsed": 0.01},

		{"Action": "run", "Package": pkgDrain, "Test": "TestSubParent"},
		{"Action": "run", "Package": pkgDrain, "Test": "TestSubParent/leaf"},
		{"Action": "output", "Package": pkgDrain, "Test": "TestSubParent/leaf",
			"Output": "        sub_test.go:15: leaf failed\n"},
		{"Action": "output", "Package": pkgDrain, "Test": "TestSubParent/leaf",
			"Output": "    --- FAIL: TestSubParent/leaf (0.01s)\n"},
		{"Action": "fail", "Package": pkgDrain, "Test": "TestSubParent/leaf", "Elapsed": 0.01},
		{"Action": "output", "Package": pkgDrain, "Test": "TestSubParent",
			"Output": "--- FAIL: TestSubParent (0.02s)\n"},
		{"Action": "fail", "Package": pkgDrain, "Test": "TestSubParent", "Elapsed": 0.02},
	}

	for i := 0; i < 120; i++ {
		events = append(events,
			map[string]any{"Action": "output", "Package": pkgMain, "Output": "main trailing log line " + strconv.Itoa(i) + "\n"},
			map[string]any{"Action": "output", "Package": pkgDrain, "Output": "drain trailing log line " + strconv.Itoa(i) + "\n"},
		)
	}
	events = append(events,
		map[string]any{"Action": "output", "Package": pkgMain, "Output": "FAIL\t" + pkgMain + "\t1.23s\n"},
		map[string]any{"Action": "fail", "Package": pkgMain, "Elapsed": 1.23},
		map[string]any{"Action": "output", "Package": pkgDrain, "Output": "FAIL\t" + pkgDrain + "\t2.34s\n"},
		map[string]any{"Action": "fail", "Package": pkgDrain, "Elapsed": 2.34},
		map[string]any{"Action": "output", "Package": pkgBroken, "Output": "FAIL\t" + pkgBroken + " [setup failed]\n"},
		map[string]any{"Action": "fail", "Package": pkgBroken, "Elapsed": 0.01},
	)

	var sb strings.Builder
	for _, ev := range events {
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(raw)
		sb.WriteByte('\n')
	}

	parsed, readable := goaffected.ParseGoTestJSON(sb.String())
	if !reflect.DeepEqual(parsed[pkgMain].FailedTests, []string{"TestEarlyMainFailure", "TestEdgeInputs"}) {
		t.Fatalf("pkgMain failed_tests = %v", parsed[pkgMain].FailedTests)
	}
	if !reflect.DeepEqual(parsed[pkgDrain].FailedTests, []string{"TestEarlyDrainFailure", "TestEdgeInputs", "TestSubParent/leaf"}) {
		t.Fatalf("pkgDrain failed_tests = %v", parsed[pkgDrain].FailedTests)
	}
	if len(parsed[pkgBroken].FailedTests) != 0 || parsed[pkgBroken].Passed == nil || *parsed[pkgBroken].Passed {
		t.Fatalf("pkgBroken = %+v", parsed[pkgBroken])
	}

	summary := goaffected.FormatFailureSummary([]goaffected.FailedPackage{
		{Package: pkgMain, Tests: parsed[pkgMain].FailedTests},
		{Package: pkgDrain, Tests: parsed[pkgDrain].FailedTests},
		{Package: pkgBroken, Tests: parsed[pkgBroken].FailedTests},
	})
	fullOutput := "go-affected: 3 package(s) (0 cached, selection 10ms, slot_wait 0ms)\n" + readable + summary
	allLines := strings.Split(strings.TrimSuffix(fullOutput, "\n"), "\n")
	if len(allLines) <= excerptLines*3 {
		t.Fatalf("expected > %d lines, got %d", excerptLines*3, len(allLines))
	}
	earlyIdx := -1
	for i, ln := range allLines {
		if strings.Contains(ln, "TestEarlyMainFailure") {
			earlyIdx = i
			break
		}
	}
	if earlyIdx < 0 || len(allLines)-earlyIdx <= excerptLines*2 {
		t.Fatalf("earlyIdx=%d len=%d", earlyIdx, len(allLines))
	}

	tailExcerpt := strings.Join(allLines[len(allLines)-excerptLines:], "\n")
	for _, needle := range []string{
		"go-affected: failing packages and tests:",
		"  " + pkgMain + ": TestEarlyMainFailure, TestEdgeInputs",
		"  " + pkgDrain + ": TestEarlyDrainFailure, TestEdgeInputs, TestSubParent/leaf",
		"  " + pkgBroken + ": (no failing test named)",
	} {
		if !strings.Contains(tailExcerpt, needle) {
			t.Fatalf("tail excerpt missing %q:\n%s", needle, tailExcerpt)
		}
	}

	cases := goFailureCases(fullOutput)
	for _, want := range []goFailureCase{
		{Name: "TestEarlyMainFailure", File: "hook_test.go", Line: 42},
		{Name: "TestEdgeInputs", File: "edge_inputs_test.go", Line: 10},
		{Name: "TestEarlyDrainFailure", File: "fixer_test.go", Line: 99},
		{Name: "TestSubParent/leaf", File: "sub_test.go", Line: 15},
	} {
		if !slices.ContainsFunc(cases, func(c goFailureCase) bool {
			return c.Name == want.Name && c.File == want.File && c.Line == want.Line
		}) {
			t.Fatalf("missing failure case %+v in %+v", want, cases)
		}
	}
}

func TestDrainSubpackageIsolation(t *testing.T) {
	root := repoRoot(t)
	rootGraph := getRootGraph(t)

	subpkgs := []string{"workflow", "remotesync", "fixer", "heavyrun", "internal/drainmodel"}
	subpkgIPs := make(map[string]bool, len(subpkgs))
	for _, sub := range subpkgs {
		subpkgIPs["github.com/mschulkind-oss/tillr-drain/"+sub] = true
	}

	// 1. Changing drain production or test files runs only targeted tests of
	//    tillr-drain/drain (never the whole package) and selects none of the extracted
	//    subpackages.
	for _, drainPath := range []string{
		"tools/tillr-drain/drain/loop.go",
		"tools/tillr-drain/drain/loop_test.go",
	} {
		sel, err := goaffected.SelectAffectedPackages(root, []string{drainPath}, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", drainPath, err)
		}
		for _, item := range sel.Selected {
			if item.ImportPath == "github.com/mschulkind-oss/tillr-drain/drain" && len(item.SelectedTests) == 0 {
				t.Fatalf("%s selected the whole deferred tillr-drain/drain", drainPath)
			}
			if subpkgIPs[item.ImportPath] {
				t.Fatalf("%s unexpectedly selected %s", drainPath, item.ImportPath)
			}
		}
	}

	// 2. Changing a *_test.go file in any extracted subpackage selects ONLY that subpackage
	//    (plus root github.com/mschulkind-oss/tillr-drain narrowed to its read_tests on
	//    tools/tillr-drain/) within tillr-drain.
	subpkgTests := map[string]string{
		"workflow":            "tools/tillr-drain/workflow/workflow_test.go",
		"remotesync":          "tools/tillr-drain/remotesync/remote_sync_test.go",
		"fixer":               "tools/tillr-drain/fixer/fixer_test.go",
		"heavyrun":            "tools/tillr-drain/heavyrun/heavy_ack_test.go",
		"internal/drainmodel": "tools/tillr-drain/internal/drainmodel/errors_test.go",
	}
	wantRootDrainTests := []string{
		"TestAllDefinedHoldReasonsAreClassified",
		"TestArchitecture",
		"TestEveryReasonConstantHasAHoldRule",
	}
	for sub, testPath := range subpkgTests {
		sel, err := goaffected.SelectAffectedPackages(root, []string{testPath}, nil, rootGraph, nil)
		if err != nil {
			t.Fatalf("SelectAffectedPackages(%s): %v", testPath, err)
		}
		want := "github.com/mschulkind-oss/tillr-drain/" + sub
		var drainIPs []string
		for _, item := range sel.Selected {
			if strings.HasPrefix(item.ImportPath, "github.com/mschulkind-oss/tillr-drain") {
				if item.ImportPath == "github.com/mschulkind-oss/tillr-drain" {
					if !sameStringSet(item.SelectedTests, wantRootDrainTests) {
						t.Fatalf("%s: root tillr-drain tests = %v, want %v", sub, item.SelectedTests, wantRootDrainTests)
					}
					continue
				}
				drainIPs = append(drainIPs, item.ImportPath)
			}
		}
		if len(drainIPs) != 1 || drainIPs[0] != want {
			t.Fatalf("%s: got drainIPs=%v (all=%+v), want only %s", sub, drainIPs, sel.Selected, want)
		}
	}

	// 3. Changing workflow.go selects workflow and root tillr-drain (fast pre-merge packages),
	// and does NOT select deferred tillr-drain/drain, remotesync, fixer, heavyrun, heavy, or internal/drainmodel.
	sel, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/workflow/workflow.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(workflow.go): %v", err)
	}
	selectedSet := make(map[string]bool, len(sel.Selected))
	for _, item := range sel.Selected {
		selectedSet[item.ImportPath] = true
	}
	for _, want := range []string{
		"github.com/mschulkind-oss/tillr-drain/workflow",
		"github.com/mschulkind-oss/tillr-drain",
	} {
		if !selectedSet[want] {
			t.Fatalf("workflow.go missing %s in %+v", want, sel.Selected)
		}
	}
	for _, forbidden := range []string{
		"github.com/mschulkind-oss/tillr-drain/drain",
		"github.com/mschulkind-oss/tillr-drain/remotesync",
		"github.com/mschulkind-oss/tillr-drain/fixer",
		"github.com/mschulkind-oss/tillr-drain/heavyrun",
		"github.com/mschulkind-oss/tillr-drain/heavy",
		"github.com/mschulkind-oss/tillr-drain/internal/drainmodel",
	} {
		if selectedSet[forbidden] {
			t.Fatalf("workflow.go unexpectedly selected %s", forbidden)
		}
	}
}

func TestDrainInternalPackagesRunPreMergeOQDPD1OptionA(t *testing.T) {
	root := repoRoot(t)
	rootGraph := getRootGraph(t)

	// OQ-DPD1 Option A: only tillr-drain/drain is deferred among tillr-drain packages;
	// every extracted tools/tillr-drain/internal/* package runs in pre-merge go-affected.
	for pkg := range goaffected.DeferredProofPackages {
		if strings.HasPrefix(pkg, "github.com/mschulkind-oss/tillr-drain") &&
			pkg != "github.com/mschulkind-oss/tillr-drain/drain" {
			t.Fatalf("DeferredProofPackages must defer only tillr-drain/drain within tillr-drain, found %s", pkg)
		}
	}
	if !goaffected.DeferredProofPackages["github.com/mschulkind-oss/tillr-drain/drain"] {
		t.Fatal("DeferredProofPackages missing github.com/mschulkind-oss/tillr-drain/drain")
	}

	deferred, _, _ := goaffected.ResolveDeferredPackages(root)
	if !deferred["github.com/mschulkind-oss/tillr-drain/drain"] {
		t.Fatal("ResolveDeferredPackages missing github.com/mschulkind-oss/tillr-drain/drain")
	}
	for pkg := range deferred {
		if strings.HasPrefix(pkg, "github.com/mschulkind-oss/tillr-drain/internal/") {
			t.Fatalf("ResolveDeferredPackages unexpectedly deferred internal package %s", pkg)
		}
	}

	const internalPrefix = "github.com/mschulkind-oss/tillr-drain/internal/"
	var internalPkgs []string
	for _, ip := range rootGraph.ModuleTestPkgs["tools/tillr-drain"] {
		if strings.HasPrefix(ip, internalPrefix) {
			internalPkgs = append(internalPkgs, ip)
		}
	}
	if len(internalPkgs) == 0 {
		t.Fatal("expected at least one tools/tillr-drain/internal/* test package")
	}

	edges, err := goaffected.LoadEdges(root)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	edgeCache := goaffected.NewEdgeDigestCache()

	for _, ip := range internalPkgs {
		info := rootGraph.PkgInfo[ip]
		if len(info.TestFiles) == 0 {
			t.Fatalf("%s has no TestFiles", ip)
		}
		changedPath := filepath.ToSlash(filepath.Join(info.DirRel, info.TestFiles[0]))
		sel, err := goaffected.SelectAffectedPackagesWithOptions(root, []string{changedPath}, goaffected.SelectOptions{
			Graph:     rootGraph,
			Edges:     edges,
			EdgeCache: edgeCache,
		})
		if err != nil {
			t.Fatalf("SelectAffectedPackagesWithOptions(%s): %v", changedPath, err)
		}
		if slices.Contains(sel.DeferredPostMerge, ip) || slices.Contains(sel.DeferredOverBudget, ip) {
			t.Fatalf("%s was deferred (postMerge=%v overBudget=%v)", ip, sel.DeferredPostMerge, sel.DeferredOverBudget)
		}
		found := false
		for _, item := range sel.Selected {
			if item.ImportPath == ip {
				found = true
				if len(item.SelectedTests) != 0 {
					t.Fatalf("%s selected only targeted tests %v; expected full pre-merge subpackage run", ip, item.SelectedTests)
				}
				break
			}
		}
		if !found {
			t.Fatalf("%s was not selected pre-merge for %s (selected=%+v)", ip, changedPath, sel.Selected)
		}
	}
}

func TestCheckDrainTestParity(t *testing.T) {
	initRepo := func(t *testing.T) (string, string) {
		t.Helper()
		dir := t.TempDir()
		runGit := func(args ...string) string {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		runGit("init")
		runGit("config", "user.name", "Test")
		runGit("config", "user.email", "test@example.com")

		write := func(rel, body string) {
			t.Helper()
			full := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write("tools/tillr-drain/drain/a_test.go", "package drain\nimport \"testing\"\nfunc TestAlpha(t *testing.T) {}\nfunc TestBeta(t *testing.T) {}\n")
		runGit("add", ".")
		runGit("commit", "-m", "base")
		base := runGit("rev-parse", "HEAD")
		return dir, base
	}

	t.Run("whole-file move passes", func(t *testing.T) {
		dir, base := initRepo(t)
		oldPath := filepath.Join(dir, "tools", "tillr-drain", "drain", "a_test.go")
		newDir := filepath.Join(dir, "tools", "tillr-drain", "internal", "drainmodel")
		if err := os.MkdirAll(newDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(newDir, "a_test.go"), []byte("package drainmodel\nimport \"testing\"\nfunc TestAlpha(t *testing.T) {}\nfunc TestBeta(t *testing.T) {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(oldPath); err != nil {
			t.Fatal(err)
		}
		if err := goaffected.CheckDrainTestParity(dir, base, "HEAD", []string{"tools/tillr-drain/drain/a_test.go"}); err != nil {
			t.Fatalf("expected move to pass parity: %v", err)
		}
	})

	t.Run("dropped test fails", func(t *testing.T) {
		dir, base := initRepo(t)
		oldPath := filepath.Join(dir, "tools", "tillr-drain", "drain", "a_test.go")
		newDir := filepath.Join(dir, "tools", "tillr-drain", "internal", "drainmodel")
		if err := os.MkdirAll(newDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(newDir, "a_test.go"), []byte("package drainmodel\nimport \"testing\"\nfunc TestAlpha(t *testing.T) {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(oldPath); err != nil {
			t.Fatal(err)
		}
		err := goaffected.CheckDrainTestParity(dir, base, "HEAD", []string{"tools/tillr-drain/drain/a_test.go"})
		if err == nil || !strings.Contains(err.Error(), "TestBeta") {
			t.Fatalf("expected TestBeta parity failure, got %v", err)
		}
	})

	t.Run("lowercased test fails", func(t *testing.T) {
		dir, base := initRepo(t)
		oldPath := filepath.Join(dir, "tools", "tillr-drain", "drain", "a_test.go")
		newDir := filepath.Join(dir, "tools", "tillr-drain", "internal", "drainmodel")
		if err := os.MkdirAll(newDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(newDir, "a_test.go"), []byte("package drainmodel\nimport \"testing\"\nfunc TestAlpha(t *testing.T) {}\nfunc Testbeta(t *testing.T) {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(oldPath); err != nil {
			t.Fatal(err)
		}
		err := goaffected.CheckDrainTestParity(dir, base, "HEAD", []string{"tools/tillr-drain/drain/a_test.go"})
		if err == nil || !strings.Contains(err.Error(), "TestBeta") {
			t.Fatalf("expected TestBeta parity failure for lowercased Testbeta, got %v", err)
		}
	})

	t.Run("declared retired test passes on disk and explicit revision", func(t *testing.T) {
		dir, base := initRepo(t)
		oldPath := filepath.Join(dir, "tools", "tillr-drain", "drain", "a_test.go")
		if err := os.Remove(oldPath); err != nil {
			t.Fatal(err)
		}
		manifestPath := filepath.Join(dir, "tools", "tillr-drain", "retired-tests.json")
		manifest := `{"retired":[{"test":"TestAlpha","reason":"retired subsystem"},{"test":"TestBeta","reason":"retired subsystem"}]}`
		if err := os.WriteFile(manifestPath, []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := goaffected.CheckDrainTestParity(dir, base, "HEAD", []string{"tools/tillr-drain/drain/a_test.go", "tools/tillr-drain/retired-tests.json"}); err != nil {
			t.Fatalf("expected retired tests to pass from disk: %v", err)
		}
		runGit(t, dir, "add", "-A")
		runGit(t, dir, "commit", "-m", "retire")
		headSHA := runGit(t, dir, "rev-parse", "HEAD")
		if err := goaffected.CheckDrainTestParity(dir, base, headSHA, []string{"tools/tillr-drain/drain/a_test.go", "tools/tillr-drain/retired-tests.json"}); err != nil {
			t.Fatalf("expected retired tests to pass at explicit revision: %v", err)
		}
	})

	t.Run("undeclared dropped test still fails with manifest", func(t *testing.T) {
		dir, base := initRepo(t)
		oldPath := filepath.Join(dir, "tools", "tillr-drain", "drain", "a_test.go")
		if err := os.Remove(oldPath); err != nil {
			t.Fatal(err)
		}
		manifestPath := filepath.Join(dir, "tools", "tillr-drain", "retired-tests.json")
		manifest := `{"retired":[{"test":"TestAlpha","reason":"retired subsystem"}]}`
		if err := os.WriteFile(manifestPath, []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		err := goaffected.CheckDrainTestParity(dir, base, "HEAD", []string{"tools/tillr-drain/drain/a_test.go", "tools/tillr-drain/retired-tests.json"})
		if err == nil || !strings.Contains(err.Error(), "TestBeta") {
			t.Fatalf("expected TestBeta parity failure, got %v", err)
		}
	})

	t.Run("stale retired entry still present at head fails", func(t *testing.T) {
		dir, base := initRepo(t)
		manifestPath := filepath.Join(dir, "tools", "tillr-drain", "retired-tests.json")
		manifest := `{"retired":[{"test":"TestAlpha","reason":"still exists"}]}`
		if err := os.WriteFile(manifestPath, []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		err := goaffected.CheckDrainTestParity(dir, base, "HEAD", []string{"tools/tillr-drain/retired-tests.json"})
		if err == nil || !strings.Contains(err.Error(), "stale") || !strings.Contains(err.Error(), "TestAlpha") {
			t.Fatalf("expected stale TestAlpha failure, got %v", err)
		}
	})

	t.Run("invalid manifest entries fail", func(t *testing.T) {
		cases := []struct {
			name     string
			manifest string
			want     string
		}{
			{"invalid name", `{"retired":[{"test":"helperFunc","reason":"bad"}]}`, "invalid test name"},
			{"missing reason", `{"retired":[{"test":"TestAlpha","reason":"   "}]}`, "non-empty reason"},
			{"duplicate", `{"retired":[{"test":"TestAlpha","reason":"a"},{"test":"TestAlpha","reason":"b"}]}`, "duplicate"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir, base := initRepo(t)
				manifestPath := filepath.Join(dir, "tools", "tillr-drain", "retired-tests.json")
				if err := os.WriteFile(manifestPath, []byte(tc.manifest), 0o644); err != nil {
					t.Fatal(err)
				}
				err := goaffected.CheckDrainTestParity(dir, base, "HEAD", []string{"tools/tillr-drain/retired-tests.json"})
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("expected error containing %q, got %v", tc.want, err)
				}
			})
		}
	})
}

func TestMaxShardsScalesWithCPUCount(t *testing.T) {
	hostCPUs := runtime.NumCPU()
	expectedHost := 12
	if hostCPUs > 0 {
		expectedHost = 2 * hostCPUs
	}
	if got := goaffected.MaxShards(0); got != expectedHost {
		t.Fatalf("MaxShards(0) = %d, want %d (NumCPU=%d)", got, expectedHost, hostCPUs)
	}
	for _, cpus := range []int{1, 4, 8, 16, 32} {
		if got := goaffected.MaxShards(cpus); got != 2*cpus {
			t.Fatalf("MaxShards(%d) = %d, want %d", cpus, got, 2*cpus)
		}
	}
	// Negative cpuCount falls back to runtime.NumCPU().
	if got := goaffected.MaxShards(-1); got != expectedHost {
		t.Fatalf("MaxShards(-1) = %d, want %d", got, expectedHost)
	}

	// Shard count calculation scales past 12 up to MaxShards(cpus) for both unnarrowed and narrowed sets.
	shardCountUnnarrowed := func(totalTests, cpus int) int {
		sc := totalTests / 125
		if sc < goaffected.MinShards {
			sc = goaffected.MinShards
		}
		if maxS := goaffected.MaxShards(cpus); sc > maxS {
			sc = maxS
		}
		return sc
	}
	if got := shardCountUnnarrowed(2500, 8); got != 16 {
		t.Fatalf("unnarrowed(2500, 8) = %d, want 16", got)
	}
	if got := shardCountUnnarrowed(2500, 16); got != 20 {
		t.Fatalf("unnarrowed(2500, 16) = %d, want 20", got)
	}
	if got := shardCountUnnarrowed(5000, 16); got != 32 {
		t.Fatalf("unnarrowed(5000, 16) = %d, want 32", got)
	}

	shardCountNarrowed := func(estTotal float64, cpus int) int {
		sc := int((estTotal + goaffected.NarrowedShardDurationThreshold - 1e-9) / goaffected.NarrowedShardDurationThreshold)
		if sc < 2 {
			sc = 2
		}
		if maxS := goaffected.MaxShards(cpus); sc > maxS {
			sc = maxS
		}
		return sc
	}
	if got := shardCountNarrowed(500.0, 8); got != 16 {
		t.Fatalf("narrowed(500s, 8) = %d, want 16", got)
	}
	if got := shardCountNarrowed(500.0, 16); got != 20 {
		t.Fatalf("narrowed(500s, 16) = %d, want 20", got)
	}
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa := slices.Clone(a)
	sb := slices.Clone(b)
	slices.Sort(sa)
	slices.Sort(sb)
	return reflect.DeepEqual(sa, sb)
}

func TestCrossModuleSourceScanningEdges(t *testing.T) {
	root := repoRoot(t)
	rootGraph := getRootGraph(t)
	edges, err := goaffected.LoadEdges(root)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	modules, err := goaffected.DiscoverTillrModules(root)
	if err != nil {
		t.Fatalf("DiscoverTillrModules: %v", err)
	}
	const (
		defPkg    = "github.com/mschulkind-oss/tillr/definition"
		defTest   = "TestNameOnlyInOneConstantAndOnlyLifecycleConsumers"
		storePkg  = "github.com/mschulkind-oss/tillr/store"
		storeTest = "TestEveryStoreProgramFlushesTheSQLiteTraceOnExit"
		confPkg   = "github.com/mschulkind-oss/tillr/conformance"
		confTest  = "TestContracts"
	)
	if _, ok := edges[defPkg]; !ok {
		t.Fatalf("missing %s in edges", defPkg)
	}
	if _, ok := edges[storePkg]; !ok {
		t.Fatalf("missing %s in edges", storePkg)
	}
	if _, ok := edges[confPkg]; !ok {
		t.Fatalf("missing %s in edges", confPkg)
	}

	for _, mod := range modules {
		rule := mod + "/"
		if !slices.Contains(edges[defPkg].Reads, rule) {
			t.Fatalf("%s missing %q in reads: %v", defPkg, rule, edges[defPkg].Reads)
		}
		if !slices.Contains(edges[defPkg].ReadTests[rule], defTest) {
			t.Fatalf("%s missing %s in read_tests[%q]: %v", defPkg, defTest, rule, edges[defPkg].ReadTests[rule])
		}
		sampleDir := mod
		if mod == "tools/tillr" {
			sampleDir = "tools/tillr/vantage"
		}
		for _, samplePath := range []string{
			sampleDir + "/synthetic_charter_probe_test.go",
			sampleDir + "/synthetic_charter_probe.go",
		} {
			sel, err := goaffected.SelectAffectedPackages(root, []string{samplePath}, nil, rootGraph, nil)
			if err != nil {
				t.Fatalf("SelectAffectedPackages(%s): %v", samplePath, err)
			}
			byPkg := make(map[string]goaffected.SelectedPackage, len(sel.Selected))
			for _, item := range sel.Selected {
				byPkg[item.ImportPath] = item
			}
			defItem, ok := byPkg[defPkg]
			if !ok {
				t.Fatalf("%s: missing %s in selection", samplePath, defPkg)
			}
			if defItem.Reason != "edge" {
				t.Fatalf("%s: %s reason=%q, want edge", samplePath, defPkg, defItem.Reason)
			}
			if !reflect.DeepEqual(defItem.SelectedTests, []string{defTest}) {
				t.Fatalf("%s: %s SelectedTests=%v, want [%s]", samplePath, defPkg, defItem.SelectedTests, defTest)
			}
			if mod != "tools/tillr" {
				if !slices.Contains(edges[storePkg].Reads, rule) {
					t.Fatalf("%s missing %q in reads: %v", storePkg, rule, edges[storePkg].Reads)
				}
				if !slices.Contains(edges[storePkg].ReadTests[rule], storeTest) {
					t.Fatalf("%s missing %s in read_tests[%q]: %v", storePkg, storeTest, rule, edges[storePkg].ReadTests[rule])
				}
				storeItem, ok := byPkg[storePkg]
				if !ok {
					t.Fatalf("%s: missing %s in selection", samplePath, storePkg)
				}
				if storeItem.Reason != "edge" {
					t.Fatalf("%s: %s reason=%q, want edge", samplePath, storePkg, storeItem.Reason)
				}
				if !reflect.DeepEqual(storeItem.SelectedTests, []string{storeTest}) {
					t.Fatalf("%s: %s SelectedTests=%v, want [%s]", samplePath, storePkg, storeItem.SelectedTests, storeTest)
				}
			}
		}
	}

	// TestClassificationScanGoSites in tools/tillr-gate walks tools/tillr-gate and tools/tillr-drain.
	const gatePkg = "github.com/mschulkind-oss/tillr-gate"
	const scanTest = "TestClassificationScanGoSites"
	if _, ok := edges[gatePkg]; !ok {
		t.Fatalf("missing %s in go-test-edges.json", gatePkg)
	}
	for _, rule := range []string{"tools/tillr-drain/", "tools/tillr-gate/"} {
		if !slices.Contains(edges[gatePkg].Reads, rule) {
			t.Fatalf("%s missing %q in reads: %v", gatePkg, rule, edges[gatePkg].Reads)
		}
		if !slices.Contains(edges[gatePkg].ReadTests[rule], scanTest) {
			t.Fatalf("%s missing %s in read_tests[%q]: %v", gatePkg, scanTest, rule, edges[gatePkg].ReadTests[rule])
		}
	}
	refusalSel, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/internal/runhistory/refusal_cases.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(refusal_cases.go): %v", err)
	}
	refusalByPkg := make(map[string]goaffected.SelectedPackage, len(refusalSel.Selected))
	for _, item := range refusalSel.Selected {
		refusalByPkg[item.ImportPath] = item
	}
	gateItem, ok := refusalByPkg[gatePkg]
	if !ok {
		t.Fatalf("missing %s in refusal_cases.go selection", gatePkg)
	}
	if gateItem.Reason != "edge" {
		t.Fatalf("%s reason=%q, want edge", gatePkg, gateItem.Reason)
	}
	if !reflect.DeepEqual(gateItem.SelectedTests, []string{scanTest}) {
		t.Fatalf("%s SelectedTests=%v, want [%s]", gatePkg, gateItem.SelectedTests, scanTest)
	}
}

func TestCandidateGateFailsOnUndeclaredGoModule(t *testing.T) {
	root := repoRoot(t)
	declPath := filepath.Join(root, "tools", "gate", "checks", "go-edges.json")
	declRaw, err := os.ReadFile(declPath)
	if err != nil {
		t.Fatalf("ReadFile(go-edges.json): %v", err)
	}
	var decl map[string]any
	if err := json.Unmarshal(declRaw, &decl); err != nil {
		t.Fatalf("Unmarshal(go-edges.json): %v", err)
	}
	if decl["id"] != "go-edges" || decl["scope"] != "tree" || decl["tier"] != "fast" {
		t.Fatalf("unexpected go-edges.json declaration: %v", decl)
	}

	tmpPath := filepath.Join(scratchRoot(t), "ga-cand-edges-"+freshNonce(t))
	if err := os.MkdirAll(tmpPath, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpPath) })

	runner := buildTillrGateBinary(t, filepath.Join(tmpPath, "tillr-gate"))

	repo := filepath.Join(tmpPath, "repo")
	checksDir := filepath.Join(repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	copyInto := func(src, dst string) {
		raw, rerr := os.ReadFile(src)
		if rerr != nil {
			t.Fatalf("ReadFile(%s): %v", src, rerr)
		}
		if werr := os.WriteFile(dst, raw, 0o755); werr != nil {
			t.Fatalf("WriteFile(%s): %v", dst, werr)
		}
	}
	copyInto(declPath, filepath.Join(checksDir, "go-edges.json"))
	repoGateBin := filepath.Join(repo, "tools", "gate", "repo-gate")
	buildRepoGateBinary(t, repoGateBin)

	for _, mod := range []struct {
		dir string
		ip  string
	}{
		{"tools/tillr", "github.com/mschulkind-oss/tillr"},
		{"tools/tillr-existing", "github.com/mschulkind-oss/tillr-existing"},
	} {
		d := filepath.Join(repo, filepath.FromSlash(mod.dir))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "go.mod"), []byte("module "+mod.ip+"\n\ngo 1.22\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	const (
		defPkg    = "github.com/mschulkind-oss/tillr/definition"
		defTest   = "TestNameOnlyInOneConstantAndOnlyLifecycleConsumers"
		storePkg  = "github.com/mschulkind-oss/tillr/store"
		storeTest = "TestEveryStoreProgramFlushesTheSQLiteTraceOnExit"
		confPkg   = "github.com/mschulkind-oss/tillr/conformance"
		confTest  = "TestContracts"
	)
	edges := map[string]goaffected.EdgeSpec{
		defPkg: {
			Builds: []string{},
			Reads:  []string{"tools/tillr-existing/", "tools/tillr/"},
			ReadTests: map[string][]string{
				"tools/tillr-existing/": {defTest},
				"tools/tillr/":          {defTest},
			},
		},
		storePkg: {
			Builds: []string{},
			Reads:  []string{"tools/tillr-existing/"},
			ReadTests: map[string][]string{
				"tools/tillr-existing/": {storeTest},
			},
		},
		confPkg: {
			Builds: []string{},
			Reads:  []string{"tools/tillr-existing/", "tools/tillr/"},
			ReadTests: map[string][]string{
				"tools/tillr-existing/": {confTest},
				"tools/tillr/":          {confTest},
			},
		},
	}
	edgesPath := filepath.Join(repo, "tools", "gate", "go-test-edges.json")
	writeEdges := func() {
		raw, merr := json.MarshalIndent(edges, "", "  ")
		if merr != nil {
			t.Fatal(merr)
		}
		if werr := os.WriteFile(edgesPath, append(raw, '\n'), 0o644); werr != nil {
			t.Fatal(werr)
		}
	}
	for _, pkgDir := range []string{"definition", "store", "conformance"} {
		dir := filepath.Join(repo, "tools", "tillr", pkgDir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stub := "package " + pkgDir + "_test\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestEdgeInputs(t *testing.T) { _ = os.Getenv(\"TILLR_GATE_EDGE_INPUTS\") }\n"
		if err := os.WriteFile(filepath.Join(dir, "edge_inputs_test.go"), []byte(stub), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeEdges()

	env := goaffected.BuildEnv()
	gitEnv := append(slices.Clone(env),
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = gitEnv
		out, gerr := cmd.CombinedOutput()
		if gerr != nil {
			t.Fatalf("git %v: %v\n%s", args, gerr, string(out))
		}
		return strings.TrimSpace(string(out))
	}

	git("init")
	git("add", ".")
	git("commit", "-m", "base")
	base := git("rev-parse", "HEAD")

	// Add a new Go module under tools/ without declaring it in go-test-edges.json.
	newModDir := filepath.Join(repo, "tools", "tillr-new")
	if err := os.MkdirAll(newModDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newModDir, "go.mod"), []byte("module github.com/mschulkind-oss/tillr-new\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "tools/tillr-new/go.mod")
	git("commit", "-m", "add undeclared module")
	headMissing := git("rev-parse", "HEAD")

	runGate := func(headRev, logsDir string) (int, map[string]map[string]any) {
		cmd := exec.Command(runner, "checks", "--fast-tree", "--scope-to-change",
			"--base", base, "--head", headRev, "--worktree", repo,
			"--checks", checksDir, "--logs", logsDir)
		cmd.Dir = repo
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		rerr := cmd.Run()
		rc := 0
		if rerr != nil {
			var exitErr *exec.ExitError
			if errors.As(rerr, &exitErr) {
				rc = exitErr.ExitCode()
			} else {
				rc = 1
			}
		}
		firstLine := strings.SplitN(strings.TrimSpace(stdout.String()), "\n", 2)[0]
		var verdict struct {
			Payload struct {
				Checks []map[string]any `json:"checks"`
			} `json:"payload"`
		}
		if jerr := json.Unmarshal([]byte(firstLine), &verdict); jerr != nil {
			t.Fatalf("parse verdict JSON (%v): stdout=%q stderr=%q", jerr, stdout.String(), stderr.String())
		}
		byID := make(map[string]map[string]any, len(verdict.Payload.Checks))
		for _, c := range verdict.Payload.Checks {
			if id, ok := c["check_id"].(string); ok {
				byID[id] = c
			}
		}
		return rc, byID
	}

	logsFail := filepath.Join(tmpPath, "logs-fail")
	rcFail, checksFail := runGate(headMissing, logsFail)
	if rcFail == 0 {
		t.Fatalf("expected non-zero rc for undeclared module, got 0")
	}
	if checksFail["go-edges"]["result"] != "fail" {
		t.Fatalf("expected go-edges fail, got %v", checksFail["go-edges"])
	}
	logFiles, _ := filepath.Glob(filepath.Join(logsFail, "*.log"))
	var logBuilder strings.Builder
	for _, lf := range logFiles {
		raw, _ := os.ReadFile(lf)
		logBuilder.Write(raw)
		logBuilder.WriteByte('\n')
	}
	logTexts := logBuilder.String()
	if !strings.Contains(logTexts, "tools/tillr-new/") || !strings.Contains(logTexts, "tools/gate/go-test-edges.json") {
		t.Fatalf("expected log to mention tools/tillr-new/ and go-test-edges.json, got:\n%s", logTexts)
	}

	// Now declare tools/tillr-new/ in both source-scanning packages; the candidate gate passes.
	eDef := edges[defPkg]
	eDef.Reads = append(eDef.Reads, "tools/tillr-new/")
	eDef.ReadTests["tools/tillr-new/"] = []string{defTest}
	edges[defPkg] = eDef
	eStore := edges[storePkg]
	eStore.Reads = append(eStore.Reads, "tools/tillr-new/")
	eStore.ReadTests["tools/tillr-new/"] = []string{storeTest}
	edges[storePkg] = eStore
	eConf := edges[confPkg]
	eConf.Reads = append(eConf.Reads, "tools/tillr-new/")
	eConf.ReadTests["tools/tillr-new/"] = []string{confTest}
	edges[confPkg] = eConf
	writeEdges()

	git("add", "tools/gate/go-test-edges.json")
	git("commit", "-m", "declare new module in edges")
	headDeclared := git("rev-parse", "HEAD")

	logsPass := filepath.Join(tmpPath, "logs-pass")
	rcPass, checksPass := runGate(headDeclared, logsPass)
	if rcPass != 0 {
		t.Fatalf("expected rc 0 after declaring module, got %d (%v)", rcPass, checksPass)
	}
	if checksPass["go-edges"]["result"] != "pass" {
		t.Fatalf("expected go-edges pass, got %v", checksPass["go-edges"])
	}
}

func TestSelectAffectedPackagesContractConsumers(t *testing.T) {
	root := repoRoot(t)
	rootGraph := getRootGraph(t)

	// 1. Changing tools/tillr-drain/contract/... selects contract tests of consumers
	//    declaring an expectation on tillr-drain (tillr-view, tillr-item).
	selDrain, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/contract/why/empty-queue/why.json"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(tillr-drain contract): %v", err)
	}
	byPkg := make(map[string]goaffected.SelectedPackage, len(selDrain.Selected))
	for _, item := range selDrain.Selected {
		byPkg[item.ImportPath] = item
	}
	for _, tc := range []struct {
		pkg  string
		want string
	}{
		{"github.com/mschulkind-oss/tillr-view", "TestContractProvidedSurface"},
		{"github.com/mschulkind-oss/tillr-item", "TestContractItemStates"},
	} {
		sp, ok := byPkg[tc.pkg]
		if !ok {
			t.Fatalf("expected %s to be selected when tools/tillr-drain/contract/ changes", tc.pkg)
		}
		if sp.Reason != "edge" {
			t.Fatalf("%s reason = %q, want edge", tc.pkg, sp.Reason)
		}
		if !slices.Contains(sp.SelectedTests, tc.want) {
			t.Fatalf("%s SelectedTests = %v, want %s included", tc.pkg, sp.SelectedTests, tc.want)
		}
	}

	// 2. Changing tools/tillr-item/contract/... selects contract tests of tillr-view
	//    (declares item-* and delegate tillr-item) and tillr-loop (declares item-* expectations),
	//    and does not select tillr-roll.
	selItem, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-item/contract/provides"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(tillr-item contract): %v", err)
	}
	byItemPkg := make(map[string]goaffected.SelectedPackage, len(selItem.Selected))
	for _, item := range selItem.Selected {
		byItemPkg[item.ImportPath] = item
	}
	viewItem, ok := byItemPkg["github.com/mschulkind-oss/tillr-view"]
	if !ok {
		t.Fatalf("expected tillr-view to be selected when tools/tillr-item/contract/ changes")
	}
	if viewItem.Reason != "edge" || !slices.Contains(viewItem.SelectedTests, "TestContractItemExpectations") {
		t.Fatalf("unexpected tillr-view selection: %+v", viewItem)
	}
	loopItem, ok := byItemPkg["github.com/mschulkind-oss/tillr-loop"]
	if !ok {
		t.Fatalf("expected tillr-loop to be selected when tools/tillr-item/contract/ changes")
	}
	if loopItem.Reason != "edge" || !slices.Contains(loopItem.SelectedTests, "TestContractProviderFacesValidateComposedInvocations") {
		t.Fatalf("unexpected tillr-loop selection: %+v", loopItem)
	}
	if _, ok := byItemPkg["github.com/mschulkind-oss/tillr-roll"]; ok {
		t.Fatalf("did not expect tillr-roll to be selected when tools/tillr-item/contract/ changes")
	}

	// 3. When contract/ is untouched (e.g. tools/tillr-drain/why.go), no extra consumer
	//    contract tests are selected on account of contracts (D-UC8).
	selNonContract, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/why.go"}, nil, rootGraph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(non-contract): %v", err)
	}
	for _, item := range selNonContract.Selected {
		if item.ImportPath == "github.com/mschulkind-oss/tillr-view" || item.ImportPath == "github.com/mschulkind-oss/tillr-item" {
			if len(item.SelectedTests) == 0 {
				t.Fatalf("unexpected whole-package consumer %s selected when contract/ is untouched: %+v", item.ImportPath, item)
			}
			for _, tn := range item.SelectedTests {
				if strings.Contains(tn, "Contract") {
					t.Fatalf("unexpected contract test %s.%s selected when contract/ is untouched", item.ImportPath, tn)
				}
			}
		}
	}
}

func TestNarrowedModuleLoadingMatchesFullGraph(t *testing.T) {
	root := repoRoot(t)
	fullGraph := getRootGraph(t)
	edges, err := goaffected.LoadEdges(root)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}

	cases := []struct {
		name    string
		changed []string
	}{
		{
			name:    "direct_change_with_non_replaced_build_edge_target",
			changed: []string{"tools/tillr-watch/main.go"},
		},
		{
			name:    "direct_view_change_with_build_edge_target",
			changed: []string{"tools/tillr-view/main.go"},
		},
		{
			name:    "deleted_test_file_triggers_floor_and_replace_dependents",
			changed: []string{"tools/tillr/deletedpkg/missing_test.go"},
		},
		{
			name:    "reads_edge_doc_change",
			changed: []string{"docs/design/drain-quota-burn-and-scope-controls.md"},
		},
		{
			name:    "contract_provider_change",
			changed: []string{"tools/tillr-item/contract/contract.go"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, err := goaffected.SelectAffectedPackagesWithOptions(root, tc.changed, goaffected.SelectOptions{
				Graph: fullGraph,
				Edges: edges,
			})
			if err != nil {
				t.Fatalf("SelectAffectedPackagesWithOptions(fullGraph): %v", err)
			}
			got, err := goaffected.SelectAffectedPackagesWithOptions(root, tc.changed, goaffected.SelectOptions{
				Graph: nil,
				Edges: edges,
			})
			if err != nil {
				t.Fatalf("SelectAffectedPackagesWithOptions(nil graph): %v", err)
			}

			if !reflect.DeepEqual(got.Modules, want.Modules) {
				t.Fatalf("Modules mismatch: got %v, want %v", got.Modules, want.Modules)
			}
			if !reflect.DeepEqual(got.FloorModules, want.FloorModules) {
				t.Fatalf("FloorModules mismatch: got %v, want %v", got.FloorModules, want.FloorModules)
			}
			if !reflect.DeepEqual(got.DeferredPostMerge, want.DeferredPostMerge) {
				t.Fatalf("DeferredPostMerge mismatch: got %v, want %v", got.DeferredPostMerge, want.DeferredPostMerge)
			}
			if !reflect.DeepEqual(got.DeferredOverBudget, want.DeferredOverBudget) {
				t.Fatalf("DeferredOverBudget mismatch: got %v, want %v", got.DeferredOverBudget, want.DeferredOverBudget)
			}
			if len(got.Selected) != len(want.Selected) {
				t.Fatalf("Selected len mismatch: got %d, want %d\ngot=%+v\nwant=%+v", len(got.Selected), len(want.Selected), got.Selected, want.Selected)
			}
			dcache := goaffected.NewVerdictDigestCache()
			dcache.EdgeCache = got.EdgeCache
			wantCache := goaffected.NewVerdictDigestCache()
			for i := range want.Selected {
				g := got.Selected[i]
				w := want.Selected[i]
				if g.ImportPath != w.ImportPath || g.Module != w.Module || g.DirRel != w.DirRel ||
					g.Reason != w.Reason || g.HasEdge != w.HasEdge ||
					!reflect.DeepEqual(g.TestFiles, w.TestFiles) ||
					!reflect.DeepEqual(g.SelectedTests, w.SelectedTests) {
					t.Fatalf("Selected[%d] mismatch:\ngot= %+v\nwant=%+v", i, g, w)
				}
				if (g.EdgeDigest == nil) != (w.EdgeDigest == nil) ||
					(g.EdgeDigest != nil && *g.EdgeDigest != *w.EdgeDigest) {
					var gs, ws string
					if g.EdgeDigest != nil {
						gs = *g.EdgeDigest
					}
					if w.EdgeDigest != nil {
						ws = *w.EdgeDigest
					}
					t.Fatalf("Selected[%d] (%s) EdgeDigest mismatch: got %q, want %q", i, w.ImportPath, gs, ws)
				}
				if w.ResolvedBuilds != nil {
					if g.ResolvedBuilds == nil ||
						!reflect.DeepEqual(g.ResolvedBuilds.PerTarget, w.ResolvedBuilds.PerTarget) ||
						!reflect.DeepEqual(g.ResolvedBuilds.Missing, w.ResolvedBuilds.Missing) {
						t.Fatalf("Selected[%d] (%s) ResolvedBuilds mismatch:\ngot= %+v\nwant=%+v", i, w.ImportPath, g.ResolvedBuilds, w.ResolvedBuilds)
					}
				}
				if g.HasEdge && g.EdgeDigest != nil && got.Graph != nil {
					digGot := goaffected.ComputePackageVerdictDigest(root, g.ImportPath, got.Graph, edges, g.SelectedTests, dcache)
					digWant := goaffected.ComputePackageVerdictDigest(root, w.ImportPath, fullGraph, edges, w.SelectedTests, wantCache)
					if digGot != digWant {
						t.Fatalf("ComputePackageVerdictDigest(%s) mismatch: got %q, want %q", w.ImportPath, digGot, digWant)
					}
				}
			}
		})
	}
}

func TestEdgeDigestCacheMatchesUncached(t *testing.T) {
	root := repoRoot(t)
	fullGraph := getRootGraph(t)
	edges, err := goaffected.LoadEdges(root)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}

	pkgs := make([]string, 0, len(edges))
	for pkg, edge := range edges {
		if len(edge.Builds) == 0 && len(edge.Reads) == 0 {
			continue
		}
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	var sample []string
	var haveBuilds, haveReads, haveReadTests, haveBuildTests bool
	for _, pkg := range pkgs {
		edge := edges[pkg]
		wantThis := len(sample) < 3
		if len(edge.Builds) > 0 && !haveBuilds {
			haveBuilds = true
			wantThis = true
		}
		if len(edge.Reads) > 0 && !haveReads {
			haveReads = true
			wantThis = true
		}
		if len(edge.ReadTests) > 0 && !haveReadTests {
			haveReadTests = true
			wantThis = true
		}
		if len(edge.BuildTests) > 0 && !haveBuildTests {
			haveBuildTests = true
			wantThis = true
		}
		if wantThis {
			sample = append(sample, pkg)
		}
	}

	cache := goaffected.NewEdgeDigestCache()
	for _, pkg := range sample {
		edge := edges[pkg]
		wantRB := goaffected.ResolveEdgeBuilds(root, edge, fullGraph.PkgInfo)
		gotRB1 := goaffected.ResolveEdgeBuildsWithCache(root, edge, fullGraph.PkgInfo, cache)
		gotRB2 := goaffected.ResolveEdgeBuildsWithCache(root, edge, fullGraph.PkgInfo, cache)
		if !reflect.DeepEqual(gotRB1, wantRB) || !reflect.DeepEqual(gotRB2, wantRB) {
			t.Fatalf("ResolveEdgeBuildsWithCache(%s) mismatch:\ngot1=%+v\ngot2=%+v\nwant=%+v", pkg, gotRB1, gotRB2, wantRB)
		}

		var testSlices [][]string
		testSlices = append(testSlices, nil)
		for _, names := range edge.ReadTests {
			if len(names) > 0 {
				testSlices = append(testSlices, names)
				break
			}
		}
		for _, names := range edge.BuildTests {
			if len(names) > 0 {
				testSlices = append(testSlices, names)
				break
			}
		}
		for _, tests := range testSlices {
			wantDig, werr := goaffected.ComputeEdgeDigest(root, edge, fullGraph.PkgInfo, tests, wantRB)
			if werr != nil {
				t.Fatalf("ComputeEdgeDigest(%s): %v", pkg, werr)
			}
			gotDig1, gerr1 := goaffected.ComputeEdgeDigestWithCache(root, edge, fullGraph.PkgInfo, tests, gotRB1, cache)
			gotDig2, gerr2 := goaffected.ComputeEdgeDigestWithCache(root, edge, fullGraph.PkgInfo, tests, gotRB2, cache)
			if gerr1 != nil || gerr2 != nil {
				t.Fatalf("ComputeEdgeDigestWithCache(%s): %v / %v", pkg, gerr1, gerr2)
			}
			if gotDig1 != wantDig || gotDig2 != wantDig {
				t.Fatalf("ComputeEdgeDigestWithCache(%s, %v) mismatch: got1=%q got2=%q want=%q", pkg, tests, gotDig1, gotDig2, wantDig)
			}
		}
	}

	// Verify EdgeDigestCache isolates entries by root directory.
	altRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(altRoot, "README.md"), []byte("alt"), 0o644); err != nil {
		t.Fatal(err)
	}
	readmeEdge := goaffected.EdgeSpec{Reads: []string{"README.md"}}
	digRepo, err := goaffected.ComputeEdgeDigestWithCache(root, readmeEdge, nil, nil, nil, cache)
	if err != nil {
		t.Fatal(err)
	}
	digAlt, err := goaffected.ComputeEdgeDigestWithCache(altRoot, readmeEdge, nil, nil, nil, cache)
	if err != nil {
		t.Fatal(err)
	}
	if digRepo == digAlt {
		t.Fatalf("EdgeDigestCache collided across roots: %q", digRepo)
	}
}

func TestHasAffectedInputsSkipsNonGoDiffs(t *testing.T) {
	synRoot := t.TempDir()
	writeFile := func(rel, body string) {
		t.Helper()
		p := filepath.Join(synRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("tools/tillr-sample/go.mod", "module github.com/mschulkind-oss/tillr-sample\n\ngo 1.24\n")
	writeFile("tools/tillr-sample/main.go", "package main\nfunc main() {}\n")
	writeFile("tools/tillr-sample/README.md", "# Sample\n")
	writeFile("tools/tillr-sample/docs/watched.md", "# Watched\n")
	writeFile("tools/gate/go-test-edges.json", `{
  "github.com/mschulkind-oss/tillr-sample": {
    "reads": [
      "config/watched.json",
      "tools/tillr-sample/docs/watched.md"
    ]
  }
}`)

	for _, tc := range []struct {
		name    string
		changed []string
		want    bool
	}{
		{"empty", nil, false},
		{"root_markdown", []string{"README.md"}, false},
		{"docs_outside_edges", []string{"docs/guide.md"}, false},
		{"module_markdown_not_in_edges", []string{"tools/tillr-sample/README.md"}, false},
		{"gate_decl_not_in_edges", []string{"tools/gate/checks/documents.json"}, false},
		{"declared_edge_input", []string{"config/watched.json"}, true},
		{"module_markdown_in_edges", []string{"tools/tillr-sample/docs/watched.md"}, true},
		{"go_source", []string{"tools/tillr-sample/main.go"}, true},
		{"go_mod", []string{"tools/tillr-sample/go.mod"}, true},
		{"mixed_non_go_and_go", []string{"README.md", "tools/tillr-sample/main.go"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := goaffected.HasAffectedInputs(synRoot, tc.changed)
			if err != nil {
				t.Fatalf("HasAffectedInputs(%v): %v", tc.changed, err)
			}
			if got != tc.want {
				t.Fatalf("HasAffectedInputs(%v) = %v, want %v", tc.changed, got, tc.want)
			}
		})
	}

	// Also verify against the real repository that non-Go paths outside declared edges
	// are not affected, while declared edge inputs and Go files are.
	root := repoRoot(t)
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"observatory/web/src/App.tsx", false},
		{"tools/tillr-drain/README.md", true},
		{"tools/tillr-gate/checks.go", true},
	} {
		got, err := goaffected.HasAffectedInputs(root, []string{tc.path})
		if err != nil {
			t.Fatalf("HasAffectedInputs(%s): %v", tc.path, err)
		}
		if got != tc.want {
			t.Fatalf("repo HasAffectedInputs(%s) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
