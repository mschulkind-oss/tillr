package main_test

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

// TestTopLevelHelpIsCurated pins the Goldfish level-1 shape of `tillr-gate --help`.
func TestTopLevelHelpIsCurated(t *testing.T) {
	code, out := run(t, "--help")
	text := string(out)
	if code != record.ExitOK {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(text, "\x1b") {
		t.Fatalf("escape sequence in help: %q", text)
	}
	for _, want := range []string{"Usage:\n", "Examples:\n", "tillr-gate change --base main", "tillr-gate run --input plan.json --worktree .",
		"tillr-gate <face> --help", "tools/tillr-gate/README.md"} {
		if !strings.Contains(text, want) {
			t.Errorf("help lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "tillr-gate docs") {
		t.Errorf("help names a docs face that does not exist:\n%s", text)
	}
}

func TestChecksHelpDocumentsJSONSchema(t *testing.T) {
	code, out := run(t, "checks", "--help")
	text := string(out)
	if code != record.ExitOK {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"id", "label", "command", "scope", "tier", "budget_ms", "timeout_ms", "reads"} {
		if !strings.Contains(text, want) {
			t.Errorf("checks --help lacks JSON schema field %q:\n%s", want, text)
		}
	}
}
