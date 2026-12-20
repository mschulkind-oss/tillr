package triage

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// justCommandJustfile is a justfile whose gate recipe runs a whole-suite go test through just -c's
// argv form, so the recipe body line classifies as the command runs.
const justCommandJustfile = "gate:\n    just --command go test ./...\n\nunused:\n    true\n"

// justCommandFixture is a ceilingFixture with a justfile at its root and a 26-test package, which is
// over the lane ceiling, and a 3-test package under it.
func justCommandFixture(t *testing.T) string {
	t.Helper()
	return ceilingFixture(t, "", map[string]int{"big": 26, "small": 3}, map[string]string{
		"justfile":  justCommandJustfile,
		"sub/.keep": "",
	})
}

// TestClassifyShimCommandJustCommandWhole reports the just -c and --command calls whose argv is a
// whole-suite go test as whole, under every spelling the call takes and from a recipe body.
func TestClassifyShimCommandJustCommandWhole(t *testing.T) {
	t.Parallel()
	root := justCommandFixture(t)
	for _, command := range []string{
		"just --command go -C tools/fixmod test ./...",
		"just -c go test ./...",
		"just --command=go test ./...",
		"just -d sub --command go test ./...",
		"just --command go -C tools/fixmod test ./big",
		"just gate",
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			whole, _ := ClassifyShimCommand(root, command)
			if !whole {
				t.Errorf("ClassifyShimCommand(%q) reports no whole-suite run, want one", command)
			}
		})
	}
}

// TestClassifyShimCommandJustCommandNotWhole keeps the just -c and --command calls that are not a
// whole-suite run unwhole and unclassified, and the calls with no justfile under root unclassified.
func TestClassifyShimCommandJustCommandNotWhole(t *testing.T) {
	t.Parallel()
	root := justCommandFixture(t)
	bare := ceilingFixture(t, "", map[string]int{"small": 3}, nil)
	cases := []struct {
		root, command string
	}{
		{root, "just -c ls"},
		{root, "just --command ls"},
		{root, "just -c 'go test ./...'"},
		{root, "just --command go test ./internal/x"},
		{root, "just --evaluate"},
		{bare, "just --command go test ./..."},
		{bare, "just --command go test ./internal/x"},
	}
	for _, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			t.Parallel()
			whole, unclassified := ClassifyShimCommand(c.root, c.command)
			if whole {
				t.Errorf("ClassifyShimCommand(%q) reports a whole-suite run, want none", c.command)
			}
			if !unclassified {
				t.Errorf("ClassifyShimCommand(%q) is classified, want unclassified", c.command)
			}
		})
	}
}

// TestDefectCriterionTextNamesReproductionForJustCommand checks the criterion for a just --command
// call whose argv is a whole-suite go test: it does not command the run, names the module-selected
// targeted reproduction for the failing package, and the command and evidence still extract.
func TestDefectCriterionTextNamesReproductionForJustCommand(t *testing.T) {
	t.Parallel()
	root := ceilingFixture(t, "", map[string]int{"big": 26, "small": 3}, map[string]string{
		"justfile":                     "unused:\n    true\n",
		"tools/fixmod/small/a_test.go": "package small\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	})
	const command = "just --command go -C tools/fixmod test ./..."
	evidence := "--- FAIL: TestA (0.00s)\nFAIL\texample.com/fixmod/small"
	want := "`go -C tools/fixmod test ./small -run '^(TestA)$'`"
	text := DefectCriterionTextIn(root, command, evidence, "item-a")
	if strings.Contains(text, "` completes") {
		t.Errorf("DefectCriterionTextIn(%q) commands the command: %q", command, text)
	}
	if !strings.Contains(text, want) {
		t.Errorf("DefectCriterionTextIn(%q) lacks the reproduction %q: %q", command, want, text)
	}
	gotCommand, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || gotCommand != command || gotEvidence != evidence {
		t.Errorf("extract(%q) = (%q, %q, %v), want the command and evidence back", command, gotCommand, gotEvidence, ok)
	}
	// With no failing package and no gate check, the criterion gives the no-reproduction text and
	// does not name the original command as a requirement.
	none := DefectCriterionTextIn(root, command, "nothing failed here\n", "item-a")
	if strings.Contains(none, "` completes") || !strings.Contains(none, "No shim-compatible reproduction could be derived") {
		t.Errorf("DefectCriterionTextIn(%q) with no reproduction = %q, want the no-reproduction text", command, none)
	}
}

// TestJustCommandReproductionPassesShim runs the reproduction the criterion names for a just --command
// whole-suite call through the lane shim, which must accept it with exit status 0.
func TestJustCommandReproductionPassesShim(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	lib := filepath.Join(repoRootForTest(t), "tools", "tillr-run", "shims", "lib")
	root := ceilingFixture(t, "", map[string]int{"big": 26, "small": 3}, map[string]string{
		"justfile":                     "unused:\n    true\n",
		"tools/fixmod/small/a_test.go": "package small\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	})
	evidence := "--- FAIL: TestA (0.00s)\nFAIL\texample.com/fixmod/small"
	text := DefectCriterionTextIn(root, "just --command go -C tools/fixmod test ./...", evidence, "item-a")
	cmds := shimGoCommands(text)
	if len(cmds) == 0 {
		t.Fatalf("expected a generated go command: %q", text)
	}
	ceiling, modules := pinnedWholeSuite(t, root)
	for _, command := range cmds {
		if got := shimJudge(t, root, lib, command, ceiling, modules); got != 0 {
			t.Fatalf("the lane shim refuses %q with exit %d", command, got)
		}
	}
}
