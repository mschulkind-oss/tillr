package triage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// unreadScriptFixture is a ceilingFixture repository with a python script under a python shebang
// (scripts/test.py, executable), a justfile whose check recipe runs it, and a shell script that
// runs the same python file as its body. Package small of module tools/fixmod has three tests.
func unreadScriptFixture(t *testing.T) string {
	t.Helper()
	root := ceilingFixture(t, "", map[string]int{"small": 3}, map[string]string{
		"scripts/test.py": "#!/usr/bin/env python3\nprint('ok')\n",
		"justfile":        "check:\n    python3 scripts/test.py\n",
	})
	if err := os.Chmod(filepath.Join(root, "scripts", "test.py"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

// unreadScriptEvidence is go test output naming one failing test in the fixture's small package.
const unreadScriptEvidence = "--- FAIL: TestX (0.01s)\nFAIL\texample.com/fixmod/small\t0.1s"

// TestClassifyShimCommandReportsUnclassified judges which commands are not proven shim-safe: an
// interpreter or executable script the classifier does not read, a missing or option-led script,
// a recipe that runs one, a make call with no makefile, and the wrappers that run arbitrary
// commands. A listed utility, a targeted go test and a just call that runs no recipe are proven.
func TestClassifyShimCommandReportsUnclassified(t *testing.T) {
	t.Parallel()
	root := unreadScriptFixture(t)
	cases := []struct {
		command      string
		unclassified bool
	}{
		{"./scripts/test.py", true},
		{"python3 scripts/test.py", true},
		{"/usr/bin/env python3 scripts/test.py", true},
		{"/usr/bin/python3 scripts/test.py", true},
		{"just check", true},
		{"make test", true},
		{"task test", true},
		{"mage test", true},
		{"eval echo hi", true},
		{"xargs ls", true},
		{"go run ./cmd/x", true},
		{"./scripts/missing.py", true},
		{"python3 -m pytest", true},
		{"sh missing.sh", true},
		{"ls scripts", false},
		{"go -C tools/fixmod test ./small", false},
	}
	for _, c := range cases {
		whole, unclassified := ClassifyShimCommand(root, c.command)
		if whole {
			t.Errorf("ClassifyShimCommand(%q) reports a whole-suite run in a fixture with no go test", c.command)
		}
		if unclassified != c.unclassified {
			t.Errorf("ClassifyShimCommand(%q) unclassified = %v, want %v", c.command, unclassified, c.unclassified)
		}
	}
}

// TestClassifyShimCommandReportsSkippedScripts reports the readable scripts the depth bound and a
// cycle skip, and not the ones the classifier reads.
func TestClassifyShimCommandReportsSkippedScripts(t *testing.T) {
	t.Parallel()
	root := scriptFilesFixture(t)
	cases := []struct {
		command      string
		unclassified bool
	}{
		{"sh outer.sh", true},
		{"sh deep00.sh", true},
		{"sh short00.sh", false},
		{"sh targeted.sh", false},
	}
	for _, c := range cases {
		if _, unclassified := ClassifyShimCommand(root, c.command); unclassified != c.unclassified {
			t.Errorf("ClassifyShimCommand(%q) unclassified = %v, want %v", c.command, unclassified, c.unclassified)
		}
	}
}

// TestDefectCriterionTextNamesReproductionForUnclassifiedCommand checks the criterion for a command
// that is not proven shim-safe: the sentence does not command it, names the shim-accepted targeted
// command, and the command and evidence still extract. Proven commands keep the exact text.
func TestDefectCriterionTextNamesReproductionForUnclassifiedCommand(t *testing.T) {
	t.Parallel()
	root := unreadScriptFixture(t)
	want := "`go -C tools/fixmod test ./small -run '^(TestX)$'`"
	for _, command := range []string{"./scripts/test.py", "python3 scripts/test.py", "just check"} {
		text := DefectCriterionTextIn(root, command, unreadScriptEvidence, "item-a")
		prefix := "The obstacle's command `" + command + "` was not proven shim-safe, so if the lane shim refuses it as a whole-suite run this criterion does not require running it. A focused reproduction or regression test shows the failure below no longer reproduces. Reproduce with " + want + "."
		if !strings.HasPrefix(text, prefix) {
			t.Errorf("DefectCriterionTextIn(%q) lacks the prefix %q: %q", command, prefix, text)
		}
		if strings.Contains(text, "` completes") {
			t.Errorf("DefectCriterionTextIn(%q) commands the command: %q", command, text)
		}
		gotCommand, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
		if !ok || gotCommand != command || gotEvidence != unreadScriptEvidence {
			t.Errorf("extract(%q) = (%q, %q, %v), want the command and evidence back", command, gotCommand, gotEvidence, ok)
		}
	}
	for _, c := range []struct{ command, evidence string }{
		{"ls scripts", unreadScriptEvidence},
		{"go -C tools/fixmod test ./small", unreadScriptEvidence},
	} {
		got := DefectCriterionTextIn(root, c.command, c.evidence, "item-a")
		if want := DefectCriterionText(c.command, c.evidence, "item-a"); got != want {
			t.Errorf("DefectCriterionTextIn(%q) = %q, want exact %q", c.command, got, want)
		}
	}
}
