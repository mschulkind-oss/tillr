package triage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// shellVariableGoCase is one go test command the classifier judges with the shell variables it
// sets expanded: flagged commands run the whole suite, the others do not.
type shellVariableGoCase struct {
	command string
	flagged bool
}

func shellVariableGoCases() []shellVariableGoCase {
	return []shellVariableGoCase{
		{command: `pkg=./...; go test "$pkg"`, flagged: true},
		{command: `pkg=./...; go test $pkg`, flagged: true},
		{command: `pkg='./...'; go test "$pkg"`, flagged: true},
		{command: "pkg=./...\ngo test \"$pkg\"", flagged: true},
		{command: `pkg=./... && go test "$pkg"`, flagged: true},
		{command: `pkg=./...; go test "${pkg}"`, flagged: true},
		{command: `pkg=./...; go test "${pkg:-./internal/x}"`, flagged: true},
		{command: `go test "${pkg:-./...}"`, flagged: true},
		{command: `go test ${pkg:=./...}`, flagged: true},
		{command: `pkg=./...; go test "$pkg" -run X`, flagged: true},
		{command: `p=${q:-./...}; go test "$p"`, flagged: true},
		{command: `export pkg=./...; sh -c 'go test "$pkg"'`, flagged: true},
		{command: `for p in ./internal/triage ./...; do go test "$p"; done`, flagged: true},
		{command: `pkg=./...; echo "$pkg"; if true; then go test "$pkg"; fi`, flagged: true},
		{command: `pkg=./internal/triage; go test "$pkg"`, flagged: false},
		{command: `pkg='$x'; go test "$pkg"`, flagged: false},
		{command: `pkg=./...; go test '$pkg'`, flagged: false},
		{command: `pkg=./...; go test \$pkg`, flagged: false},
		{command: `pkg=./...; sh -c 'go test "$pkg"'`, flagged: false},
		{command: `pkg=./...; echo ok`, flagged: false},
		{command: `pkg=./...; unrelated=1; go test "$unrelated" ./internal/x`, flagged: false},
		{command: `go test "$unset_name" ./internal/x`, flagged: false},
		{command: `for p in ./internal/triage; do go test "$p"; done`, flagged: false},
		{command: `pkg=./internal/triage; pkg=./...; echo "$pkg"; go test ./internal/x`, flagged: false},
		{command: `FOO=./... sh -c 'go test "$FOO"'`, flagged: true},
		{command: `FOO=./... go test "$FOO"`, flagged: false},
		{command: `FOO=./internal/x sh -c 'go test "$FOO"'`, flagged: false},
		{command: `pkg=./... go test "$pkg"`, flagged: false},
		{command: `pkg=./...; go test "$(echo ./internal/x)"`, flagged: false},
	}
}

// TestNeedsShimCompatibleReproductionExpandsShellVariables flags and leaves unflagged the go test
// commands whose package words come from shell variables set earlier in the same command.
func TestNeedsShimCompatibleReproductionExpandsShellVariables(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	for _, c := range shellVariableGoCases() {
		if got := NeedsShimCompatibleReproduction(root, c.command); got != c.flagged {
			t.Errorf("NeedsShimCompatibleReproduction(%q) = %v, want %v", c.command, got, c.flagged)
		}
	}
}

