package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestLaneStagerGitIgnoresAmbientGitRepositoryOverrides pins the Git profile on the lane
// stager's git helper: an ambient GIT_DIR pointing at nowhere must not redirect a lane
// worktree's git commands, because the drain strips SensitiveGitKeys from its children.
func TestLaneStagerGitIgnoresAmbientGitRepositoryOverrides(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	laneRoot := filepath.Join(root, "lane")
	worktree := filepath.Join(laneRoot, "worktree")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", append([]string{"-C", worktree}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	t.Setenv("GIT_DIR", filepath.Join(root, "nowhere", ".git"))

	s := &LaneStager{LaneRoot: laneRoot}
	out, err := s.git(context.Background(), worktree, "cat-file", "-t", "HEAD")
	if err != nil {
		t.Fatalf("lane git ran against ambient GIT_DIR: %v", err)
	}
	if strings.TrimSpace(out) != "commit" {
		t.Fatalf("cat-file -t HEAD = %q, want commit", out)
	}
}

// TestChildSpecOverridesAmbientGitCeiling pins the drain child profile: the lane git
// ceiling replaces any ambient GIT_CEILING_DIRECTORIES, and unrelated keys survive.
func TestChildSpecOverridesAmbientGitCeiling(t *testing.T) {
	laneRoot := filepath.Join(t.TempDir(), "lanes")
	env := childSpec([]string{"GIT_CEILING_DIRECTORIES=/ambient", "KEEP=1"}, laneRoot).Build()
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "/ambient") {
		t.Fatalf("ambient GIT_CEILING_DIRECTORIES leaked: %q", env)
	}
	if !strings.Contains(joined, "GIT_CEILING_DIRECTORIES="+filepath.Dir(laneRoot)) {
		t.Fatalf("lane ceiling missing: %q", env)
	}
	if !strings.Contains(joined, "KEEP=1") {
		t.Fatalf("unrelated key dropped: %q", env)
	}
}
