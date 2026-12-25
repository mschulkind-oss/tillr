package triage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ceilingClassifyCase is one go test command over the fixture module at tools/fixmod and whether
// the classifier must flag it as whole-suite (flagged) or leave it to the lane shim (not flagged).
type ceilingClassifyCase struct {
	name    string
	command string
	toml    string
	flagged bool
}

// ceilingClassifyFixture is the fixture for the ceiling table: tools/fixmod holds a 26-test package
// big, two 13-test packages a and b, and a 3-test package small.
func ceilingClassifyFixture(t *testing.T, toml string) string {
	t.Helper()
	return ceilingFixture(t, toml, map[string]int{"big": 26, "a": 13, "b": 13, "small": 3}, nil)
}

func ceilingClassifyCases() []ceilingClassifyCase {
	return []ceilingClassifyCase{
		{name: "26-test package unnarrowed", command: "go -C tools/fixmod test ./big", flagged: true},
		{name: "bare -C into the 26-test package", command: "go -C tools/fixmod/big test", flagged: true},
		{name: "two 13-test packages together", command: "go -C tools/fixmod test ./a ./b"},
		{name: "one of two packages over the ceiling", command: "go -C tools/fixmod test ./a ./big", flagged: true},
		{name: "26-test package with a non-narrowing -run", command: "go -C tools/fixmod test ./big -run '.*'", flagged: true},
		{name: "26-test package with a narrowing -run", command: "go -C tools/fixmod test ./big -run '^(TestX)$'"},
		{name: "26-test package with -exec true", command: "go -C tools/fixmod test ./big -exec true"},
		{name: "26-test package with -list", command: "go -C tools/fixmod test ./big -list ."},
		{name: "3-test package unnarrowed", command: "go -C tools/fixmod test ./small"},
		{name: "26-test package under a raised ceiling", command: "go -C tools/fixmod test ./big", toml: "[lanes]\nwhole_suite_test_ceiling = 40\n"},
		{name: "26-test package in an exempt module", command: "go -C tools/fixmod test ./big", toml: "[lanes]\nwhole_suite_modules = [\"tools/fixmod\"]\n"},
	}
}

func TestNeedsShimCompatibleReproductionFlagsOverCeilingGoTest(t *testing.T) {
	t.Parallel()
	for _, c := range ceilingClassifyCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := ceilingClassifyFixture(t, c.toml)
			if got := NeedsShimCompatibleReproduction(root, c.command); got != c.flagged {
				t.Fatalf("NeedsShimCompatibleReproduction(%q) = %v, want %v", c.command, got, c.flagged)
			}
		})
	}
}

func TestNeedsShimCompatibleReproductionFlagsOverCeilingJustRecipe(t *testing.T) {
	t.Parallel()
	root := ceilingClassifyFixture(t, "")
	if err := os.WriteFile(filepath.Join(root, "justfile"), []byte("check-big:\n\tgo -C tools/fixmod test ./big\n\ncheck-small:\n\tgo -C tools/fixmod test ./small\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !NeedsShimCompatibleReproduction(root, "just check-big") {
		t.Fatal("just check-big runs the 26-test package unnarrowed, want flagged")
	}
	if NeedsShimCompatibleReproduction(root, "just check-small") {
		t.Fatal("just check-small runs the 3-test package unnarrowed, want not flagged")
	}
}

// TestNeedsShimCompatibleReproductionMatchesTheLaneShim checks the classifier against the lane
// shim's own judgment of every go test case in the table: shim__go_judge refuses (exit 1) exactly
// the commands the classifier flags.
func TestNeedsShimCompatibleReproductionMatchesTheLaneShim(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	lib := filepath.Join(repoRootForTest(t), "tools", "tillr-run", "shims", "lib")
	for _, c := range ceilingClassifyCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := ceilingClassifyFixture(t, c.toml)
			ceiling, modules := pinnedWholeSuite(t, root)
			got := shimJudge(t, root, lib, c.command, ceiling, modules)
			if got != 0 && got != 1 {
				t.Fatalf("the lane shim judged %q with exit %d; the libraries did not load", c.command, got)
			}
			refused := got == 1
			if flagged := NeedsShimCompatibleReproduction(root, c.command); flagged != refused {
				t.Fatalf("classifier flags %q = %v, but the lane shim refuses it = %v", c.command, flagged, refused)
			}
		})
	}
}

// TestDefectCriterionTextInRefusedOverCeilingCommand covers the refused-command criterion for a
// COMMAND over the ceiling: a named failing test gives its -run command, a package named with no
// failing test falls back, and the 3-test package keeps DefectCriterionText exactly.
func TestDefectCriterionTextInRefusedOverCeilingCommand(t *testing.T) {
	t.Parallel()
	const command = "go -C tools/fixmod test ./big"
	root := ceilingClassifyFixture(t, "")
	named := DefectCriterionTextIn(root, command, failLines(fixBig, []string{"TestX"}, "\t0.01s"), "item-a")
	if want := "`go -C tools/fixmod test ./big -run '^(TestX)$'`"; !strings.Contains(named, want) {
		t.Fatalf("criterion lacks %q: %q", want, named)
	}
	if !strings.Contains(named, "refused by the lane shim") {
		t.Fatalf("criterion does not name the refused command: %q", named)
	}
	unnamed := DefectCriterionTextIn(root, command, failLines(fixBig, nil, "\t0.01s"), "item-a")
	if strings.Contains(unnamed, "Reproduce with `"+command+"`") {
		t.Fatalf("criterion commands the refused command: %q", unnamed)
	}
	if !strings.Contains(unnamed, "No shim-compatible reproduction could be derived for failing package "+fixBig+".") {
		t.Fatalf("criterion lacks the package fallback: %q", unnamed)
	}
	const small = "go -C tools/fixmod test ./small"
	evidence := failLines("example.com/fixmod/small", []string{"TestX"}, "\t0.01s")
	if got, want := DefectCriterionTextIn(root, small, evidence, "item-a"), DefectCriterionText(small, evidence, "item-a"); got != want {
		t.Fatalf("the 3-test package criterion = %q, want DefectCriterionText %q", got, want)
	}
}
