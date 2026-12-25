package gatehints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr/disabledtests"
)

func TestPlanOrdinaryCandidateGateHints(t *testing.T) {
	change := func(id string, reads ...string) CheckDecl {
		return CheckDecl{ID: id, Scope: "change", Tier: "heavy", Reads: reads}
	}
	tree := func(id string, reads ...string) CheckDecl {
		return CheckDecl{ID: id, Scope: "tree", Tier: "heavy", Reads: reads}
	}
	decls := []CheckDecl{
		tree("suite-a", "pkg/"), change("suite-b", "pkg/", "tests/"),
		change("suite-c", "pkg/x/"), change("suite-d", "docs/"), tree("suite-e", "pkg/"),
	}
	units := map[string][]string{
		"suite-a": {"pkg/x:TestBroken"}, "suite-b": {"tests/x.py::test_broken"},
		"suite-d": {"unmatched"}, "undeclared": {"dropped"},
	}
	narrow := RedTrunkHintSource{SourceCheckID: "suite-a", ScopePaths: []string{"pkg/"}, PriorityUnitsByCheck: units}
	for _, tc := range []struct {
		name    string
		changed []string
		sources []RedTrunkHintSource
		decls   []CheckDecl
		fork    bool
		want    map[string]CheckHint
	}{
		{"each recipient gets only its own format", []string{"pkg/x/a.go"}, []RedTrunkHintSource{narrow}, decls, false, map[string]CheckHint{
			"suite-a": {FailFast: true, PriorityUnits: []string{"pkg/x:TestBroken"}},
			"suite-b": {FailFast: true, PriorityUnits: []string{"tests/x.py::test_broken"}},
			"suite-c": {FailFast: true},
		}},
		{"units union, trim, dedupe and sort", []string{"pkg/y/a.go"}, []RedTrunkHintSource{narrow,
			{SourceCheckID: "suite-a", ScopePaths: []string{"pkg/y/"}, PriorityUnitsByCheck: map[string][]string{"suite-a": {" z ", "", "pkg/x:TestBroken"}}},
		}, decls[:1], false, map[string]CheckHint{"suite-a": {FailFast: true, PriorityUnits: []string{"pkg/x:TestBroken", "z"}}}},
		{"whole-tree source reaches only itself", []string{"pkg/x/a.go"},
			[]RedTrunkHintSource{{SourceCheckID: "suite-e", ScopePaths: []string{"."}, PriorityUnitsByCheck: units}}, decls, false,
			map[string]CheckHint{"suite-e": {FailFast: true}}},
		{"undeclared source with no recipient is dropped", []string{"pkg/x/a.go"},
			[]RedTrunkHintSource{{SourceCheckID: "undeclared", ScopePaths: []string{"pkg/"}, PriorityUnitsByCheck: units}}, decls[4:], false, nil},
		{"disjoint change", []string{"docs/a.md"}, []RedTrunkHintSource{narrow}, decls, false, nil},
		{"empty diff", nil, []RedTrunkHintSource{narrow, {SourceCheckID: "suite-e"}}, decls, false, nil},
		{"green trunk", []string{"pkg/x/a.go"}, nil, decls, false, nil},
		{"no declarations", []string{"pkg/x/a.go"}, []RedTrunkHintSource{narrow}, nil, false, nil},
		{"fork delivery", []string{"pkg/x/a.go"}, []RedTrunkHintSource{narrow}, decls, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PlanOrdinaryCandidateGateHints(tc.changed, tc.sources, tc.decls, tc.fork)
			if got.Active != (len(tc.want) > 0) || len(got.CheckHints) != len(tc.want) {
				t.Fatalf("plan = %+v, want %+v", got, tc.want)
			}
			for id, want := range tc.want {
				hint := got.CheckHints[id]
				if hint.FailFast != want.FailFast || strings.Join(hint.PriorityUnits, "|") != strings.Join(want.PriorityUnits, "|") {
					t.Errorf("%s = %+v, want %+v", id, hint, want)
				}
			}
		})
	}
}

