package docintake

import (
	"context"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"os/exec"
	"path/filepath"
	"strings"
)

// RunCandidateCheck runs a kind's declared candidate_check argv.
// Exit 0 returns "", nil. Exit 1 returns a candidate refusal detail (never empty).
// Exit >= 2 or exec failures return an error (machinery fault).
func RunCandidateCheck(ctx context.Context, root, storePath, itemID, runID, worktree, baseSHA, headSHA string, argv []string) (string, error) {
	if len(argv) == 0 {
		return "", nil
	}
	prog := argv[0]
	if !filepath.IsAbs(prog) && (strings.Contains(prog, "/") || strings.Contains(prog, "\\")) && root != "" {
		prog = filepath.Join(root, prog)
	}
	args := append(append([]string(nil), argv[1:]...),
		"--item", itemID,
		"--run", runID,
		"--store", storePath,
		"--root", root,
		"--worktree", worktree,
		"--base-sha", baseSHA,
		"--head-sha", headSHA,
	)
	cmd := exec.CommandContext(ctx, prog, args...)
	if root != "" {
		cmd.Dir = root
	}
	subprocenv.WorkerIsolated(nil).Apply(cmd)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return "", nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = fmt.Sprintf("candidate-check: %s exited 1", argv[0])
		} else if !strings.Contains(detail, ":") {
			detail = "candidate-check: " + detail
		}
		return detail, nil
	}
	msg := strings.TrimSpace(string(out))
	if msg != "" {
		return "", fmt.Errorf("candidate_check %s: %w: %s", argv[0], err, msg)
	}
	return "", fmt.Errorf("candidate_check %s: %w", argv[0], err)
}
