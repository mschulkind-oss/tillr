package roadmapsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DefaultMaxRebaseRetries is the default number of rebase-and-retry attempts after a push race.
const DefaultMaxRebaseRetries = 3

// Config configures a Runner.
type Config struct {
	RepoDir          string
	Remote           string
	Branch           string
	RoadmapPath      string
	TargetHeading    string
	WorktreeDir      string
	CheckCmd         []string
	MaxRebaseRetries int
	AuthorName       string
	AuthorEmail      string
	CommitMessage    string
}

// SyncResult describes the outcome of one SyncOnce call.
type SyncResult struct {
	Changed      bool   `json:"changed"`
	CommittedSHA string `json:"committed_sha,omitempty"`
	Inserted     int    `json:"inserted"`
	Skipped      int    `json:"skipped"`
	Attempts     int    `json:"attempts"`
}

// Runner applies roadmap updates inside an isolated git worktree so a dirty
// primary checkout is never touched.
type Runner struct {
	cfg Config
}

// NewRunner creates a Runner with defaults filled in.
func NewRunner(cfg Config) (*Runner, error) {
	if strings.TrimSpace(cfg.RepoDir) == "" {
		return nil, errors.New("roadmapsync: RepoDir is required")
	}
	if strings.TrimSpace(cfg.RoadmapPath) == "" {
		return nil, errors.New("roadmapsync: RoadmapPath is required")
	}
	if strings.TrimSpace(cfg.TargetHeading) == "" {
		return nil, errors.New("roadmapsync: TargetHeading is required")
	}
	if strings.TrimSpace(cfg.WorktreeDir) == "" {
		return nil, errors.New("roadmapsync: WorktreeDir is required")
	}
	if strings.TrimSpace(cfg.Remote) == "" {
		cfg.Remote = "origin"
	}
	if strings.TrimSpace(cfg.Branch) == "" {
		cfg.Branch = "main"
	}
	if cfg.MaxRebaseRetries <= 0 {
		cfg.MaxRebaseRetries = DefaultMaxRebaseRetries
	}
	if strings.TrimSpace(cfg.CommitMessage) == "" {
		cfg.CommitMessage = "docs(roadmap): sync origin items"
	}
	return &Runner{cfg: cfg}, nil
}

// SyncOnce fetches the target branch, applies PlanInsert in an isolated worktree,
// runs CheckCmd if configured, commits, and pushes with rebase+re-check retry on race.
func (r *Runner) SyncOnce(ctx context.Context, entries []Entry) (SyncResult, error) {
	if _, err := runGit(ctx, r.cfg.RepoDir, "fetch", r.cfg.Remote, r.cfg.Branch); err != nil {
		return SyncResult{}, fmt.Errorf("fetch %s/%s: %w", r.cfg.Remote, r.cfg.Branch, err)
	}

	wtDir := r.cfg.WorktreeDir
	_ = os.RemoveAll(wtDir)
	if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
		return SyncResult{}, fmt.Errorf("prepare worktree parent: %w", err)
	}
	if _, err := runGit(ctx, r.cfg.RepoDir, "worktree", "add", "--detach", wtDir, "FETCH_HEAD"); err != nil {
		return SyncResult{}, fmt.Errorf("create isolated worktree: %w", err)
	}
	defer func() {
		_, _ = runGit(context.Background(), r.cfg.RepoDir, "worktree", "remove", "--force", wtDir)
		_ = os.RemoveAll(wtDir)
	}()

	targetFile := filepath.Join(wtDir, r.cfg.RoadmapPath)
	raw, err := os.ReadFile(targetFile)
	if err != nil {
		return SyncResult{}, fmt.Errorf("read %s: %w", r.cfg.RoadmapPath, err)
	}

	plan, err := PlanInsert(string(raw), r.cfg.TargetHeading, entries)
	if err != nil {
		return SyncResult{}, err
	}
	if !plan.Changed {
		return SyncResult{
			Changed: false,
			Skipped: len(plan.SkippedDuplicates),
		}, nil
	}

	if err := os.WriteFile(targetFile, []byte(plan.Updated), 0o644); err != nil {
		return SyncResult{}, fmt.Errorf("write %s: %w", r.cfg.RoadmapPath, err)
	}

	if err := r.runCheck(ctx, wtDir); err != nil {
		return SyncResult{}, fmt.Errorf("check failed before commit: %w", err)
	}

	if _, err := runGit(ctx, wtDir, "add", r.cfg.RoadmapPath); err != nil {
		return SyncResult{}, fmt.Errorf("git add: %w", err)
	}

	commitArgs := make([]string, 0, 8)
	if r.cfg.AuthorName != "" {
		commitArgs = append(commitArgs, "-c", "user.name="+r.cfg.AuthorName)
	}
	if r.cfg.AuthorEmail != "" {
		commitArgs = append(commitArgs, "-c", "user.email="+r.cfg.AuthorEmail)
	}
	commitArgs = append(commitArgs, "commit", "-m", r.cfg.CommitMessage)
	if _, err := runGit(ctx, wtDir, commitArgs...); err != nil {
		return SyncResult{}, fmt.Errorf("git commit: %w", err)
	}

	targetRef := "HEAD:refs/heads/" + r.cfg.Branch
	maxAttempts := 1 + r.cfg.MaxRebaseRetries
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		_, pushErr := runGit(ctx, wtDir, "push", r.cfg.Remote, targetRef)
		if pushErr == nil {
			sha, err := runGit(ctx, wtDir, "rev-parse", "HEAD")
			if err != nil {
				return SyncResult{}, fmt.Errorf("rev-parse HEAD: %w", err)
			}
			return SyncResult{
				Changed:      true,
				CommittedSHA: strings.TrimSpace(sha),
				Inserted:     len(plan.Inserted),
				Skipped:      len(plan.SkippedDuplicates),
				Attempts:     attempt,
			}, nil
		}

		if attempt == maxAttempts {
			return SyncResult{}, fmt.Errorf("push failed after %d attempts: %w", attempt, pushErr)
		}

		if _, err := runGit(ctx, wtDir, "fetch", r.cfg.Remote, r.cfg.Branch); err != nil {
			return SyncResult{}, fmt.Errorf("fetch for rebase: %w", err)
		}
		if _, err := runGit(ctx, wtDir, "rebase", "FETCH_HEAD"); err != nil {
			_, _ = runGit(ctx, wtDir, "rebase", "--abort")
			return SyncResult{}, fmt.Errorf("rebase onto %s/%s: %w", r.cfg.Remote, r.cfg.Branch, err)
		}
		if err := r.runCheck(ctx, wtDir); err != nil {
			return SyncResult{}, fmt.Errorf("check failed after rebase: %w", err)
		}
	}

	return SyncResult{}, errors.New("roadmapsync: unreachable push loop exit")
}

func (r *Runner) runCheck(ctx context.Context, dir string) error {
	if len(r.cfg.CheckCmd) == 0 {
		return nil
	}
	cmd := exec.CommandContext(ctx, r.cfg.CheckCmd[0], r.cfg.CheckCmd[1:]...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return stdout.String(), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}
