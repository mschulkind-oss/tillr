package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// makeFixture writes a repository under a fresh root: the tools/tillr-drain module (the package
// ./internal/triage exists there) and each file in files, keyed by its root-relative path.
func makeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tools/tillr-drain/go.mod", "module github.com/mschulkind-oss/tillr-drain\n\ngo 1.21\n")
	write("tools/tillr-drain/internal/triage/triage.go", "package triage\n")
	for rel, body := range files {
		write(rel, body)
	}
	return root
}

// makeWhole is a make command the classifier must flag, with the makefiles it reads.
type makeCase struct {
	name    string
	command string
	files   map[string]string
	want    bool
}

func makeCases() []makeCase {
	rootMk := func(body string) map[string]string { return map[string]string{"Makefile": body} }
	return []makeCase{
		{name: "default makefile target runs whole suite", command: "make test", want: true,
			files: rootMk("test:\n\tcd tools/tillr-drain && go test ./...\n")},
		{name: "gmake runs whole suite", command: "gmake test", want: true,
			files: rootMk("test:\n\tcd tools/tillr-drain && go test ./...\n")},
		{name: "bsdmake by absolute path", command: "/usr/bin/bsdmake test", want: true,
			files: rootMk("test:\n\tcd tools/tillr-drain && go test ./...\n")},
		{name: "-C selects the module directory", command: "make -C tools/tillr-drain test", want: true,
			files: map[string]string{"tools/tillr-drain/Makefile": "test:\n\tgo test ./...\n"}},
		{name: "--directory= selects the module directory", command: "make --directory=tools/tillr-drain test", want: true,
			files: map[string]string{"tools/tillr-drain/Makefile": "test:\n\tgo test ./...\n"}},
		{name: "-f names a non-default makefile", command: "make -f ci.mk check", want: true,
			files: map[string]string{"ci.mk": "check:\n\tcd tools/tillr-drain && go test ./...\n"}},
		{name: "--file= names a non-default makefile", command: "make --file=ci.mk check", want: true,
			files: map[string]string{"ci.mk": "check:\n\tcd tools/tillr-drain && go test ./...\n"}},
		{name: "value option -j skips its number", command: "make -j 4 test", want: true,
			files: rootMk("test:\n\tcd tools/tillr-drain && go test ./...\n")},
		{name: "no target runs the default goal", command: "make", want: true,
			files: rootMk("all: test\n\ntest:\n\tcd tools/tillr-drain && go test ./...\n")},
		{name: ".DEFAULT_GOAL names the default target", command: "make", want: true,
			files: rootMk(".DEFAULT_GOAL := check\n\nfmt:\n\tgofmt -l .\n\ncheck:\n\tcd tools/tillr-drain && go test ./...\n")},
		{name: "prerequisite reaches the whole suite", command: "make check", want: true,
			files: rootMk("check: test\n\ntest:\n\tcd tools/tillr-drain && go test ./...\n")},
		{name: "variable expands to whole-suite go test", command: "make test", want: true,
			files: rootMk("GO := go\nPKGS ?= ./...\n\ntest:\n\tcd tools/tillr-drain && ${GO} test $(PKGS)\n")},
		{name: "recursive $(MAKE) reaches the whole suite", command: "make all", want: true,
			files: map[string]string{"Makefile": "all:\n\t$(MAKE) -C tools/tillr-drain test\n", "tools/tillr-drain/Makefile": "test:\n\tgo test ./...\n"}},
		{name: "recipe prefixes @ - + are stripped", command: "make test", want: true,
			files: rootMk("test:\n\t@-+go test ./...\n")},
		{name: "continued recipe line", command: "make test", want: true,
			files: rootMk("test: ; cd tools/tillr-drain \\\n\t&& go test ./...\n")},
		{name: "included makefile holds the recipe", command: "make test", want: true,
			files: map[string]string{"Makefile": "include common.mk\n", "common.mk": "test:\n\tcd tools/tillr-drain && go test ./...\n"}},
		{name: "include cycle ends and still classifies", command: "make test", want: true,
			files: map[string]string{"Makefile": "include a.mk\n", "a.mk": "include a.mk\ntest:\n\tgo test ./...\n"}},
		{name: "recursive make cycle ends", command: "make a", want: false,
			files: rootMk("a: b\n\tmake b\n\nb: a\n\tmake a\n")},
		{name: "target-specific variable is not a rule", command: "make test", want: false,
			files: rootMk("test: X := go test ./...\n\ntest:\n\t@echo ok\n")},
		{name: "fmt target does not reach go test", command: "make fmt", want: false,
			files: rootMk("fmt:\n\tgofmt -l .\n\ntest:\n\tcd tools/tillr-drain && go test ./...\n")},
		{name: "targeted go test is not whole-suite", command: "make test", want: false,
			files: rootMk("test:\n\tcd tools/tillr-drain && go test -run '^TestA$' ./internal/triage\n")},
		{name: "override replaces the package list", command: "make PKGS=./internal/triage test", want: false,
			files: rootMk("PKGS ?= ./...\n\ntest:\n\tgo test $(PKGS)\n")},
		{name: "dry run runs nothing", command: "make -n test", want: false,
			files: rootMk("test:\n\tgo test ./...\n")},
		{name: "missing target", command: "make nosuch", want: false,
			files: rootMk("test:\n\tgo test ./...\n")},
		{name: "no makefile", command: "make test", want: false, files: nil},
		{name: "missing -f file", command: "make -f missing.mk test", want: false,
			files: rootMk("test:\n\tgo test ./...\n")},
		{name: "-C outside the root", command: "make -C ../outside test", want: false,
			files: rootMk("test:\n\tgo test ./...\n")},
		{name: "include outside the root", command: "make test", want: false,
			files: map[string]string{"Makefile": "include ../x.mk\ntest:\n\tgo test ./...\n"}},
		{name: "echo of a whole-suite command", command: "make echo", want: false,
			files: rootMk("echo:\n\t@echo go test ./...\n")},
	}
}

