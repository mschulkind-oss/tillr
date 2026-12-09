package main

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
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

func TestBuildModulesWithWorkSingleInvocationAcrossModules(t *testing.T) {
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
	testCalls := 0
	for _, args := range rec.args {
		if len(args) > 1 && args[0] == "go" && args[1] == "test" {
			testCalls++
		}
	}
	if testCalls != 1 {
		t.Fatalf("expected 1 go test call via GOWORK, got %d (%v)", testCalls, rec.args)
	}
	got := strings.Join(rec.testArgs(), " ")
	if !strings.Contains(got, "example.invalid/a/pkg") || !strings.Contains(got, "example.invalid/b/...") {
		t.Fatalf("go test args %q missing expected module packages", got)
	}
}

func TestBuildModulesWithWorkFallsBackOnSingleTargetOrNonLocalReplace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, m := range []struct {
		name string
		body string
	}{
		{"tools/a", "module example.invalid/a\n\ngo 1.24\n"},
		{"tools/b", "module example.invalid/b\n\ngo 1.24\n\nreplace example.invalid/x => example.invalid/y v1.0.0\n"},
	} {
		p := filepath.Join(dir, filepath.FromSlash(m.name))
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "go.mod"), []byte(m.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, used := buildModulesWithWork(dir, []string{"tools/a"}, []string{"tools/a"}, nil, nil, dir, nil); used {
		t.Fatalf("expected usedWork=false for single target")
	}
	if _, _, _, used := buildModulesWithWork(dir, []string{"tools/a", "tools/b"}, []string{"tools/a", "tools/b"}, nil, nil, dir, nil); used {
		t.Fatalf("expected usedWork=false when a module has a non-local replace")
	}
}

func TestBuildModulesWithWorkReportsFailure(t *testing.T) {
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
	if code != 1 || !strings.Contains(out, "go-build: FAIL (2 modules, exit 1)") {
		t.Fatalf("exit %d, want 1 with FAIL summary: %s", code, out)
	}
}
