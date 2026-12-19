package triage

import (
	"strings"
	"testing"
)

// justParamFixtureText is a justfile whose braces are written as << and >> and turned into the
// just interpolation form by justParamFixture, so no double opening brace appears in this source.
const justParamFixtureText = `gotest pkgs="./...":
	go test <<pkgs>>

vrun +pkgs:
	go test <<pkgs>>

vtargeted *pkgs:
	go test <<pkgs>>

targeted pkgs:
	go test <<pkgs>>

check-paren: (gotest "./...")

check-default: (gotest)

check-bare: gotest

check-variadic: (vrun "./internal/triage" "./...")

check-variadic-star: (vtargeted "./...")

check-nested-call:
	just gotest "./..."

check-targeted: (gotest "./internal/triage")

check-targeted-var: (vrun "./internal/triage")

check-targeted-required: (targeted "./internal/triage")

check-nested-targeted:
	just gotest "./internal/triage"

cyc-a: (cyc-b "x")

cyc-b y:
	just cyc-a <<y>>

grow x:
	just grow <<x>>z
`

// justParamFixture is justParamFixtureText with its << and >> written as just interpolation braces.
func justParamFixture() string {
	return strings.NewReplacer("<<", "{{", ">>", "}}").Replace(justParamFixtureText)
}

func TestJustParameterizedDependencyClassification(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justParamFixture())
	for _, command := range []string{
		"just check-paren",
		"just check-default",
		"just check-bare",
		"just check-variadic",
		"just check-variadic-star",
		"just check-nested-call",
		"just gotest ./...",
	} {
		if !NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = false, want true", command)
		}
	}
	for _, command := range []string{
		"just check-targeted",
		"just check-targeted-var",
		"just check-targeted-required",
		"just check-nested-targeted",
		"just gotest ./internal/triage",
		"just cyc-a",
		"just cyc-b",
		"just grow a",
	} {
		if NeedsShimCompatibleReproduction(root, command) {
			t.Fatalf("NeedsShimCompatibleReproduction(%q) = true, want false", command)
		}
	}
}

func TestJustParameterizedDependencyCriterionNamesTargetedPackage(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, justParamFixture())
	evidence := "--- FAIL: TestFoo (0.00s)\n    foo_test.go:3: boom\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.01s\nFAIL"
	got := DefectCriterionTextIn(root, "just check-paren", evidence, "item-a")
	if !strings.Contains(got, "refused by the lane shim") {
		t.Fatalf("parameterized dependency recipe lacks the refused-command wording: %q", got)
	}
	if !strings.Contains(got, "go -C tools/tillr-drain test ./internal/triage -run '^(TestFoo)$'") {
		t.Fatalf("criterion lacks the module-selected reproduction: %q", got)
	}
	if strings.Contains(got, "`just check-paren` completes") {
		t.Fatalf("parameterized dependency recipe still commands the run: %q", got)
	}
	plain := "just check-targeted"
	if got := DefectCriterionTextIn(root, plain, evidence, "item-a"); got != DefectCriterionText(plain, evidence, "item-a") {
		t.Fatalf("recipe with no whole-suite path changed its criterion: %q", got)
	}
}