func TestMakeTargetsWholeSuiteClassification(t *testing.T) {
	t.Parallel()
	for _, c := range makeCases() {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := makeFixture(t, c.files)
			if got := NeedsShimCompatibleReproduction(root, c.command); got != c.want {
				t.Fatalf("NeedsShimCompatibleReproduction(%q) = %v, want %v", c.command, got, c.want)
			}
		})
	}
}

func TestMakeTargetsDefectCriterionNamesTargetedReproduction(t *testing.T) {
	t.Parallel()
	root := makeFixture(t, map[string]string{"Makefile": "test:\n\tcd tools/tillr-drain && go test ./...\n"})
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	text := DefectCriterionTextIn(root, "make test", evidence, "item-a")
	want := "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`"
	if !strings.Contains(text, want) {
		t.Fatalf("criterion lacks the targeted reproduction %s: %q", want, text)
	}
	if strings.Contains(text, "`make test` completes") {
		t.Fatalf("criterion commands the whole-suite make target: %q", text)
	}
}

func TestMakeTargetsDefectCriterionCommandStillExtracts(t *testing.T) {
	t.Parallel()
	root := makeFixture(t, map[string]string{"Makefile": "test:\n\tgo test ./...\n"})
	evidence := "context deadline exceeded after 600s"
	text := DefectCriterionTextIn(root, "make test", evidence, "item-a")
	command, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || command != "make test" || gotEvidence != evidence {
		t.Fatalf("extract = (%q, %q, %v), want the command and evidence back", command, gotEvidence, ok)
	}
}

func TestMakeTargetsGateCheckMatchesWholeSuiteTarget(t *testing.T) {
	t.Parallel()
	root := makeFixture(t, map[string]string{"Makefile": "test:\n\tcd tools/tillr-drain && go test ./...\n\nfmt:\n\tgofmt -l .\n"})
	writeGateDecls(t, root, []string{"make-fast"}, map[string]string{
		"make-fast": makeCheckBody("make-fast", "tree", "fast", "test"),
	})
	gotMake := GateCheckReproduction(root, "make test")
	if gotMake != "`tillr-gate tree-check --only make-fast`" {
		t.Fatalf("make test gate check = %q", gotMake)
	}
	if got := GateCheckReproduction(root, "make fmt"); got != "" {
		t.Fatalf("make fmt derived a gate check: %q", got)
	}
}

