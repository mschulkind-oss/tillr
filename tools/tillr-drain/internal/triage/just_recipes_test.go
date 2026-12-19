package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// justRootFixture writes a fixture repository root under a fresh temp dir: a justfile with the
// given text, and the tools/tillr-drain module with its internal/triage package, so a failing
// package in the evidence resolves to a module. It returns the root.
func justRootFixture(t *testing.T, justfile string) string {
	t.Helper()
	root := t.TempDir()
	mod := filepath.Join(root, "tools", "tillr-drain")
	if err := os.MkdirAll(filepath.Join(mod, "internal", "triage"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module github.com/mschulkind-oss/tillr-drain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".justfile"), []byte(justfile), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

const justFixtureBody = `set shell := ["bash", "-c"]

check-direct:
	go test ./...

check-dep: check-direct

check-nested:
	@echo start
	just check-direct

loop-a: loop-b
	just loop-b

loop-b:
	just loop-a

ring-a:
	just ring-b

ring-b:
	just ring-a
	go test ./...

format:
	gofmt -l .

pure-dep: format
	echo done
`

func TestJustRecipeWholeSuiteClassification(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justFixtureBody)
	for _, command := range []string{
		"just check-direct",
		"just check-dep",
		"just check-nested",
		"just ring-a",
		"env A=1 just check-nested",
		"sh -c 'just check-dep'",
		"just", // the default recipe is the first one, check-direct, which runs go test
	} {
		if !NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = false, want true", command)
		}
	}
	for _, command := range []string{
		"just format",
		"just pure-dep",
		"just loop-a",
		"just loop-b",
		"just missing-recipe",
	} {
		if NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

func TestJustRecipeWithoutJustfileIsNotClassified(t *testing.T) {
	t.Parallel()
	if NeedsShimCompatibleReproduction(t.TempDir(), "just check-direct") {
		t.Fatal("a recipe with no justfile under root was classified")
	}
	if NeedsShimCompatibleReproduction("", "just check-direct") {
		t.Fatal("a recipe with no root was classified")
	}
}

func TestJustRecipeCriterionTextOnlyChangesForWholeSuiteRecipes(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justFixtureBody)
	evidence := "context deadline exceeded"
	want := DefectCriterionText("just format", evidence, "item-a")
	if got := DefectCriterionTextIn(root, "just format", evidence, "item-a"); got != want {
		t.Fatalf("unclassified recipe criterion changed:\n%q\nwant\n%q", got, want)
	}
	if got := DefectCriterionTextIn(root, "just missing-recipe", evidence, "item-a"); got != DefectCriterionText("just missing-recipe", evidence, "item-a") {
		t.Fatalf("missing recipe criterion changed: %q", got)
	}
	got := DefectCriterionTextIn(root, "just check-dep", evidence, "item-a")
	if !strings.Contains(got, "refused by the lane shim") {
		t.Fatalf("whole-suite dependency recipe lacks the refused-command wording: %q", got)
	}
	if strings.Contains(got, "`just check-dep` completes") {
		t.Fatalf("whole-suite dependency recipe still commands the run: %q", got)
	}
}