func TestGoSelectorSource(t *testing.T) {
	const importPath = "github.com/mschulkind-oss/tillr/internal/cli"
	for _, tc := range []struct{ selector, suite, affected string }{
		{"go-test:tools/tillr:./internal/cli:TestBroken", "internal/cli:TestBroken", "tools/tillr/internal/cli:TestBroken"},
		{"go-test:tools/tillr:.:TestBroken", ".:TestBroken", "tools/tillr:TestBroken"},
		{"go-test:tools/tillr:" + importPath + ":TestBroken/sub", importPath + ":TestBroken/sub", importPath + ":TestBroken/sub"},
	} {
		got, ok := GoSelectorSource(tc.selector)
		want := RedTrunkHintSource{
			SourceCheckID: "go-test-tillr",
			ScopePaths:    []string{"tools/tillr/"},
			PriorityUnitsByCheck: map[string][]string{
				"go-test-tillr": {tc.suite}, "go-affected": {tc.affected},
			},
		}
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("GoSelectorSource(%q) = %+v, %v; want %+v", tc.selector, got, ok, want)
		}
	}
	for _, id := range []string{"tillr-docs", "go-test-tillr", "go-test:tools/tillr"} {
		if got, ok := GoSelectorSource(id); ok {
			t.Errorf("GoSelectorSource(%q) = %+v, want not recognized", id, got)
		}
	}
}

// The go-affected runner must recognize the IDs the adapter emits for it.
func TestGoAffectedRunsAdapterUnitFirst(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	const importPath = "github.com/mschulkind-oss/tillr/internal/cli"
	for _, pkg := range []string{"./internal/cli", importPath} {
		t.Run(pkg, func(t *testing.T) {
			source, ok := GoSelectorSource("go-test:tools/tillr:" + pkg + ":TestBroken")
			if !ok {
				t.Fatal("selector not recognized")
			}
			raw, err := json.Marshal(source.PriorityUnitsByCheck["go-affected"])
			if err != nil {
				t.Fatal(err)
			}
			unitsPath := filepath.Join(t.TempDir(), "units.json")
			if err := os.WriteFile(unitsPath, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("YOLO_DURABLE_DIR", t.TempDir())
			t.Setenv(goaffected.FailFastEnv, "1")
			t.Setenv(goaffected.PriorityUnitsEnv, unitsPath)
			repo := t.TempDir()
			module := filepath.Join(repo, "tools", "tillr")
			sel := &goaffected.Selection{}
			for _, dir := range []string{"aaa", "bbb", "internal/cli"} {
				if err := os.MkdirAll(filepath.Join(module, dir), 0o755); err != nil {
					t.Fatal(err)
				}
				sel.Selected = append(sel.Selected, goaffected.SelectedPackage{
					Module: "tools/tillr", ImportPath: "github.com/mschulkind-oss/tillr/" + dir, DirRel: "tools/tillr/" + dir,
				})
			}
			if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module github.com/mschulkind-oss/tillr\n\ngo 1.23\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var started []string
			rc, _, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
				DisableProgress: true,
				RunCommand: func(cmd []string, _ string, _ []string, _ func(string)) (int, string, error) {
					mu.Lock()
					defer mu.Unlock()
					started = append(started, cmd[len(cmd)-1])
					return 1, "{\"Action\":\"fail\",\"Package\":\"" + importPath + "\"}\n", nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if rc == 0 || len(started) != 1 || started[0] != importPath {
				t.Fatalf("rc=%d started=%v, want only %s", rc, started, importPath)
			}
		})
	}
}

func TestGoSelectorDisabled(t *testing.T) {
	const module = "github.com/mschulkind-oss/tillr"
	list := disabledtests.List{Version: disabledtests.Version, Disabled: []disabledtests.Entry{
		{Selector: "go-test:tools/tillr:" + module + "/internal/cli:TestBroken", Source: disabledtests.SourceHand},
		{Selector: "go-test:tools/tillr:" + module + "/internal/cli:TestOther/one", Source: disabledtests.SourceHand},
	}}
	for selector, want := range map[string]bool{
		"go-test:tools/tillr:" + module + "/internal/cli:TestBroken":     true,
		"go-test:tools/tillr:./internal/cli:TestBroken":                  true,
		"go-test:tools/tillr:" + module + "/internal/cli:TestBroken/sub": true,
		"go-test:tools/tillr:" + module + "/internal/cli:TestOther":      false,
		"go-test:tools/tillr:" + module + "/internal/cli:TestOther/one":  true,
		"go-test:tools/tillr:.:TestBroken":                               false,
	} {
		if got := GoSelectorDisabled(selector, module, list); got != want {
			t.Errorf("GoSelectorDisabled(%q) = %v, want %v", selector, got, want)
		}
	}
}
