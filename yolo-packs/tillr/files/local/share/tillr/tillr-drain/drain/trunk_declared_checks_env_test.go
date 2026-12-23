package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/subprocenv"
)

// runDeclaredChecksGit runs one git command for the declaration-read fixture with the
// caller's environment stripped of repository variables, so the fixture itself is
// independent of whatever the test poisons afterwards.
func runDeclaredChecksGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitEnvWithoutRepoVars(),
		"GIT_AUTHOR_NAME=tillr", "GIT_AUTHOR_EMAIL=tillr@example.invalid",
		"GIT_COMMITTER_NAME=tillr", "GIT_COMMITTER_EMAIL=tillr@example.invalid")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, dir, err)
	}
	return strings.TrimSpace(string(out))
}

// gitEnvWithoutRepoVars returns the process environment minus the variables that
// redirect git to another repository.
func gitEnvWithoutRepoVars() []string {
	kept := []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

// TestReadDeclaredChecksAtCommitIgnoresPoisonedGitEnv proves all three git subprocesses
// of readDeclaredChecksAtCommit (cat-file -t, ls-tree -z, cat-file -p <blob>) run under
// the repository-isolating env, so inherited GIT_DIR/GIT_WORK_TREE pointing at a foreign
// repository cannot make the declaration read fail.
func TestReadDeclaredChecksAtCommitIgnoresPoisonedGitEnv(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "repo")
	foreign := filepath.Join(parent, "foreign")
	for _, dir := range []string{root, foreign} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runDeclaredChecksGit(t, root, "init", "-q")
	runDeclaredChecksGit(t, foreign, "init", "-q")
	checks := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, body := range map[string]string{"unit": `{"id":"unit","kind":"unit"}`, "lint": `{"id":"lint","kind":"lint"}`} {
		if err := os.WriteFile(filepath.Join(checks, id+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runDeclaredChecksGit(t, root, "add", "tools/gate/checks")
	runDeclaredChecksGit(t, root, "commit", "-qm", "declare checks")
	rev := runDeclaredChecksGit(t, root, "rev-parse", "HEAD")

	t.Setenv("GIT_DIR", filepath.Join(foreign, ".git"))
	t.Setenv("GIT_WORK_TREE", foreign)
	env := subprocenv.Git(nil, parent)
	got, ok := readDeclaredChecksAtCommit(context.Background(), root, rev, "tools/gate/checks", env)
	if !ok {
		t.Fatalf("readDeclaredChecksAtCommit failed under poisoned GIT_DIR/GIT_WORK_TREE")
	}
	want := map[string]bool{"unit": true, "lint": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("declared checks=%v, want %v", got, want)
	}
}
