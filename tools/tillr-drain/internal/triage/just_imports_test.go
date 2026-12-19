package triage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// justImportTree writes files (repository-relative paths to contents) under a fresh root, with the
// tools/tillr-drain go.mod and internal/triage package directory that justRootFixture makes, and
// answers the root.
func justImportTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	all := map[string]string{"tools/tillr-drain/go.mod": "module github.com/mschulkind-oss/tillr-drain\n"}
	if err := os.MkdirAll(filepath.Join(root, "tools", "tillr-drain", "internal", "triage"), 0o755); err != nil {
		t.Fatal(err)
	}
	for k, v := range files {
		all[k] = v
	}
	for name, body := range all {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// justImportFixture is a repository whose root justfile imports a file with a whole-suite recipe,
// skips a missing optional import, and declares modules: one whose recipe runs the whole suite
// (sub), one whose recipes run nothing whole-suite (quiet), one with an explicit path (other), and
// one missing optional module (absent). Its test recipe is harmless so that a module's test is
// the one that reaches a go test. The cycle directory holds two files that import one another.
var justImportFixture = map[string]string{
	"justfile": `import? "missing.just"
import "lib/checks.just"
mod sub "tools/tillr-drain/sub.just"
mod quiet
mod other "other/tests.just"
mod? absent

test:
    @echo root-test

all: check
    @echo all

tidy:
    @echo tidy

nested: sub::test
`,
	"lib/checks.just": `check:
    go test ./...
`,
	"tools/tillr-drain/sub.just": `import "helper.just"

test:
    go test ./...

fmt:
    @echo fmt

all: test
`,
	"tools/tillr-drain/helper.just": `unused:
    @echo unused
`,
	"quiet/mod.just": `harmless:
    @echo harmless
`,
	"other/tests.just": `run:
    go test ./internal/triage -run '^TestX$'
`,
	"cyc/justfile": `import "a.just"
loop:
    @echo loop
`,
	"cyc/a.just": `import "b.just"
`,
	"cyc/b.just": `import "a.just"
`,
}

// TestJustImportsAndModulesFlagging is the table over the fixture: whether a just call's command
// runs a whole-suite go test, following imports and modules as just does.
func TestJustImportsAndModulesFlagging(t *testing.T) {
	t.Parallel()
	root := justImportTree(t, justImportFixture)
	for _, tc := range []struct {
		name    string
		command string
		want    bool
	}{
		{"imported recipe", "just check", true},
		{"root recipe that calls an imported one", "just all", true},
		{"root recipe with a harmless body", "just tidy", false},
		{"root recipe whose dependency is a module recipe", "just nested", true},
		{"module recipe that runs the whole suite", "just sub::test", true},
		{"module recipe by module and recipe words", "just sub test", true},
		{"module recipe with an explicit path that runs the whole suite", "just sub::fmt", false},
		{"module default is its first recipe", "just sub", true},
		{"module recipe with a harmless body", "just quiet::harmless", false},
		{"module recipe with a harmless body by module and recipe words", "just quiet harmless", false},
		{"module recipe with an explicit path that narrows its run", "just other::run", false},
		{"module recipe that depends on its own recipe", "just sub::all", true},
		{"unknown module", "just nosuch::test", false},
		{"missing optional module", "just absent::test", false},
		{"module recipe that does not exist", "just sub::nope", false},
		{"root test is not the module test", "just test", false},
		{"cyclic imports are unresolved", "just -f cyc/justfile loop", false},
	} {
		if got := NeedsShimCompatibleReproduction(root, tc.command); got != tc.want {
			t.Errorf("%s: NeedsShimCompatibleReproduction(%q) = %v, want %v", tc.name, tc.command, got, tc.want)
		}
	}
}

// TestJustModuleRunDirectory checks the directory a module's recipes run in, and that a recipe the
// module calls by its own name is resolved in the module, not the root.
func TestJustModuleRunDirectory(t *testing.T) {
	t.Parallel()
	root := justImportTree(t, justImportFixture)
	calls := justCalls(parseJustCall(root, root, []string{"sub::test"}))
	if len(calls) != 1 {
		t.Fatalf("sub::test resolves to %d calls, want 1", len(calls))
	}
	if want := filepath.Join(root, "tools", "tillr-drain"); calls[0].dir != want {
		t.Fatalf("sub::test runs in %q, want %q", calls[0].dir, want)
	}
	if calls[0].key != "sub::test" {
		t.Fatalf("sub::test key = %q", calls[0].key)
	}
	calls = justCalls(parseJustCall(root, root, []string{"check"}))
	if len(calls) != 1 || calls[0].dir != root || calls[0].key != "check" {
		t.Fatalf("imported check = %+v, want one call in the root directory", calls)
	}
	calls = justCalls(parseJustCall(root, root, []string{"sub::all"}))
	if len(calls) != 1 || calls[0].rec == nil || len(calls[0].rec.deps) != 1 {
		t.Fatalf("sub::all = %+v, want one call with one dependency", calls)
	}
}

// TestJustImportCycleAndCeiling checks that a cycle of imports and a chain of imports deeper than
// the ceiling leave their calls unresolved, and that a chain within the ceiling resolves.
func TestJustImportCycleAndCeiling(t *testing.T) {
	t.Parallel()
	files := map[string]string{"justfile": "import \"c0.just\"\n"}
	for i := 0; i < justMaxDepth+5; i++ {
		files[fmt.Sprintf("c%d.just", i)] = fmt.Sprintf("import \"c%d.just\"\n", i+1)
	}
	files[fmt.Sprintf("c%d.just", justMaxDepth+5)] = "deep:\n    go test ./...\n"
	root := justImportTree(t, files)
	if NeedsShimCompatibleReproduction(root, "just deep") {
		t.Fatal("a chain of imports past the ceiling resolved")
	}

	short := map[string]string{"justfile": "import \"c0.just\"\n"}
	for i := 0; i < 5; i++ {
		short[fmt.Sprintf("c%d.just", i)] = fmt.Sprintf("import \"c%d.just\"\n", i+1)
	}
	short["c5.just"] = "deep:\n    go test ./...\n"
	root = justImportTree(t, short)
	if !NeedsShimCompatibleReproduction(root, "just deep") {
		t.Fatal("a chain of imports within the ceiling did not resolve")
	}
}

// TestDefectCriterionJustModuleAndImport checks the criterion for the just forms the reader now
// follows: a module recipe, an imported recipe, a module's default recipe given a recipe word, and
// a fast tree check that runs the recipe.
func TestDefectCriterionJustModuleAndImport(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for k, v := range justImportFixture {
		files[k] = v
	}
	files["tools/gate/checks/unit-fast.json"] = `{"id":"unit-fast","scope":"tree","tier":"fast","command":["just","check"]}`
	root := justImportTree(t, files)
	evidence := "--- FAIL: TestFoo (0.00s)\n    foo_test.go:3: boom\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.01s\nFAIL"

	for _, command := range []string{"just sub::test", "just check", "just sub fmt"} {
		got := DefectCriterionTextIn(root, command, evidence, "item-a")
		cmd, ev, ok := ExtractDefectCommandAndEvidence(got)
		if !ok || cmd != command || ev != evidence {
			t.Errorf("%s: ExtractDefectCommandAndEvidence = (%q, %q, %v), want the command and evidence", command, cmd, ev, ok)
		}
		if NeedsShimCompatibleReproduction(root, command) && strings.Contains(got, "`"+command+"` completes") {
			t.Errorf("%s: criterion commands the refused run: %q", command, got)
		}
	}

	got := DefectCriterionTextIn(root, "just sub::test", evidence, "item-a")
	if !strings.Contains(got, "refused by the lane shim") {
		t.Errorf("just sub::test lacks the refused-command wording: %q", got)
	}
	if !strings.Contains(got, "go -C tools/tillr-drain test ./internal/triage -run '^(TestFoo)$'") {
		t.Errorf("just sub::test lacks the module-selected reproduction: %q", got)
	}

	got = DefectCriterionTextIn(root, "just check", "no failing package named here", "item-a")
	if !strings.Contains(got, "`tillr-gate tree-check --only unit-fast`") {
		t.Errorf("just check (imported) lacks the fast tree check: %q", got)
	}

	if got := DefectCriterionTextIn(root, "just sub fmt", evidence, "item-a"); got != DefectCriterionText("just sub fmt", evidence, "item-a") {
		t.Errorf("just sub fmt changed its criterion: %q", got)
	}
}
