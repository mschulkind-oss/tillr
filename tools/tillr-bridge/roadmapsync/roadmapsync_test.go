package roadmapsync

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanInsertBulletsAndDeduplication(t *testing.T) {
	t.Parallel()

	doc := "# Roadmap\n\n## Next\n\n- Existing item (ref-0)\n"
	entries := []Entry{
		{Title: "[TILLR-123] Existing item", Ref: "ref-dup"},
		{Title: "YOLO-JAIL-45: Add headless watcher", Ref: "https://example.test/1", Notes: "pilot"},
		{Title: "Add headless watcher", Ref: "dup-in-batch"},
	}

	res, err := PlanInsert(doc, "## Next", entries)
	if err != nil {
		t.Fatalf("PlanInsert: %v", err)
	}
	if !res.Changed {
		t.Fatal("expected Changed=true")
	}
	if len(res.Inserted) != 1 || len(res.SkippedDuplicates) != 2 {
		t.Fatalf("unexpected counts inserted=%d skipped=%d", len(res.Inserted), len(res.SkippedDuplicates))
	}
	if strings.Contains(res.Updated, "YOLO-JAIL-45") || strings.Contains(res.Updated, "TILLR-123") {
		t.Fatalf("tracker ID leaked into roadmap:\n%s", res.Updated)
	}
	if !strings.Contains(res.Updated, "- Add headless watcher (https://example.test/1) — pilot") {
		t.Fatalf("missing formatted bullet:\n%s", res.Updated)
	}
}

func TestPlanInsertTable(t *testing.T) {
	t.Parallel()

	doc := "# Roadmap\n\n## Next\n\n| Item | Ref | Notes |\n| --- | --- | --- |\n| First | a | b |\n\n## Later\n"
	res, err := PlanInsert(doc, "## Next", []Entry{{Title: "TILLR-99 Second item", Ref: "c", Notes: "d"}})
	if err != nil {
		t.Fatalf("PlanInsert: %v", err)
	}
	if !strings.Contains(res.Updated, "| First | a | b |\n| Second item | c | d |\n\n## Later") {
		t.Fatalf("unexpected table update:\n%s", res.Updated)
	}
}

func TestPlanInsertHeadingErrors(t *testing.T) {
	t.Parallel()

	if _, err := PlanInsert("# Roadmap\n\n## Next\n", "", []Entry{{Title: "x"}}); err == nil {
		t.Fatal("expected error when heading is empty")
	}
	if _, err := PlanInsert("# Roadmap\n", "## Next", []Entry{{Title: "x"}}); err == nil {
		t.Fatal("expected error when heading is missing")
	}
	if _, err := PlanInsert("# Roadmap\n\n## Next\n\n## Next\n", "## Next", []Entry{{Title: "x"}}); err == nil {
		t.Fatal("expected error when heading is ambiguous")
	}
}

