package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr/store"
)

func hasGitCommitSubcommand(args []string) bool {
	for _, arg := range args {
		if arg == "commit" || arg == "commit-tree" {
			return true
		}
	}
	return false
}

func clearGitRepoEnv(env []string) []string {
	kept := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_IMPLICIT_WORK_TREE", "GIT_NAMESPACE", "GIT_GRAFT_FILE",
			"GIT_SHALLOW_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS",
			"GIT_PREFIX", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func requireFixtureCommitRepo(t testing.TB, dir string, args []string) {
	t.Helper()
	if !hasGitCommitSubcommand(args) {
		return
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("resolving fixture git dir %q: %v", dir, err)
	}
	cmd := exec.Command("git", "-C", absDir, "rev-parse", "--git-dir")
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range clearGitRepoEnv(os.Environ()) {
		if strings.HasPrefix(entry, "GIT_CEILING_DIRECTORIES=") {
			continue
		}
		env = append(env, entry)
	}
	cmd.Env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(absDir))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("refusing git %v in %s: directory is not its own repository (%v: %s)", args, dir, err, strings.TrimSpace(string(out)))
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return runGitEnv(t, dir, nil, args...)
}

// fixedGitDates pins both commit dates so a rebuilt commit has the same hash; it is passed to
// runGitEnv as that one git child's environment rather than set on the whole process.
var fixedGitDates = []string{"GIT_AUTHOR_DATE=2026-11-15T00:00:00Z", "GIT_COMMITTER_DATE=2026-11-15T00:00:00Z"}

// runGitEnv is runGit with extra NAME=value entries for this one git child only.
func runGitEnv(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	requireFixtureCommitRepo(t, dir, args)
	if len(env) == 0 {
		if out, err, handled := boundaryPkg.RevParseFast(dir, args...); handled && err == nil {
			return strings.TrimSpace(out)
		}
	}
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(append(clearGitRepoEnv(os.Environ()),
		"GIT_AUTHOR_NAME=tillr", "GIT_AUTHOR_EMAIL=tillr@example.invalid",
		"GIT_COMMITTER_NAME=tillr", "GIT_COMMITTER_EMAIL=tillr@example.invalid"), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeForkFile(t *testing.T, path, body string) {
	t.Helper()
	if err := writeForkSafe(path, []byte(body), 0o644); err != nil {
		t.Fatalf("writing %s failed: %v", path, err)
	}
}

// sharedTempDirs holds the directories shared test binaries are built into, so the
// package's TestMain can remove them when the run ends.
var (
	sharedTempDirsMu sync.Mutex
	sharedTempDirs   []string
)

func registerSharedTempDir(dir string) {
	sharedTempDirsMu.Lock()
	defer sharedTempDirsMu.Unlock()
	sharedTempDirs = append(sharedTempDirs, dir)
}

func removeSharedTempDirs() {
	sharedTempDirsMu.Lock()
	defer sharedTempDirsMu.Unlock()
	for _, dir := range sharedTempDirs {
		_ = os.RemoveAll(dir)
	}
	sharedTempDirs = nil
}

func committedRoot(t *testing.T) (root, tip string) {
	t.Helper()
	root = scratchUnderDurable(t)
	runGit(t, root, "init", "-q", "-b", "main")
	writeForkFile(t, filepath.Join(root, "README.md"), "base\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "base")
	return root, runGit(t, root, "rev-parse", "HEAD")
}

func fixtureWriteError(f refusalLoopFixture, change func(*store.Tx) error) error {
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(context.Background(), change)
}
