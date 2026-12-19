package triage

import (
	"path/filepath"
	"strings"
	"testing"
)

// justAliasFixture is a justfile whose aliases name recipes: `alias c := check` and `alias o :=
// one` come before the recipes they name, `alias f := format` and `[private]` `alias pc := check`
// are declared after, and `alias broken := nosuchrecipe` names no recipe of the justfile.
const justAliasFixture = `alias c := check
alias f := format
alias o := one

check:
	go test ./...

format:
	gofmt -l .

one PKG:
	go test {{PKG}}

wrap:
	just c

[private]
alias pc := check

alias broken := nosuchrecipe # a trailing comment
`

func TestJustAliasWholeSuiteClassification(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justAliasFixture)
	sub := filepath.Join(root, "tools", "tillr-drain", "internal", "triage")
	flagged := []struct {
		name, command string
		cwd           string
	}{
		{"alias of check", "just c", root},
		{"alias after its recipe", "just pc", root},
		{"alias before a multi-recipe call", "just f c", root},
		{"alias with an argument", "just o ./...", root},
		{"recipe body calls an alias", "just wrap", root},
		{"alias from a subdirectory", "just c", sub},
	}
	for _, tc := range flagged {
		if !commandRunsWholeSuite(root, tc.cwd, tc.command, map[string]bool{}, 0) {
			t.Fatalf("%s: commandRunsWholeSuite(%q) = false, want true", tc.name, tc.command)
		}
	}
	for _, command := range []string{
		"just f",
		"just o ./internal/x",
		"just f f",
		"just broken",
	} {
		if NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

func TestJustAliasKeepsDefaultRecipeAndOrder(t *testing.T) {
	t.Parallel()
	// An alias between recipes neither counts as a recipe nor takes the [default] of the recipe
	// after it.
	recipes := parseJustfile([]byte("alias c := first\n\nfirst:\n\techo\n\nalias d := first\n\n[default]\nsecond:\n\techo\n"))
	if got := justDefaultRecipe(recipes); got != "second" {
		t.Fatalf("default recipe = %q, want second", got)
	}
	if recipes["first"].order != 1 || recipes["second"].order != 2 {
		t.Fatalf("aliases changed recipe order: first %d, second %d", recipes["first"].order, recipes["second"].order)
	}
	// A [default] above an alias is the attribute of the recipe the alias precedes.
	recipes = parseJustfile([]byte("[default]\nalias d := first\nfirst:\n\techo\nsecond:\n\techo\n"))
	if got := justDefaultRecipe(recipes); got != "first" {
		t.Fatalf("default recipe past an alias = %q, want first", got)
	}
}

func TestDefectCriterionTextInAliasOfWholeSuiteRecipe(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justAliasFixture)
	evidence := "--- FAIL: TestA (0.01s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s"
	text := DefectCriterionTextIn(root, "just c", evidence, "item-a")
	if strings.Contains(text, "`just c` completes") {
		t.Fatalf("criterion commands the forbidden run: %q", text)
	}
	if !strings.Contains(text, "`go -C tools/tillr-drain test ./internal/triage -run '^(TestA)$'`") {
		t.Fatalf("criterion lacks the per-package command: %q", text)
	}
	cmd, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || cmd != "just c" || gotEvidence != evidence {
		t.Fatalf("extract = (%q, %q, %v)", cmd, gotEvidence, ok)
	}
	if got := DefectCriterionTextIn(root, "just f", evidence, "item-a"); got != DefectCriterionText("just f", evidence, "item-a") {
		t.Fatalf("unclassified alias criterion changed: %q", got)
	}
}

func TestDefectCriterionTextInAliasOfFastTreeCheck(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justAliasFixture)
	writeGateDecls(t, root, []string{"fast-c"}, map[string]string{
		"fast-c": checkBody("fast-c", "tree", "fast", "c"),
	})
	evidence := "context deadline exceeded"
	text := DefectCriterionTextIn(root, "just check", evidence, "item-a")
	if !strings.Contains(text, "`tillr-gate tree-check --only fast-c`") {
		t.Fatalf("criterion lacks the single-check command: %q", text)
	}
	if strings.Contains(text, "`just check` completes") {
		t.Fatalf("criterion requires the whole-suite run to complete: %q", text)
	}
	cmd, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || cmd != "just check" || gotEvidence != evidence {
		t.Fatalf("extract = (%q, %q, %v)", cmd, gotEvidence, ok)
	}
}
