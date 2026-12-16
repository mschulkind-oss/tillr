package run

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpendOutputsDirFollowsReadOnlyAccess(t *testing.T) {
	env := []string{"TILLR_OUTPUTS_DIR=/lane/artifacts"}
	if got := spendOutputsDir(AccessReadOnly, env); got != "/lane/artifacts" {
		t.Fatalf("read-only outputs dir = %q, want /lane/artifacts", got)
	}
	if got := spendOutputsDir(AccessWrite, env); got != "" {
		t.Fatalf("write outputs dir = %q, want empty", got)
	}
	if got := spendOutputsDir("", env); got != "" {
		t.Fatalf("unset access outputs dir = %q, want empty", got)
	}
}

// fakeSpendExtractor writes an extractor that records its argv to argsPath and writes an
// empty incomplete report to the --out path, so readSpend completes its extraction.
func fakeSpendExtractor(t *testing.T, backendsDir, adapterDir, argsPath string) {
	t.Helper()
	dir := filepath.Join(backendsDir, adapterDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > '" + argsPath + "'\n" +
		"out=\n" +
		"while [ $# -gt 0 ]; do if [ \"$1\" = --out ]; then out=$2; fi; shift; done\n" +
		"printf 'complete: no\\n' > \"$out\"\n"
	if err := os.WriteFile(filepath.Join(dir, "extract-report"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func extractorArgs(t *testing.T, argsPath string) []string {
	t.Helper()
	raw, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatalf("extractor was not run: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func hasVerdictFlag(args []string, want string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--verdict-file" && args[i+1] == want {
			return true
		}
	}
	return false
}

func TestReadSpendPassesVerdictFileToFinalAgyExtraction(t *testing.T) {
	backends := t.TempDir()
	laneDir := t.TempDir()
	argsPath := filepath.Join(t.TempDir(), "args")
	fakeSpendExtractor(t, backends, "agy", argsPath)
	logPath := filepath.Join(laneDir, "stream.jsonl")
	if err := os.WriteFile(logPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exitCode := 0
	outputs := "/lane/artifacts"
	readSpend(context.Background(), backends, "agy/run-agy", "agy", laneDir, logPath, &exitCode, outputs, true)
	want := filepath.Join(outputs, "verdict.json")
	if args := extractorArgs(t, argsPath); !hasVerdictFlag(args, want) {
		t.Fatalf("final extraction args = %q, want --verdict-file %s", args, want)
	}
}

func TestReadSpendOmitsVerdictFileWithoutOutputsDir(t *testing.T) {
	backends := t.TempDir()
	laneDir := t.TempDir()
	argsPath := filepath.Join(t.TempDir(), "args")
	fakeSpendExtractor(t, backends, "agy", argsPath)
	logPath := filepath.Join(laneDir, "stream.jsonl")
	if err := os.WriteFile(logPath, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exitCode := 0
	readSpend(context.Background(), backends, "agy/run-agy", "agy", laneDir, logPath, &exitCode, "", true)
	for _, arg := range extractorArgs(t, argsPath) {
		if arg == "--verdict-file" {
			t.Fatalf("extraction without an outputs dir passed --verdict-file")
		}
	}
}
