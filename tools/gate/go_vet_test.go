package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initGoVetFixtureRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.invalid")

	writeGoVetFixtureFiles(t, dir, files)
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	return dir
}

func writeGoVetFixtureFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func commitGoVetFixture(t *testing.T, dir, msg string) (string, string) {
	t.Helper()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	base := runGit("rev-parse", "HEAD")
	runGit("add", ".")
	runGit("commit", "-q", "-m", msg)
	head := runGit("rev-parse", "HEAD")
	return base, head
}

func TestGoVetCheckDeclaration(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("checks", "go-vet.json"))
	if err != nil {
		t.Fatalf("read go-vet.json: %v", err)
	}
	var decl struct {
		ID        string   `json:"id"`
		Scope     string   `json:"scope"`
		Tier      string   `json:"tier"`
		TimeoutMS int      `json:"timeout_ms"`
		Reads     []string `json:"reads"`
		Remember  *bool    `json:"remember"`
	}
	if err := json.Unmarshal(raw, &decl); err != nil {
		t.Fatalf("parse go-vet.json: %v", err)
	}
	if decl.ID != "go-vet" {
		t.Fatalf("id = %q, want go-vet", decl.ID)
	}
	if decl.Scope != "change" {
		t.Fatalf("scope = %q, want change", decl.Scope)
	}
	if decl.Tier != "heavy" {
		t.Fatalf("tier = %q, want heavy", decl.Tier)
	}
	if decl.TimeoutMS <= 0 {
		t.Fatalf("timeout_ms = %d, want > 0", decl.TimeoutMS)
	}
	if decl.Remember == nil || *decl.Remember {
		t.Fatalf("remember = %v, want false", decl.Remember)
	}
	hasToolsRead := false
	for _, r := range decl.Reads {
		if r == "tools/" {
			hasToolsRead = true
		}
	}
	if !hasToolsRead {
		t.Fatalf("reads = %v, want tools/", decl.Reads)
	}

	total, refusals, err := totalBudget("checks")
	if err != nil {
		t.Fatalf("totalBudget: %v", err)
	}
	if len(refusals) > 0 {
		t.Fatalf("gate-budget refusals: %v", refusals)
	}
	if total > LimitMS {
		t.Fatalf("fast budget %d > %d", total, LimitMS)
	}
}

