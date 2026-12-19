package triage

import (
	"strings"
	"testing"
)

// justSequenceFixture has a gofmt-only format recipe, a check recipe that runs the whole suite,
// a one recipe whose body runs go test on its parameter, a variadic recipe that only echoes its
// arguments, and a chain recipe whose body line runs two recipes in one just call.
const justSequenceFixture = `format:
	gofmt -l .

check:
	go test ./...

one PKG:
	go test {{PKG}}

many *ARGS:
	echo {{ARGS}}

chain:
	just format check
`

func TestJustCallSequenceClassification(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justSequenceFixture)
	for _, command := range []string{
		"just format check",
		"just check format",
		"just one ./internal/x check",
		"just one ./... format",
		"just chain",
	} {
		if !NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = false, want true", command)
		}
	}
	for _, command := range []string{
		"just format format",
		"just one check",
		"just many format check",
		"just format nosuchrecipe check",
	} {
		if NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

func TestJustCallSequenceRecipeNames(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justSequenceFixture)
	recipes := loadJustRecipes(root)
	got := justRecipesIn(root, recipes, "just format check && just one ./x format")
	want := []string{"format", "check", "one"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("justRecipesIn = %v, want %v", got, want)
	}
	if got := justRecipesIn(root, recipes, "just format nosuchrecipe check"); len(got) != 0 {
		t.Fatalf("justRecipesIn with an unknown recipe = %v, want none", got)
	}
}

func TestJustCallSequenceCriterionForFormatCheck(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justSequenceFixture)
	evidence := "--- FAIL: TestFoo (0.00s)\n    foo_test.go:3: boom\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.01s\nFAIL"
	got := DefectCriterionTextIn(root, "just format check", evidence, "item-a")
	if !strings.Contains(got, "refused by the lane shim") {
		t.Fatalf("just format check lacks the refused-command wording: %q", got)
	}
	if !strings.Contains(got, "go -C tools/tillr-drain test ./internal/triage -run '^(TestFoo)$'") {
		t.Fatalf("criterion lacks the module-selected reproduction: %q", got)
	}
	if strings.Contains(got, "`just format check` completes") {
		t.Fatalf("criterion still commands the refused run: %q", got)
	}
	if cmd, ev, ok := ExtractDefectCommandAndEvidence(got); !ok || cmd != "just format check" || ev != evidence {
		t.Fatalf("ExtractDefectCommandAndEvidence = (%q, %q, %v), want the command and evidence", cmd, ev, ok)
	}
	if got := DefectCriterionTextIn(root, "just format format", evidence, "item-a"); got != DefectCriterionText("just format format", evidence, "item-a") {
		t.Fatalf("just format format changed its criterion: %q", got)
	}
}
