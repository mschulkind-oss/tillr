package run_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func runGitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestReadOnlyStepRefusesCommitAndWorktreeWrite(t *testing.T) {
	if !run.CanUseReadOnlyMountNS() {
		// The read-only view is a private mount namespace; a process under
		// tillr-gate's Landlock sandbox (or without unprivileged CLONE_NEWNS) cannot
		// change mount topology, and the guard falls back to the symlink view.
		t.Skip("unprivileged CLONE_NEWNS read-only mounts not permitted in this environment")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	base := scratch(t)
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}

	repo := filepath.Join(base, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, repo, "add", "README.md")
	runGitIn(t, repo, "commit", "-m", "initial")

	tillrDir := filepath.Join(repo, ".tillr")
	if err := os.MkdirAll(tillrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.InitFixture(ctx, filepath.Join(tillrDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	laneRoot := filepath.Join(tillrDir, "lanes")
	laneID := "item-ro"
	laneDir := filepath.Join(laneRoot, laneID)
	worktree := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, repo, "worktree", "add", "-b", "tillr/"+laneID, worktree, "main")
	baseHead := runGitIn(t, worktree, "rev-parse", "HEAD")

	// Stage read_only access for a non-triage seat ("scout", step "classify").
	if err := os.WriteFile(filepath.Join(laneDir, run.AccessFile), []byte(run.AccessReadOnly+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	roScript := filepath.Join(base, "ro-step.sh")
	scriptBody := `#!/bin/sh
set -u
git status --porcelain >/dev/null || { echo "git status failed"; exit 10; }

# 1. Direct file write in the lane worktree must be refused.
if (echo "forbidden" > forbidden.txt) 2>"$YOLO_DURABLE_DIR/write.err"; then
    echo "write_succeeded=1"
else
    echo "write_succeeded=0"
fi

# 2. File-mutating command targeting the lane worktree must be refused.
printf 'src\n' > "$YOLO_DURABLE_DIR/src.txt"
if cp "$YOLO_DURABLE_DIR/src.txt" copied.txt 2>"$YOLO_DURABLE_DIR/cp.err"; then
    echo "cp_succeeded=1"
else
    echo "cp_succeeded=0"
fi

# 3. git commit in the lane worktree must be refused with a message naming the read-only step.
if git commit --allow-empty -m "forbidden commit" 2>"$YOLO_DURABLE_DIR/commit.err"; then
    echo "commit_succeeded=1"
else
    echo "commit_succeeded=0"
fi

# 4. The step can still write its answer to TILLR_OUTPUTS_DIR.
mkdir -p "$TILLR_OUTPUTS_DIR"
printf 'answered\n' > "$TILLR_OUTPUTS_DIR/answer.txt"
`
	if err := os.WriteFile(roScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	roReq := run.Request{
		RunID:      "run-ro-1",
		ItemID:     laneID,
		NodeID:     "classify",
		Seat:       "scout",
		LaneID:     laneID,
		Backend:    "pi",
		Command:    []string{roScript},
		WorkingDir: "worktree",
	}
	roEnv, err := run.Exec(ctx, s, roReq, run.ExecOptions{LaneRoot: laneRoot, Now: now})
	if err != nil {
		t.Fatalf("read_only run.Exec: %v", err)
	}
	if rec := recordOf(t, roEnv); rec.ExitCode == nil || *rec.ExitCode != 0 {
		t.Fatalf("read_only run exit = %v, want 0", rec.ExitCode)
	}

	roLog, err := os.ReadFile(filepath.Join(laneDir, "run-ro-1.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(roLog), "write_succeeded=0") {
		t.Fatalf("expected direct file write in read_only worktree to be refused; log:\n%s", roLog)
	}
	if !strings.Contains(string(roLog), "cp_succeeded=0") {
		t.Fatalf("expected cp into read_only worktree to be refused; log:\n%s", roLog)
	}
	if !strings.Contains(string(roLog), "commit_succeeded=0") {
		t.Fatalf("expected git commit in read_only worktree to be refused; log:\n%s", roLog)
	}

	roScratch := run.DurableDir(laneDir, "run-ro-1")
	commitErr, err := os.ReadFile(filepath.Join(roScratch, "commit.err"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(commitErr), "classify") || !strings.Contains(string(commitErr), "read_only") {
		t.Fatalf("git commit refusal = %q, want message naming read-only step %q and %q", string(commitErr), "classify", "read_only")
	}

	if headAfterRO := runGitIn(t, worktree, "rev-parse", "HEAD"); headAfterRO != baseHead {
		t.Fatalf("lane HEAD changed during read_only step: got %s, want %s", headAfterRO, baseHead)
	}
	if dirty := runGitIn(t, worktree, "status", "--porcelain", "--untracked-files=all"); dirty != "" {
		t.Fatalf("lane worktree not clean after read_only step: %q", dirty)
	}
	answer, err := os.ReadFile(filepath.Join(tillrDir, "loop", "run-ro-1", "artifacts", "answer.txt"))
	if err != nil || strings.TrimSpace(string(answer)) != "answered" {
		t.Fatalf("read_only step output missing or wrong: %q, err=%v", string(answer), err)
	}

	// Stage write access on the same lane and verify it still commits.
	if err := os.WriteFile(filepath.Join(laneDir, run.AccessFile), []byte(run.AccessWrite+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeScript := filepath.Join(base, "write-step.sh")
	writeBody := `#!/bin/sh
set -eu
printf 'built\n' > built.txt
git add built.txt
git -c user.name=test -c user.email=test@example.com commit -m "write step commit"
`
	if err := os.WriteFile(writeScript, []byte(writeBody), 0o755); err != nil {
		t.Fatal(err)
	}
	writeReq := run.Request{
		RunID:      "run-write-1",
		ItemID:     laneID,
		NodeID:     "build",
		Seat:       "build",
		LaneID:     laneID,
		Backend:    "pi",
		Command:    []string{writeScript},
		WorkingDir: "worktree",
	}
	writeEnv, err := run.Exec(ctx, s, writeReq, run.ExecOptions{LaneRoot: laneRoot, Now: now.Add(time.Minute)})
	if err != nil {
		t.Fatalf("write run.Exec: %v", err)
	}
	if rec := recordOf(t, writeEnv); rec.ExitCode == nil || *rec.ExitCode != 0 {
		writeLog, _ := os.ReadFile(filepath.Join(laneDir, "run-write-1.log"))
		t.Fatalf("write run exit = %v, want 0; log:\n%s", rec.ExitCode, writeLog)
	}
	headAfterWrite := runGitIn(t, worktree, "rev-parse", "HEAD")
	if headAfterWrite == baseHead {
		t.Fatalf("expected write step on same lane to advance HEAD from %s", baseHead)
	}
	if dirty := runGitIn(t, worktree, "status", "--porcelain", "--untracked-files=all"); dirty != "" {
		t.Fatalf("lane worktree not clean after write step commit: %q", dirty)
	}
}