func TestMakeTargetsGateCheckRunsMakeCommand(t *testing.T) {
	t.Parallel()
	root := makeFixture(t, map[string]string{"Makefile": "test:\n\tgo test ./...\n"})
	writeGateDecls(t, root, []string{"via-make", "via-sh"}, map[string]string{
		"via-make": `{"id": "via-make", "scope": "tree", "tier": "heavy", "command": ["make", "test"]}`,
		"via-sh":   `{"id": "via-sh", "scope": "tree", "tier": "fast", "command": ["sh", "-c", "make test"]}`,
	})
	if got := GateCheckReproduction(root, "make test"); got != "`tillr-gate tree-check --only via-sh`" {
		t.Fatalf("make test gate check = %q, want the fast check", got)
	}
}

func TestMakeTargetsGateCheckNoReuseAcrossTargets(t *testing.T) {
	t.Parallel()
	root := makeFixture(t, map[string]string{"Makefile": "test:\n\tgo test ./...\n\ncheck:\n\tgo test ./...\n"})
	writeGateDecls(t, root, []string{"only-test"}, map[string]string{
		"only-test": makeCheckBody("only-test", "tree", "fast", "test"),
	})
	cmds, none := GateCheckReproductions(root, "make test check", "")
	if len(cmds) != 1 || cmds[0] != "`tillr-gate tree-check --only only-test`" {
		t.Fatalf("cmds = %v, want the one check for test", cmds)
	}
	if len(none) != 1 || none[0] != "check" {
		t.Fatalf("none = %v, want check with no check", none)
	}
}

func TestMakeTargetsGateCheckDoesNotReuseAcrossTargets(t *testing.T) {
	t.Parallel()
	root := makeFixture(t, map[string]string{"Makefile": "test:\n\tgo test ./...\n\ncheck:\n\tgo test ./...\n"})
	writeGateDecls(t, root, []string{"a-check", "b-check"}, map[string]string{
		"a-check": `{"id": "a-check", "scope": "tree", "tier": "fast", "command": ["make", "test"]}`,
		"b-check": `{"id": "b-check", "scope": "tree", "tier": "fast", "command": ["make", "check"]}`,
	})
	cmds, none := GateCheckReproductions(root, "make test check", "")
	want := []string{"`tillr-gate tree-check --only a-check`", "`tillr-gate tree-check --only b-check`"}
	if len(none) != 0 || strings.Join(cmds, "|") != strings.Join(want, "|") {
		t.Fatalf("cmds = %v none = %v, want %v", cmds, none, want)
	}
}

func TestDefectCriterionTextInDeadlineExceededUsesFastTreeCheck(t *testing.T) {
	t.Parallel()
	root := makeFixture(t, map[string]string{"Makefile": "test:\n\tgo test ./...\n"})
	writeGateDecls(t, root, []string{"make-fast"}, map[string]string{
		"make-fast": makeCheckBody("make-fast", "tree", "fast", "test"),
	})
	text := DefectCriterionTextIn(root, "make test", "context deadline exceeded after 600s", "item-a")
	if !strings.Contains(text, "`tillr-gate tree-check --only make-fast`") {
		t.Fatalf("criterion lacks the fast tree check: %q", text)
	}
}

func TestDefectCriterionTextInMakeFmtUnchanged(t *testing.T) {
	t.Parallel()
	root := makeFixture(t, map[string]string{"Makefile": "fmt:\n\tgofmt -l .\n"})
	want := DefectCriterionText("make fmt", "boom", "item-a")
	if got := DefectCriterionTextIn(root, "make fmt", "boom", "item-a"); got != want {
		t.Fatalf("make fmt criterion = %q, want %q", got, want)
	}
}

// makeCheckBody is a declaration running `make <target>` at the given scope and tier.
func makeCheckBody(id, scope, tier, target string) string {
	return `{"id": "` + id + `", "scope": "` + scope + `", "tier": "` + tier + `", "command": ["make", "` + target + `"]}`
}
