package main

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestGoBuildChangeSkipsRedundantGoListInBuildPackages(t *testing.T) {
	t.Parallel()
	root := goBuildChangeFixture(t)
	writeGoVetFixtureFiles(t, root, map[string]string{
		"tools/tillr-drain/lib/lib.go": "package lib\n\nfunc Value() int { return 2 }\n",
	})
	base, head := commitGoVetFixture(t, root, "change lib")
	rec := &goBuildRecorder{}
	code, out := runGoBuildChangeForTest(t, root, base, head, rec)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	for _, args := range rec.args {
		if len(args) > 1 && args[0] == "go" && args[1] == "list" {
			t.Fatalf("unexpected go list invocation inside buildPackages: %v", args)
		}
	}
}

func TestScanModulePackagesMatchesGoListAcrossModulesAndTests(t *testing.T) {
	t.Parallel()
	root := initGoVetFixtureRepo(t, map[string]string{
		"tools/a/go.mod":          "module example.invalid/a\n\ngo 1.24\n",
		"tools/a/pkg/pkg.go":      "package pkg\n\nfunc Value() int { return 1 }\n",
		"tools/a/pkg/pkg_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) { _ = Value() }\n",
		"tools/b/go.mod":          "module example.invalid/b\n\ngo 1.24\n\nrequire example.invalid/a v0.0.0\nreplace example.invalid/a => ../a\n",
		"tools/b/cmd/app/main.go": "package main\n\nimport \"example.invalid/a/pkg\"\n\nfunc main() { _ = pkg.Value() }\n",
		"tools/b/ext/ext.go":      "package ext\n\nfunc Ok() bool { return true }\n",
		"tools/b/ext/ext_test.go": "package ext_test\n\nimport (\n\t\"testing\"\n\t\"example.invalid/a/pkg\"\n)\n\nfunc TestExt(t *testing.T) { _ = pkg.Value() }\n",
		"tools/b/other/other.go":  "package other\n\nfunc Unused() {}\n",
	})

	env := buildEnvFrom(os.Environ())
	bctx := buildContextFromEnv(env)
	modB := filepath.Join(root, "tools", "b")
	modA := filepath.Join(root, "tools", "a")

	nodesA, ownA, mainsA, okA := scanModulePackages(modA, bctx)
	nodesB, ownB, mainsB, okB := scanModulePackages(modB, bctx)
	if !okA || !okB {
		t.Fatalf("scanModulePackages failed: okA=%v okB=%v", okA, okB)
	}
	sort.Strings(ownA)
	sort.Strings(ownB)

	graphRaw, err := goListOutput(modB, env, "-e", "-deps", "-test", "-json=ImportPath,Name,Dir,Imports,ForTest,Standard,Match", "./...")
	if err != nil {
		t.Fatal(err)
	}
	listGraph, err := decodeGoListStream(graphRaw)
	if err != nil {
		t.Fatal(err)
	}
	var listOwnB []string
	listMainsB := make(map[string]string)
	for _, n := range listGraph {
		if len(n.Match) > 0 && n.ForTest == "" && !strings.Contains(n.ImportPath, " [") && !strings.HasSuffix(n.ImportPath, ".test") {
			listOwnB = append(listOwnB, n.ImportPath)
			if n.Name == "main" {
				listMainsB[n.ImportPath] = n.Dir
			}
		}
	}
	sort.Strings(listOwnB)
	if !reflect.DeepEqual(ownB, listOwnB) {
		t.Fatalf("own mismatch: scan=%v list=%v", ownB, listOwnB)
	}
	if !reflect.DeepEqual(mainsB, listMainsB) {
		t.Fatalf("mains mismatch: scan=%v list=%v", mainsB, listMainsB)
	}
	_ = mainsA

	combined := append(append([]goListPkg(nil), nodesA...), nodesB...)
	changes := []vetChange{{Abs: filepath.Join(modA, "pkg", "pkg.go"), ModDir: modA}}
	gotPkgs, gotWhole := affectedVetPackages(combined, ownB, modB, changes)
	wantPkgs, wantWhole := affectedVetPackages(listGraph, listOwnB, modB, changes)
	if gotWhole != wantWhole || !reflect.DeepEqual(gotPkgs, wantPkgs) {
		t.Fatalf("affected mismatch: scan=(%v,%v) list=(%v,%v)", gotPkgs, gotWhole, wantPkgs, wantWhole)
	}
}

func TestGoBuildChangeModuleMarkdownOnlySkipsWithoutGoCommands(t *testing.T) {
	t.Parallel()
	root := goBuildChangeFixture(t)
	writeGoVetFixtureFiles(t, root, map[string]string{"tools/tillr-drain/README.md": "# docs\n"})
	base, head := commitGoVetFixture(t, root, "module readme")
	rec := &goBuildRecorder{}
	code, out := runGoBuildChangeForTest(t, root, base, head, rec)
	if code != 0 || len(rec.args) != 0 || !strings.Contains(out, "no affected Go modules") {
		t.Fatalf("exit %d, commands %v: %s", code, rec.args, out)
	}
}

func TestGoBuildChangeSourceCycleOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, itemReplace, bridgeReplace string
	}{
		{name: "acyclic"},
		{name: "cycle before downstream", itemReplace: "replace fixture/land => ../land\n"},
		{name: "cycle before downstream cycle", itemReplace: "replace fixture/land => ../land\n", bridgeReplace: "replace fixture/cli => ../cli\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := initGoVetFixtureRepo(t, map[string]string{
				"tools/item/go.mod":   "module fixture/item\n\ngo 1.24\n" + tc.itemReplace,
				"tools/land/go.mod":   "module fixture/land\n\ngo 1.24\nreplace fixture/item => ../item\n",
				"tools/bridge/go.mod": "module fixture/bridge\n\ngo 1.24\nreplace fixture/land => ../land\n" + tc.bridgeReplace,
				"tools/cli/go.mod":    "module fixture/cli\n\ngo 1.24\nreplace fixture/bridge => ../bridge\n",
			})
			want := []string{"item", "land", "bridge", "cli"}
			for _, mod := range want {
				writeGoVetFixtureFiles(t, root, map[string]string{"tools/" + mod + "/p.go": "package " + mod + "\n"})
			}
			base, head := commitGoVetFixture(t, root, "add packages")
			var mu sync.Mutex
			var order []string
			run := func(args []string, dir string, env []string) (int, string, string, error) {
				if args[1] == "test" {
					mu.Lock()
					order = append(order, filepath.Base(dir))
					mu.Unlock()
				}
				return 0, "", "", nil
			}
			var out strings.Builder
			if code := runGoBuildChange(root, base, head, t.TempDir(), run, &out, &out); code != 0 {
				t.Fatalf("exit %d: %s", code, out.String())
			}
			if !reflect.DeepEqual(order, want) {
				t.Fatalf("build order %v, want %v", order, want)
			}
		})
	}
}

func TestGoBuildChangeTopologicalPerModuleWithoutGoWork(t *testing.T) {
	t.Parallel()
	root := initGoVetFixtureRepo(t, map[string]string{
		"tools/a/go.mod":          "module example.invalid/a\n\ngo 1.24\n",
		"tools/a/pkg/pkg.go":      "package pkg\n\nfunc Value() int { return 1 }\n",
		"tools/a/other/other.go":  "package other\n\nfunc Unused() {}\n",
		"tools/b/go.mod":          "module example.invalid/b\n\ngo 1.24\n\nrequire example.invalid/a v0.0.0\nreplace example.invalid/a => ../a\n",
		"tools/b/use/use.go":      "package use\n\nimport \"example.invalid/a/pkg\"\n\nfunc Twice() int { return pkg.Value() * 2 }\n",
		"tools/b/use/use_test.go": "package use\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) { _ = Twice() }\n",
	})
	writeGoVetFixtureFiles(t, root, map[string]string{
		"tools/a/pkg/pkg.go": "package pkg\n\nfunc Value() int { return 2 }\n",
	})
	base, head := commitGoVetFixture(t, root, "change a")
	rec := &goBuildRecorder{}
	code, out := runGoBuildChangeForTest(t, root, base, head, rec)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	var testCalls [][]string
	for _, args := range rec.args {
		if len(args) > 1 && args[0] == "go" && args[1] == "test" {
			testCalls = append(testCalls, args)
		}
	}
	if len(testCalls) != 2 {
		t.Fatalf("expected 2 per-module go test calls, got %d (%v)", len(testCalls), rec.args)
	}
	first := strings.Join(testCalls[0], " ")
	second := strings.Join(testCalls[1], " ")
	if !strings.Contains(first, "example.invalid/a/pkg") {
		t.Fatalf("expected dependency tools/a first, got %q", first)
	}
	if !strings.Contains(second, "./...") {
		t.Fatalf("expected dependent tools/b second with ./..., got %q", second)
	}
}

func TestGoBuildChangeMultiModuleReportsFailure(t *testing.T) {
	t.Parallel()
	root := initGoVetFixtureRepo(t, map[string]string{
		"tools/a/go.mod":          "module example.invalid/a\n\ngo 1.24\n",
		"tools/a/pkg/pkg.go":      "package pkg\n\nfunc Value() int { return 1 }\n",
		"tools/b/go.mod":          "module example.invalid/b\n\ngo 1.24\n\nrequire example.invalid/a v0.0.0\nreplace example.invalid/a => ../a\n",
		"tools/b/use/use.go":      "package use\n\nimport \"example.invalid/a/pkg\"\n\nfunc Twice() int { return pkg.Value() * 2 }\n",
		"tools/b/use/use_test.go": "package use\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) { var _ int = Twice() }\n",
	})
	writeGoVetFixtureFiles(t, root, map[string]string{
		"tools/a/pkg/pkg.go": "package pkg\n\nfunc Value() string { return \"x\" }\n",
	})
	base, head := commitGoVetFixture(t, root, "break b")
	code, out := runGoBuildChangeForTest(t, root, base, head, &goBuildRecorder{})
	if code != 1 || !strings.Contains(out, "go-build: FAIL tools/b (exit 1)") {
		t.Fatalf("exit %d, want 1 with FAIL summary: %s", code, out)
	}
}
