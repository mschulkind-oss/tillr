package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// BacktestGateRequest configures a per-cell tillr-gate evaluation inside a worktree.
type BacktestGateRequest struct {
	Binary      string
	WorktreeDir string
	BaseSHA     string
	HeadSHA     string
	RunID       string
	PathFence   []string
	ReadOnly    bool
	Timeout     time.Duration
}

// BacktestGateResult records the outcome of running `tillr-gate change` and path_fence.
type BacktestGateResult struct {
	Passed          bool     `json:"passed"`
	ExitCode        int      `json:"exit_code"`
	Reason          string   `json:"reason,omitempty"`
	PathFenceOK     bool     `json:"path_fence_ok"`
	FenceViolations []string `json:"fence_violations,omitempty"`
}

// runBacktestTillrGate invokes `tillr-gate change -base <sha> -head <sha> -run <id> -worktree <dir>`
// and checks path_fence rules over `git status --porcelain -uall -z`.
func runBacktestTillrGate(ctx context.Context, req BacktestGateRequest) (BacktestGateResult, error) {
	res := BacktestGateResult{PathFenceOK: true}
	if strings.TrimSpace(req.WorktreeDir) == "" {
		return res, fmt.Errorf("tillr-gate: worktree_dir is required")
	}
	violations, err := checkPathFence(req.WorktreeDir, req.PathFence, req.ReadOnly)
	if err != nil {
		return res, err
	}
	res.PathFenceOK = len(violations) == 0
	res.FenceViolations = violations

	bin := strings.TrimSpace(req.Binary)
	if bin == "" {
		bin = "tillr-gate"
	}
	baseSHA := strings.TrimSpace(req.BaseSHA)
	headSHA := strings.TrimSpace(req.HeadSHA)
	if headSHA == "" {
		if out, err := backtestGit(req.WorktreeDir, "rev-parse", "HEAD"); err == nil {
			headSHA = strings.TrimSpace(string(out))
		} else {
			headSHA = baseSHA
		}
	}
	runID := strings.TrimSpace(req.RunID)
	if runID == "" {
		runID = "backtest-cell"
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	gateCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(gateCtx, bin,
		"change",
		"-base", baseSHA,
		"-head", headSHA,
		"-run", runID,
		"-worktree", req.WorktreeDir,
	)
	cmd.Dir = req.WorktreeDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if gateCtx.Err() == context.DeadlineExceeded {
			res.ExitCode = -1
			res.Passed = false
			res.Reason = "tillr-gate timed out"
			return res, nil
		} else {
			return res, fmt.Errorf("tillr-gate exec: %w", runErr)
		}
	}
	res.ExitCode = exitCode

	switch {
	case gateCtx.Err() == context.DeadlineExceeded:
		res.Passed = false
		res.Reason = "tillr-gate timed out"
	case exitCode != 0:
		res.Passed = false
		res.Reason = summarizeGateFailure(stderr.Bytes(), stdout.Bytes(), fmt.Sprintf("tillr-gate exit code %d", exitCode))
	case !res.PathFenceOK:
		res.Passed = false
		res.Reason = fmt.Sprintf("path_fence violations: %s", strings.Join(violations, ", "))
	default:
		res.Passed = true
	}
	return res, nil
}

// checkPathFence inspects `git status --porcelain -uall -z` in worktree and returns
// any modified or untracked paths that violate readOnly or allowed globs.
func checkPathFence(worktree string, allowed []string, readOnly bool) ([]string, error) {
	paths, err := listWorktreeChangedPaths(worktree)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}
	if readOnly {
		return paths, nil
	}
	if len(allowed) == 0 {
		return nil, nil
	}
	var violations []string
	for _, p := range paths {
		if !matchAnyGlob(allowed, p) {
			violations = append(violations, p)
		}
	}
	return violations, nil
}

func listWorktreeChangedPaths(worktree string) ([]string, error) {
	cmd := exec.Command("git", "-C", worktree, "status", "--porcelain", "-uall", "-z")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git status in %s: %w (%s)", worktree, err, strings.TrimSpace(string(out)))
	}
	if len(out) == 0 {
		return nil, nil
	}
	tokens := bytes.Split(out, []byte{0})
	var paths []string
	for i := 0; i < len(tokens); i++ {
		entry := string(tokens[i])
		if len(entry) < 4 {
			continue
		}
		status := entry[:2]
		path := entry[3:]
		if strings.ContainsAny(status, "RC") && i+1 < len(tokens) {
			i++
			dest := string(tokens[i])
			if dest != "" {
				path = dest
			}
		}
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

func summarizeGateFailure(stderr, stdout []byte, fallback string) string {
	for _, raw := range [][]byte{stderr, stdout} {
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if line != "" {
				if len(line) > 240 {
					return line[:240]
				}
				return line
			}
		}
	}
	return fallback
}
