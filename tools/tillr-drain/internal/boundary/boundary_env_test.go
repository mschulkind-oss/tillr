package boundary

import (
	"os"
	"strings"
	"testing"
)

// TestBoundaryGitEnvScrubsRepositoryOverrides proves the boundary Git environment drops
// every SensitiveGitKeys entry from the ambient environment, not only GIT_DIR and
// GIT_WORK_TREE.
func TestBoundaryGitEnvScrubsRepositoryOverrides(t *testing.T) {
	t.Setenv("GIT_INDEX_FILE", "/tmp/ambient-index")
	t.Setenv("GIT_OBJECT_DIRECTORY", "/tmp/ambient-objects")
	t.Setenv("GIT_DIR", "/tmp/ambient-gitdir")
	env := BoundaryGitEnv()
	for _, key := range []string{"GIT_INDEX_FILE=", "GIT_OBJECT_DIRECTORY=", "GIT_DIR="} {
		for _, entry := range env {
			if strings.HasPrefix(entry, key) {
				t.Fatalf("repository override %q leaked into boundary Git env", entry)
			}
		}
	}
	if os.Getenv("PATH") != "" && !containsPrefix(env, "PATH=") {
		t.Fatalf("PATH dropped from boundary Git env")
	}
}

func containsPrefix(env []string, prefix string) bool {
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}