func setupTestRepo(t *testing.T) (bareDir, workDir string) {
	t.Helper()
	tmp := t.TempDir()
	bareDir = filepath.Join(tmp, "bare.git")
	workDir = filepath.Join(tmp, "work")

	mustGit(t, tmp, "init", "--bare", "--initial-branch=main", bareDir)
	mustGit(t, tmp, "clone", bareDir, workDir)
	mustGit(t, workDir, "config", "user.name", "Test User")
	mustGit(t, workDir, "config", "user.email", "test@example.com")

	roadmap := filepath.Join(workDir, "docs", "roadmap.md")
	if err := os.MkdirAll(filepath.Dir(roadmap), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roadmap, []byte("# Roadmap\n\n## Next\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, workDir, "add", "docs/roadmap.md")
	mustGit(t, workDir, "commit", "-m", "init roadmap")
	mustGit(t, workDir, "push", "-u", "origin", "main")
	return bareDir, workDir
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return string(out)
}

func TestRunnerSyncOnceIsolatesDirtyCheckoutAndPushes(t *testing.T) {
	t.Parallel()

	bareDir, workDir := setupTestRepo(t)
	// Dirty the primary checkout to prove SyncOnce never touches or fails on it.
	if err := os.WriteFile(filepath.Join(workDir, "dirty.txt"), []byte("uncommitted"), 0o644); err != nil {
		t.Fatal(err)
	}

	wtDir := filepath.Join(t.TempDir(), "sync-wt")
	runner, err := NewRunner(Config{
		RepoDir:       workDir,
		RoadmapPath:   "docs/roadmap.md",
		TargetHeading: "## Next",
		WorktreeDir:   wtDir,
		AuthorName:    "Sync Bot",
		AuthorEmail:   "sync@example.com",
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	res, err := runner.SyncOnce(context.Background(), []Entry{{Title: "TILLR-50 Add sync runner"}})
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if !res.Changed || res.Inserted != 1 || res.Attempts != 1 || res.CommittedSHA == "" {
		t.Fatalf("unexpected SyncResult: %+v", res)
	}

	// Verify bare remote has the new commit.
	logOut := mustGit(t, bareDir, "show", "main:docs/roadmap.md")
	if !strings.Contains(logOut, "- Add sync runner") {
		t.Fatalf("remote roadmap missing inserted item:\n%s", logOut)
	}
	// Verify dirty file in primary checkout is untouched.
	if _, err := os.Stat(filepath.Join(workDir, "dirty.txt")); err != nil {
		t.Fatalf("dirty.txt should still exist: %v", err)
	}
}

func TestRunnerCheckFailureAbortsWithoutPushing(t *testing.T) {
	t.Parallel()

	bareDir, workDir := setupTestRepo(t)
	beforeSHA := strings.TrimSpace(mustGit(t, bareDir, "rev-parse", "main"))

	runner, err := NewRunner(Config{
		RepoDir:       workDir,
		RoadmapPath:   "docs/roadmap.md",
		TargetHeading: "## Next",
		WorktreeDir:   filepath.Join(t.TempDir(), "sync-wt"),
		CheckCmd:      []string{"sh", "-c", "exit 2"},
		AuthorName:    "Sync Bot",
		AuthorEmail:   "sync@example.com",
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	if _, err := runner.SyncOnce(context.Background(), []Entry{{Title: "Should not land"}}); err == nil {
		t.Fatal("expected CheckCmd failure")
	}

	afterSHA := strings.TrimSpace(mustGit(t, bareDir, "rev-parse", "main"))
	if afterSHA != beforeSHA {
		t.Fatalf("remote advanced despite check failure: before=%s after=%s", beforeSHA, afterSHA)
	}
}

func TestRunnerRebasesAndRechecksOnConcurrentPush(t *testing.T) {
	t.Parallel()

	bareDir, workDir := setupTestRepo(t)

	// Simulate a concurrent push from another clone BEFORE runner pushes, by
	// having CheckCmd (on first run) push an unrelated file to bareDir!
	otherDir := filepath.Join(t.TempDir(), "other")
	mustGit(t, filepath.Dir(otherDir), "clone", bareDir, otherDir)
	mustGit(t, otherDir, "config", "user.name", "Other")
	mustGit(t, otherDir, "config", "user.email", "other@example.com")

	markerFile := filepath.Join(t.TempDir(), "check-count.txt")
	checkScript := `
if [ ! -f "` + markerFile + `" ]; then
  touch "` + markerFile + `"
  cd "` + otherDir + `"
  echo "concurrent" > other.txt
  git add other.txt
  git commit -m "concurrent push"
  git push origin main
fi
`
	runner, err := NewRunner(Config{
		RepoDir:       workDir,
		RoadmapPath:   "docs/roadmap.md",
		TargetHeading: "## Next",
		WorktreeDir:   filepath.Join(t.TempDir(), "sync-wt"),
		CheckCmd:      []string{"sh", "-c", checkScript},
		AuthorName:    "Sync Bot",
		AuthorEmail:   "sync@example.com",
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	res, err := runner.SyncOnce(context.Background(), []Entry{{Title: "Rebased item"}})
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	if res.Attempts != 2 {
		t.Fatalf("expected 2 push attempts (1 race + 1 rebase retry), got %d", res.Attempts)
	}
	if _, err := os.Stat(markerFile); err != nil {
		t.Fatalf("expected check script to run: %v", err)
	}
	content := mustGit(t, bareDir, "show", "main:docs/roadmap.md")
	if !strings.Contains(content, "- Rebased item") {
		t.Fatalf("missing rebased item on remote:\n%s", content)
	}
}
