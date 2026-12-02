package joinmerge

import (
	"context"
	"path/filepath"
	"testing"
)

func TestReplayRangeCarriesCommitsOntoAMovedBaseOrNamesTheConflict(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	gitTest(t, repo, "init", "-q", "-b", "main")
	gitTest(t, repo, "config", "user.name", "Replay Test")
	gitTest(t, repo, "config", "user.email", "replay@example.invalid")
	writeTestFile(t, filepath.Join(repo, "base.txt"), "base\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "base")
	base := gitTest(t, repo, "rev-parse", "HEAD")
	writeTestFile(t, filepath.Join(repo, "piece.txt"), "piece\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "piece one")
	writeTestFile(t, filepath.Join(repo, "other.txt"), "other\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "piece two")
	head := gitTest(t, repo, "rev-parse", "HEAD")
	gitTest(t, repo, "checkout", "-q", "-b", "trunk", base)
	writeTestFile(t, filepath.Join(repo, "trunk.txt"), "trunk\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "trunk")
	moved := gitTest(t, repo, "rev-parse", "HEAD")

	ctx := context.Background()
	got, conflict, err := ReplayRange(ctx, repo, base, head, moved)
	if err != nil || len(conflict) != 0 {
		t.Fatalf("clean replay: %v %v", conflict, err)
	}
	if again, _, _ := ReplayRange(ctx, repo, base, head, moved); again != got {
		t.Fatalf("replay is not deterministic: %s then %s", got, again)
	}
	if parent := gitTest(t, repo, "rev-parse", got+"~2"); parent != moved {
		t.Fatalf("replayed two commits onto %s, want %s", parent, moved)
	}
	if subject := gitTest(t, repo, "log", "-1", "--format=%s", got); subject != "piece two" {
		t.Fatalf("replayed subject %q", subject)
	}
	for _, path := range []string{"piece.txt", "other.txt", "trunk.txt"} {
		gitTest(t, repo, "cat-file", "-e", got+":"+path)
	}

	writeTestFile(t, filepath.Join(repo, "piece.txt"), "the trunk's own\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "trunk writes the piece")
	clash := gitTest(t, repo, "rev-parse", "HEAD")
	got, conflict, err = ReplayRange(ctx, repo, base, head, clash)
	if err != nil || got != "" || len(conflict) != 1 || conflict[0] != "piece.txt" {
		t.Fatalf("conflicting replay = %q %v %v, want piece.txt", got, conflict, err)
	}
}
