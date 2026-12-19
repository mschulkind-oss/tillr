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

// TestClassifyShimCommandReportsUnreadScripts judges which commands run a script the classifier
// cannot read: a `/` command word naming a regular file the script files do not read, a script
// interpreter with a file operand, and the recipes that run one. A missing file, a non-path word
// and an option-led interpreter run report none.
func TestClassifyShimCommandReportsUnreadScripts(t *testing.T) {
	t.Parallel()
	root := unreadScriptFixture(t)
	cases := []struct {
		command string
		unread  bool
	}{
		{"./scripts/test.py", true},
		{"python3 scripts/test.py", true},
		{"/usr/bin/env python3 scripts/test.py", true},
		{"/usr/bin/python3 scripts/test.py", true},
		{"just check", true},
		{"make test", false},
		{"ls scripts", false},
		{"./scripts/missing.py", false},
		{"python3 -m pytest", false},
		{"sh missing.sh", false},
	}
	for _, c := range cases {
		whole, unread := ClassifyShimCommand(root, c.command)
		if whole {
			t.Errorf("ClassifyShimCommand(%q) reports a whole-suite run in a fixture with no go test", c.command)
		}
		if unread != c.unread {
			t.Errorf("ClassifyShimCommand(%q) unread = %v, want %v", c.command, unread, c.unread)
		}
	}
}

// TestClassifyShimCommandReportsSkippedScripts reports the readable scripts the depth bound and a
// cycle skip, and not the ones the classifier reads.
func TestClassifyShimCommandReportsSkippedScripts(t *testing.T) {
	t.Parallel()
	root := scriptFilesFixture(t)
	cases := []struct {
		command string
		unread  bool
	}{
		{"sh outer.sh", true},
		{"sh deep00.sh", true},
		{"sh short00.sh", false},
		{"sh targeted.sh", false},
	}
	for _, c := range cases {
		if _, unread := ClassifyShimCommand(root, c.command); unread != c.unread {
			t.Errorf("ClassifyShimCommand(%q) unread = %v, want %v", c.command, unread, c.unread)
		}
	}
}

// TestDefectCriterionTextNamesReproductionForUnreadScript checks the criterion for a command that
// runs an unread script: the sentence names the shim-accepted targeted command, the evidence still
// extracts, and the commands with no unread script or no reproduction keep the exact text.
func TestDefectCriterionTextNamesReproductionForUnreadScript(t *testing.T) {
	t.Parallel()
	root := unreadScriptFixture(t)
	want := "`go -C tools/fixmod test ./small -run '^(TestX)$'`"
	for _, command := range []string{"./scripts/test.py", "python3 scripts/test.py", "just check"} {
		text := DefectCriterionTextIn(root, command, unreadScriptEvidence, "item-a")
		if !strings.Contains(text, "runs an unread script, so reproduce with "+want) {
			t.Errorf("DefectCriterionTextIn(%q) lacks the targeted reproduction %s: %q", command, want, text)
		}
		if !strings.Contains(text, "the failure below no longer reproduces. The command `"+command+"` runs an unread script") {
			t.Errorf("DefectCriterionTextIn(%q) does not place the sentence after the failure sentence: %q", command, text)
		}
		gotCommand, gotEvidence, ok := ExtractDefectCommandAndEvidence(text)
		if !ok || gotCommand != command || gotEvidence != unreadScriptEvidence {
			t.Errorf("extract(%q) = (%q, %q, %v), want the command and evidence back", command, gotCommand, gotEvidence, ok)
		}
	}
	for _, c := range []struct{ command, evidence string }{
		{"make test", unreadScriptEvidence},
		{"./scripts/missing.py", unreadScriptEvidence},
		{"python3 -m pytest", unreadScriptEvidence},
		{"./scripts/test.py", "--- FAIL: TestX (0.01s)\nFAIL"},
	} {
		got := DefectCriterionTextIn(root, c.command, c.evidence, "item-a")
		if want := DefectCriterionText(c.command, c.evidence, "item-a"); got != want {
			t.Errorf("DefectCriterionTextIn(%q) = %q, want exact %q", c.command, got, want)
		}
	}
}