// shellVariableStubGo is the `go` the regression test puts on PATH: it hands its arguments to the
// lane shim's judgment, sourced the way the lane shim sources it, and exits with its verdict.
func shellVariableStubGo(t *testing.T, lib string) string {
	t.Helper()
	bin := t.TempDir()
	body := ". " + shQuote(filepath.Join(lib, "shim-lib.sh")) + " && . " + shQuote(filepath.Join(lib, "paths.sh")) +
		" && . " + shQuote(filepath.Join(lib, "go.sh")) + " && shim__go_judge \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// TestShimRefusesShellVariableWholeSuiteRuns runs the shell variable cases under sh through the
// lane shim's go judgment: each flagged command is refused, and each unflagged one passes.
func TestShimRefusesShellVariableWholeSuiteRuns(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh is not available")
	}
	lib := filepath.Join(repoRootForTest(t), "tools", "tillr-run", "shims", "lib")
	root := ceilingFixture(t, "", map[string]int{"big": 26, "small": 3}, nil)
	bin := shellVariableStubGo(t, lib)
	for _, c := range shellVariableGoCases() {
		// The shim passes a -run narrowed go test through (go.sh returns 0 for __gj_run), so only
		// the unnarrowed forms are judged here.
		if strings.Contains(c.command, " -run ") {
			continue
		}
		t.Run(c.command, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("sh", "-c", c.command)
			cmd.Dir = filepath.Join(root, "tools", "fixmod")
			cmd.Env = []string{
				"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
				"__SHIM_LIB=" + filepath.Join(lib, "shim-lib.sh"),
				"TILLR_GIT_LANDING=1",
				"TILLR_TARGET_DIR=" + root,
				"TILLR_GO_WHOLE_SUITE_CEILING=25",
				"TILLR_GO_WHOLE_SUITE_MODULES=",
			}
			out, err := cmd.CombinedOutput()
			refused := err != nil
			if refused != c.flagged {
				t.Fatalf("sh -c %q refused = %v, want %v; output: %s", c.command, refused, c.flagged, out)
			}
		})
	}
}

// TestDefectCriterionTextNamesShellVariableReproduction checks the criterion for a whole-suite
// go test whose package comes from a shell variable: the command is not run, the evidence still
// extracts, and a targeted go test that uses a variable is the criterion's command text.
func TestDefectCriterionTextNamesShellVariableReproduction(t *testing.T) {
	t.Parallel()
	root := repoRootForTest(t)
	command := `pkg=./...; go test "$pkg"`
	evidence := "--- FAIL: TestX (0.00s)\nFAIL\tgithub.com/mschulkind-oss/tillr-drain/internal/triage\t0.1s\nFAIL"
	text := DefectCriterionTextIn(root, command, evidence, "item-a")
	if !strings.Contains(text, "is refused by the lane shim as a whole-suite run") {
		t.Fatalf("criterion does not name the refusal: %q", text)
	}
	if strings.Contains(text, "`"+command+"` completes") {
		t.Fatalf("criterion commands the refused run: %q", text)
	}
	got, _, ok := ExtractDefectCommandAndEvidence(text)
	if !ok || got != command {
		t.Fatalf("ExtractDefectCommandAndEvidence = %q, %v; want %q", got, ok, command)
	}
}

// TestDefectCriterionTextTargetedShellVariableIsExact keeps a targeted go test that uses a shell
// variable on the unchanged criterion text.
func TestDefectCriterionTextTargetedShellVariableIsExact(t *testing.T) {
	t.Parallel()
	command := `pkg=./internal/triage; go test "$pkg"`
	evidence := "context deadline exceeded"
	want := DefectCriterionText(command, evidence, "item-a")
	if got := DefectCriterionTextIn(repoRootForTest(t), command, evidence, "item-a"); got != want {
		t.Fatalf("DefectCriterionTextIn = %q, want %q", got, want)
	}
}

// TestGateCheckReproductionExpandsShellVariableRecipe matches the declared tree check that runs
// the just recipe a shell variable names.
func TestGateCheckReproductionExpandsShellVariableRecipe(t *testing.T) {
	t.Parallel()
	root := justRootFixture(t, "check-fast:\n\tgo test -short -race ./...\n")
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"id": "var-fast", "scope": "tree", "tier": "fast", "command": "just check-fast"}`
	if err := os.WriteFile(filepath.Join(dir, "var-fast.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := GateCheckReproduction(root, `r=check-fast; just "$r"`); got != "`tillr-gate tree-check --only var-fast`" {
		t.Fatalf("GateCheckReproduction = %q", got)
	}
}