func TestGoVetSelectionAndDependents(t *testing.T) {
	t.Parallel()
	dir := initGoVetFixtureRepo(t, map[string]string{
		"tools/a/go.mod": "module example.invalid/a\n\ngo 1.21\n",
		"tools/a/a.go":   "package a\n\nfunc Value() int { return 1 }\n",
		"tools/b/go.mod": "module example.invalid/b\n\ngo 1.21\n\nrequire example.invalid/a v0.0.0\n\nreplace example.invalid/a => ../a\n",
		"tools/b/b.go":   "package b\n\nimport \"example.invalid/a\"\n\nfunc Double() int { return a.Value() * 2 }\n",
		"tools/c/go.mod": "module example.invalid/c\n\ngo 1.21\n",
		"tools/c/c.go":   "package c\n\nfunc Other() int { return 3 }\n",
	})

	writeGoVetFixtureFiles(t, dir, map[string]string{
		"tools/a/a.go": "package a\n\nfunc Value() int { return 2 }\n",
	})
	base, head := commitGoVetFixture(t, dir, "update a")

	var stdout, stderr bytes.Buffer
	code := runGoVet(dir, base, head, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runGoVet failed (%d):\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "vetting tools/a") {
		t.Fatalf("expected tools/a to be vetted, got:\n%s", out)
	}
	if !strings.Contains(out, "vetting tools/b") {
		t.Fatalf("expected dependent tools/b to be vetted, got:\n%s", out)
	}
	if strings.Contains(out, "vetting tools/c") {
		t.Fatalf("did not expect unrelated tools/c to be vetted, got:\n%s", out)
	}

	writeGoVetFixtureFiles(t, dir, map[string]string{
		"docs/readme.md": "# docs\n",
	})
	base, head = commitGoVetFixture(t, dir, "docs only")
	stdout.Reset()
	stderr.Reset()
	code = runGoVet(dir, base, head, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("docs-only runGoVet failed (%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "no affected Go modules") {
		t.Fatalf("expected no affected Go modules, got:\n%s", stdout.String())
	}
}

func TestGoVetRefusesVetFailure(t *testing.T) {
	t.Parallel()
	dir := initGoVetFixtureRepo(t, map[string]string{
		"tools/a/go.mod":  "module example.invalid/a\n\ngo 1.21\n",
		"tools/a/main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Printf(\"%s\", \"ok\") }\n",
	})

	writeGoVetFixtureFiles(t, dir, map[string]string{
		"tools/a/main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Printf(\"%d\", \"not-an-int\") }\n",
	})
	base, head := commitGoVetFixture(t, dir, "introduce vet failure")

	var stdout, stderr bytes.Buffer
	code := runGoVet(dir, base, head, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("runGoVet = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	combined := stdout.String() + stderr.String()
	if !strings.Contains(combined, "tools/a") || !strings.Contains(combined, "Printf") {
		t.Fatalf("expected vet diagnostic for tools/a Printf, got:\n%s", combined)
	}
}

func TestGoVetRefusesDependentVetFailure(t *testing.T) {
	t.Parallel()
	dir := initGoVetFixtureRepo(t, map[string]string{
		"tools/a/go.mod": "module example.invalid/a\n\ngo 1.21\n",
		"tools/a/a.go":   "package a\n\ntype Pair struct { X, Y int }\n",
		"tools/b/go.mod": "module example.invalid/b\n\ngo 1.21\n\nrequire example.invalid/a v0.0.0\n\nreplace example.invalid/a => ../a\n",
		"tools/b/b.go":   "package b\n\nimport \"example.invalid/a\"\n\nfunc Make() a.Pair { return a.Pair{1, 2} }\n",
	})

	writeGoVetFixtureFiles(t, dir, map[string]string{
		"tools/a/a.go": "package a\n\n// updated\ntype Pair struct { X, Y int }\n",
	})
	base, head := commitGoVetFixture(t, dir, "touch a")

	var stdout, stderr bytes.Buffer
	code := runGoVet(dir, base, head, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("runGoVet = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	combined := stdout.String() + stderr.String()
	if !strings.Contains(combined, "tools/b") {
		t.Fatalf("expected failure in dependent tools/b, got:\n%s", combined)
	}
}

func TestGoVetTestOnlyAndMarkdownScope(t *testing.T) {
	t.Parallel()
	dir := initGoVetFixtureRepo(t, map[string]string{
		"tools/a/go.mod": "module example.invalid/a\n\ngo 1.21\n",
		"tools/a/a.go":   "package a\n\nfunc Value() int { return 1 }\n",
		"tools/b/go.mod": "module example.invalid/b\n\ngo 1.21\n\nrequire example.invalid/a v0.0.0\n\nreplace example.invalid/a => ../a\n",
		"tools/b/b.go":   "package b\n\nimport \"example.invalid/a\"\n\nfunc Double() int { return a.Value() * 2 }\n",
	})

	// Test-only edit in tools/a must vet tools/a only, not dependent tools/b.
	writeGoVetFixtureFiles(t, dir, map[string]string{
		"tools/a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) { _ = Value() }\n",
	})
	base, head := commitGoVetFixture(t, dir, "test only in a")
	var stdout, stderr bytes.Buffer
	code := runGoVet(dir, base, head, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("test-only runGoVet failed (%d):\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "vetting tools/a") {
		t.Fatalf("expected tools/a to be vetted, got:\n%s", out)
	}
	if strings.Contains(out, "vetting tools/b") {
		t.Fatalf("did not expect dependent tools/b to be vetted for *_test.go change, got:\n%s", out)
	}

	// Markdown edit inside tools/a must not trigger go vet.
	writeGoVetFixtureFiles(t, dir, map[string]string{
		"tools/a/README.md": "# package a\n",
	})
	base, head = commitGoVetFixture(t, dir, "markdown in a")
	stdout.Reset()
	stderr.Reset()
	code = runGoVet(dir, base, head, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("markdown runGoVet failed (%d): %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "no affected Go modules") {
		t.Fatalf("expected no affected Go modules for markdown edit, got:\n%s", stdout.String())
	}
}

func TestVetModulesParallelRunsFirstModuleAlone(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	log := filepath.Join(root, "events.log")
	mods := []string{"tools/a", "tools/b", "tools/c"}
	for _, m := range mods {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(m)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\n[ \"$1\" = vet ] && [ \"$2\" = -p=1 ] || exit 17\nn=$(basename \"$PWD\")\necho \"start $n\" >> \"$VET_LOG\"\nsleep 0.2\necho \"end $n\" >> \"$VET_LOG\"\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("VET_LOG", log)

	results := vetModulesParallel(root, mods, map[string]map[string]bool{}, os.Environ(), 3)
	if len(results) != len(mods) {
		t.Fatalf("results = %d, want %d", len(results), len(mods))
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 2 || lines[0] != "start a" || lines[1] != "end a" {
		t.Fatalf("first module did not run alone; events:\n%s", raw)
	}
}

func vetGraphFixture() ([]goListPkg, []string) {
	const mod = "/r/tools/m"
	graph := []goListPkg{
		{ImportPath: "fmt", Standard: true},
		{ImportPath: "ex/m/leaf", Dir: mod + "/leaf", Imports: []string{"fmt"}},
		{ImportPath: "ex/m/mid", Dir: mod + "/mid", Imports: []string{"ex/m/leaf"}},
		{ImportPath: "ex/m/top", Dir: mod + "/top", Imports: []string{"ex/m/mid"}},
		{ImportPath: "ex/m/side", Dir: mod + "/side", Imports: []string{"fmt"}},
		{ImportPath: "ex/m/tt", Dir: mod + "/tt"},
		{ImportPath: "ex/m/tt [ex/m/tt.test]", Dir: mod + "/tt", ForTest: "ex/m/tt", Imports: []string{"ex/m/side"}},
		{ImportPath: "ex/m/tt.test", Dir: mod + "/tt", Imports: []string{"ex/m/tt [ex/m/tt.test]"}},
	}
	own := []string{"ex/m/leaf", "ex/m/mid", "ex/m/side", "ex/m/top", "ex/m/tt"}
	return graph, own
}

func TestAffectedVetPackagesScopesToReverseImporters(t *testing.T) {
	t.Parallel()
	graph, own := vetGraphFixture()
	const mod = "/r/tools/m"
	cases := []struct {
		name  string
		file  string
		want  []string
		whole bool
	}{
		{"leaf edit reaches importers, not siblings", mod + "/leaf/leaf.go", []string{"ex/m/leaf", "ex/m/mid", "ex/m/top"}, false},
		{"top edit reaches only top", mod + "/top/top.go", []string{"ex/m/top"}, false},
		{"test-only edit reaches only its package", mod + "/leaf/leaf_test.go", []string{"ex/m/leaf"}, false},
		{"side edit reaches the package whose test imports it", mod + "/side/s.go", []string{"ex/m/side", "ex/m/tt"}, false},
		{"embedded data file maps to enclosing package", mod + "/mid/testdata/x.json", []string{"ex/m/leaf", "ex/m/mid", "ex/m/top"}[1:], false},
		{"unplaced go file needs the whole module", mod + "/newpkg/n.go", nil, true},
		{"unplaced data file needs the whole module", mod + "/scripts/run.sh", nil, true},
	}
	for _, tc := range cases {
		got, whole := affectedVetPackages(graph, own, mod, []vetChange{{Abs: tc.file, ModDir: mod}})
		if whole != tc.whole || strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: got %v whole=%v, want %v whole=%v", tc.name, got, whole, tc.want, tc.whole)
		}
	}
}

func TestAffectedVetPackagesIgnoresForeignModuleChangeOutsideGraph(t *testing.T) {
	t.Parallel()
	graph, own := vetGraphFixture()
	got, whole := affectedVetPackages(graph, own, "/r/tools/m", []vetChange{{Abs: "/r/tools/other/x/x.go", ModDir: "/r/tools/other"}})
	if whole || len(got) != 0 {
		t.Fatalf("got %v whole=%v, want nothing", got, whole)
	}
}

func TestGoVetVetsOnlyAffectedPackagesInMultiPackageModule(t *testing.T) {
	t.Parallel()
	dir := initGoVetFixtureRepo(t, map[string]string{
		"tools/a/go.mod":       "module example.invalid/a\n\ngo 1.21\n",
		"tools/a/leaf/leaf.go": "package leaf\n\nfunc V() int { return 1 }\n",
		"tools/a/mid/mid.go":   "package mid\n\nimport \"example.invalid/a/leaf\"\n\nfunc W() int { return leaf.V() }\n",
		// A sibling with a vet failure: it must stay unvetted when it is unaffected.
		"tools/a/bad/bad.go": "package bad\n\nimport \"fmt\"\n\nfunc F() { fmt.Printf(\"%d\", \"x\") }\n",
	})
	writeGoVetFixtureFiles(t, dir, map[string]string{
		"tools/a/leaf/leaf.go": "package leaf\n\nfunc V() int { return 2 }\n",
	})
	base, head := commitGoVetFixture(t, dir, "edit leaf")
	var stdout, stderr bytes.Buffer
	if code := runGoVet(dir, base, head, &stdout, &stderr); code != 0 {
		t.Fatalf("runGoVet = %d (unaffected bad package vetted?)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "vetting tools/a (2 packages)") {
		t.Fatalf("expected 2 packages vetted, got:\n%s", stdout.String())
	}

	// Editing the sibling itself does vet it and fails.
	writeGoVetFixtureFiles(t, dir, map[string]string{
		"tools/a/bad/bad.go": "package bad\n\nimport \"fmt\"\n\n// touched\nfunc F() { fmt.Printf(\"%d\", \"x\") }\n",
	})
	base, head = commitGoVetFixture(t, dir, "edit bad")
	stdout.Reset()
	stderr.Reset()
	if code := runGoVet(dir, base, head, &stdout, &stderr); code != 1 {
		t.Fatalf("runGoVet = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
}

func TestParseGoModForWorkAndVersionCompare(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	modA := filepath.Join(dir, "a")
	modB := filepath.Join(dir, "b")
	if err := os.MkdirAll(modA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(modB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modA, "go.mod"), []byte("module example.invalid/a\n\ngo 1.26.0\n\nreplace example.invalid/x => ../x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modB, "go.mod"), []byte("module example.invalid/b\n\ngo 1.24\n\nreplace (\n\texample.invalid/y => example.invalid/z v1.0.0\n)\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mp, ver, nonLocal, ok := parseGoModForWork(modA)
	if !ok || mp != "example.invalid/a" || ver != "1.26.0" || nonLocal {
		t.Fatalf("modA = (%q, %q, %v, %v), want (example.invalid/a, 1.26.0, false, true)", mp, ver, nonLocal, ok)
	}
	mp, ver, nonLocal, ok = parseGoModForWork(modB)
	if !ok || mp != "example.invalid/b" || ver != "1.24" || !nonLocal {
		t.Fatalf("modB = (%q, %q, %v, %v), want (example.invalid/b, 1.24, true, true)", mp, ver, nonLocal, ok)
	}
	if compareGoVersions("1.26.0", "1.24") <= 0 || compareGoVersions("1.21", "1.21.0") != 0 {
		t.Fatalf("unexpected compareGoVersions result")
	}
}

func TestVetModulesWithWorkFallsBackOnSingleTargetOrNonLocalReplace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, m := range []struct {
		name string
		body string
	}{
		{"tools/a", "module example.invalid/a\n\ngo 1.21\n"},
		{"tools/b", "module example.invalid/b\n\ngo 1.21\n\nreplace example.invalid/x => example.invalid/y v1.0.0\n"},
	} {
		p := filepath.Join(dir, filepath.FromSlash(m.name))
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "go.mod"), []byte(m.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, used := vetModulesWithWork(dir, []string{"tools/a"}, []string{"tools/a"}, nil, os.Environ()); used {
		t.Fatalf("expected usedWork=false for single target")
	}
	if _, _, _, used := vetModulesWithWork(dir, []string{"tools/a", "tools/b"}, []string{"tools/a", "tools/b"}, nil, os.Environ()); used {
		t.Fatalf("expected usedWork=false when a module has a non-local replace")
	}
}
