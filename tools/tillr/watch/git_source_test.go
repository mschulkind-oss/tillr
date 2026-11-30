package watch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func gitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "GIT_") {
			env = append(env, e)
		}
	}
	cmd.Env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func gitPass(s *GitSource, restored SourceCursor, has bool) ([]Observation, SourceCursor) {
	s.BeginPass(restored, has, time.Now())
	obs, cur, _, _ := s.ReadWindow(context.Background(), 0, []string{"ref.updated"})
	return obs, cur
}

func TestGitSourceReportsMovedRefsAndResumesFromPersistedSnapshot(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repo, "init", "-q", "-b", "main")
	gitTest(t, repo, "commit", "-q", "--allow-empty", "-m", "one")
	src, err := NewGitSource("", map[string]any{"repo": repo})
	if err != nil {
		t.Fatal(err)
	}
	if obs, cur := gitPass(src, SourceCursor{}, false); len(obs) != 0 || cur.Seq != 0 {
		t.Fatalf("baseline = %v %+v, want nothing", obs, cur)
	}
	gitTest(t, repo, "commit", "-q", "--allow-empty", "-m", "two")
	gitTest(t, repo, "branch", "topic")
	obs, cur := gitPass(src, SourceCursor{}, false)
	if len(obs) != 2 || cur.Seq != 2 {
		t.Fatalf("observations = %+v cursor=%+v, want main updated and topic created", obs, cur)
	}
	if obs[0].Fields["ref"] != "refs/heads/main" || obs[0].Fields["old_oid"] == "" || obs[1].Fields["created"] != true {
		t.Fatalf("fields = %+v", obs)
	}
	// A new process resumes from the persisted snapshot and reports the move
	// that happened while nobody watched.
	gitTest(t, repo, "branch", "-D", "topic")
	again, err := NewGitSource("", map[string]any{"repo": repo})
	if err != nil {
		t.Fatal(err)
	}
	obs, cur2 := gitPass(again, cur, true)
	if len(obs) != 1 || obs[0].Seq != 3 || obs[0].Fields["deleted"] != true || cur2.Seq != 3 {
		t.Fatalf("observations = %+v cursor=%+v, want only the topic deletion at seq 3", obs, cur2)
	}
}

func TestGitSourceWatchTargetsNameRefsHeadAndPackedRefs(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, repo, "init", "-q", "-b", "main")
	src, _ := NewGitSource("", map[string]any{"repo": repo})
	targets, _ := src.WatchTargets()
	joined := strings.Join(targets, "\n")
	for _, want := range []string{"/.git/HEAD", "/.git/packed-refs", "/.git/refs/heads/"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("targets %v lack %s", targets, want)
		}
	}
}

func TestGitSourceMissingRepositoryIsNotReady(t *testing.T) {
	src, _ := NewGitSource("", map[string]any{"repo": filepath.Join(t.TempDir(), "absent")})
	gitPass(src, SourceCursor{}, false)
	if msg := src.NotReady(); !strings.HasPrefix(msg, "source not ready: ") {
		t.Fatalf("NotReady = %q", msg)
	}
}
