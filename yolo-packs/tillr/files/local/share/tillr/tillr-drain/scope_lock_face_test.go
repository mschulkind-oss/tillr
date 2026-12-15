package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/scopelock"
)

// loopToolArgs is the minimal loop invocation for setupMinimalLoopCheckRoot, with extra flags.
func loopToolArgs(root, storePath, itemStub string, extra ...string) []string {
	args := []string{"loop", "--root", root, "--store", storePath, "--item-bin", itemStub,
		"--brief-template", filepath.Join(root, "brief.md"),
		"--gate", "/bin/true", "--land", "/bin/true", "--verdict", "/bin/true"}
	return append(args, extra...)
}

func TestLoopToolUnknownProfileRefusesStartup(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
	writeLoopPolicyFile(t, filepath.Join(root, ".tillr.toml"), "[tools.alpha]\nowns = [\"tools/alpha/**\"]\n")

	code, out := invoke(t, loopToolArgs(root, storePath, itemStub, "--check", "--tool", "nope")...)
	if code != 2 {
		t.Fatalf("loop --tool nope exited %d, want 2 (usage): %s", code, out)
	}
	if !strings.Contains(string(out), "--tool: unknown tool \"nope\"") || !strings.Contains(string(out), "alpha") {
		t.Fatalf("loop --tool nope did not name the unknown profile and the declared ones: %s", out)
	}
}

func TestLoopToolConflictingFlagsRefuseStartup(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
	writeLoopPolicyFile(t, filepath.Join(root, ".tillr.toml"), "[tools.beta]\nowns = [\"tools/beta/**\"]\n")

	// --tool names a profile this repository does not declare.
	code, out := invoke(t, loopToolArgs(root, storePath, itemStub, "--check", "--tool", "alpha")...)
	if code != 2 || !strings.Contains(string(out), "--tool: unknown tool \"alpha\"") {
		t.Fatalf("loop --tool alpha exited %d, want 2 naming the undeclared profile: %s", code, out)
	}

	// --scope-owns is not a loop flag: owns come from [tools.<name>] in .tillr.toml only.
	code, out = invoke(t, loopToolArgs(root, storePath, itemStub, "--check", "--tool", "beta", "--scope-owns", "tools/beta/**")...)
	if code != 2 || !strings.Contains(string(out), "flag provided but not defined") || !strings.Contains(string(out), "scope-owns") {
		t.Fatalf("loop --scope-owns exited %d, want 2 refusing the flag by name: %s", code, out)
	}
}

func TestScopeLockDirConflictRefusesStartup(t *testing.T) {
	root, storePath, itemStub := setupMinimalLoopCheckRoot(t)
	writeLoopPolicyFile(t, filepath.Join(root, ".tillr.toml"), "[tools.alpha]\nowns = [\"tools/alpha/**\"]\n")
	lockDir := t.TempDir()
	beta, err := scopelock.Acquire(lockDir, "/work/beta", "beta", []string{"tools/alpha/cmd/**"})
	if err != nil {
		t.Fatal(err)
	}
	defer beta.Close()

	// A live drain of another tool holds an owns that overlaps alpha's, so this non-check start is refused.
	code, out := invoke(t, loopToolArgs(root, storePath, itemStub, "--exit-when-drained", "--tool", "alpha", "--scope-lock-dir", lockDir)...)
	if code == 0 {
		t.Fatalf("loop started beside an overlapping live lease: %s", out)
	}
	for _, want := range []string{"scope lock conflict", "tool \"beta\"", "/work/beta", "tools/alpha/cmd/**"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("scope lock refusal lacks %q: %s", want, out)
		}
	}
	if _, err := os.Stat(scopelock.LeasePath(lockDir, "/work/beta", "beta")); err != nil {
		t.Fatalf("the refused start reclaimed the live lease: %v", err)
	}
}
