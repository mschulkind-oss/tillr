package run_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A resumed read-only review session writes its JSON verdict to the current run's artifacts
// directory, not the prior run's. The lane root is reached through a symlink and the current
// run's output directory does not exist yet, which is the case the mount carve-out used to
// skip. The prior run's artifacts directory stays read-only.
func TestResumedReadOnlyReviewWritesCurrentVerdictWithoutEROFS(t *testing.T) {
	// Without a private mount namespace the run still goes through the userspace fallback:
	// the current verdict write must succeed; only the kernel refusal of the prior write needs
	// the namespace, so that assertion is conditional.
	mountNS := run.CanUseReadOnlyMountNS()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	base := scratch(t)
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(real, "repo")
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

	// The lane root is reached through a symlink to the real repository.
	link := filepath.Join(real, "repo-link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	laneID := "item-rv"
	laneDir := filepath.Join(tillrDir, "lanes", laneID)
	worktree := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, repo, "worktree", "add", "-b", "tillr/"+laneID, worktree, "main")
	if err := os.WriteFile(filepath.Join(laneDir, run.AccessFile), []byte(run.AccessReadOnly+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, run.SessionIDFile), []byte("00000000-0000-4000-8000-000000000001\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The prior run's artifacts directory exists and is read-only inside .tillr.
	priorOut := filepath.Join(tillrDir, "loop", "run-review-prior", "artifacts")
	if err := os.MkdirAll(priorOut, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(priorOut, "verdict"), []byte(`{"verdict":"changes"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	currentOut := filepath.Join(tillrDir, "loop", "run-review-r2", "artifacts")

	script := filepath.Join(real, "review-step.sh")
	// With a private mount namespace the prior directory is read-only to the kernel, so a raw
	// redirect must fail with EROFS. Without one the redirect would succeed, so the fallback
	// routes the same write through the lane's cp shim, which refuses protected shared state.
	priorWrite := `if (printf '{"verdict":"stale"}\n' > "` + priorOut + `/verdict") 2>/dev/null; then
    echo "prior_write=1"
else
    echo "prior_write=0"
fi
`
	if !mountNS {
		priorWrite = `printf '{"verdict":"stale"}\n' > "$TILLR_OUTPUTS_DIR/stale.json" || exit 12
if cp "$TILLR_OUTPUTS_DIR/stale.json" "` + priorOut + `/verdict" 2>/dev/null; then
    echo "prior_write=1"
else
    echo "prior_write=0"
fi
`
	}
	body := `#!/bin/sh
set -u
cp "$TILLR_RESUME_PROMPT_FILE" "$TILLR_OUTPUTS_DIR/resume-prompt.txt" || { echo "prompt copy failed"; exit 10; }
mkdir -p "$TILLR_OUTPUTS_DIR"
printf '{"verdict":"approve"}\n' > "$TILLR_OUTPUTS_DIR/verdict" || { echo "current_write=failed"; exit 11; }
` + priorWrite
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	req := run.Request{
		RunID:        "run-review-r2",
		ItemID:       laneID,
		NodeID:       "judge",
		Seat:         "review",
		LaneID:       laneID,
		Backend:      "pi",
		Access:       run.AccessReadOnly,
		Command:      []string{script},
		WorkingDir:   "worktree",
		SessionTurn:  true,
		ResumePrompt: "Continue the review from run run-review-prior. Inspect the current checkout only.",
	}
	env, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: filepath.Join(link, ".tillr", "lanes"), Now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("resumed read-only run.Exec: %v", err)
	}
	if rec := recordOf(t, env); rec.ExitCode == nil || *rec.ExitCode != 0 {
		logBody, _ := os.ReadFile(filepath.Join(laneDir, "run-review-r2.log"))
		t.Fatalf("resumed run exit = %v, want 0; log:\n%s", rec.ExitCode, logBody)
	}

	raw, err := os.ReadFile(filepath.Join(currentOut, "verdict"))
	if err != nil {
		t.Fatalf("current run verdict not written: %v", err)
	}
	var verdict map[string]string
	if err := json.Unmarshal(raw, &verdict); err != nil || verdict["verdict"] != "approve" {
		t.Fatalf("current run verdict = %q, want a valid approve JSON (err %v)", raw, err)
	}
	prior, err := os.ReadFile(filepath.Join(priorOut, "verdict"))
	if err != nil {
		t.Fatal(err)
	}
	if string(prior) != `{"verdict":"changes"}`+"\n" {
		t.Fatalf("prior run verdict was overwritten: %q", prior)
	}
	prompt, err := os.ReadFile(filepath.Join(currentOut, "resume-prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// The prompt names the lane-root path the run saw, which goes through the symlink.
	if !strings.Contains(string(prompt), filepath.Join(".tillr", "loop", "run-review-r2", "artifacts")) || strings.Contains(string(prompt), "make only the newly requested change") {
		t.Fatalf("resumed prompt does not name the current outputs dir or carries writer wording:\n%s", prompt)
	}
	logBody, err := os.ReadFile(filepath.Join(laneDir, "run-review-r2.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logBody), "prior_write=0") {
		t.Fatalf("prior run's artifacts directory was writable from a resumed read-only run; log:\n%s", logBody)
	}
}

func TestValidatorRepairResumePromptOmitsConflictingOutputsDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	base := scratch(t)
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(real, "repo")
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

	laneID := "item-repair"
	laneDir := filepath.Join(tillrDir, "lanes", laneID)
	worktree := filepath.Join(laneDir, "worktree")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitIn(t, repo, "worktree", "add", "-b", "tillr/"+laneID, worktree, "main")
	if err := os.WriteFile(filepath.Join(laneDir, run.AccessFile), []byte(run.AccessReadOnly+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, run.SessionIDFile), []byte("00000000-0000-4000-8000-000000000002\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	scratchVerdict := filepath.Join(tillrDir, "lanes", laneID, "scratch", "eval.output")
	script := filepath.Join(real, "repair-step.sh")
	body := "#!/bin/sh\nset -u\ncp \"$TILLR_RESUME_PROMPT_FILE\" \"$TILLR_OUTPUTS_DIR/resume-prompt.txt\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	req := run.Request{
		RunID:        "run-repair-r2",
		ItemID:       laneID,
		NodeID:       "judge",
		Seat:         "review",
		LaneID:       laneID,
		Backend:      "pi",
		Access:       run.AccessReadOnly,
		Command:      []string{script},
		WorkingDir:   "worktree",
		Resume:       true,
		ResumePrompt: "Your verdict file " + scratchVerdict + " was refused by the validator:\n\nmissing field\n\nFix the verdict file and rewrite " + scratchVerdict + ", then return RESULT: done. Do not edit, stage, or commit anything in the worktree.",
	}
	env, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: filepath.Join(tillrDir, "lanes"), Now: time.Date(2026, 12, 31, 21, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("validator repair run.Exec: %v", err)
	}
	if rec := recordOf(t, env); rec.ExitCode == nil || *rec.ExitCode != 0 {
		logBody, _ := os.ReadFile(filepath.Join(laneDir, "run-repair-r2.log"))
		t.Fatalf("repair run exit = %v, want 0; log:\n%s", rec.ExitCode, logBody)
	}

	prompt, err := os.ReadFile(filepath.Join(tillrDir, "loop", "run-repair-r2", "artifacts", "resume-prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(prompt), "TILLR_OUTPUTS_DIR") {
		t.Fatalf("validator repair resume prompt must not append conflicting TILLR_OUTPUTS_DIR notice:\n%s", prompt)
	}
	if !strings.Contains(string(prompt), "rewrite "+scratchVerdict) {
		t.Fatalf("validator repair resume prompt missing target path:\n%s", prompt)
	}
}
