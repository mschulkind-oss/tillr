package main

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/scopelock"
)

// scopeLockDir answers the cooperative scope-lock directory: --scope-lock-dir when given,
// else <git-common-dir>/tillr-scope-locks, so sibling worktrees of one repository share it.
func scopeLockDir(ctx context.Context, root, flagDir string) (string, error) {
	if flagDir != "" {
		return filepath.Abs(flagDir)
	}
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return "", fmt.Errorf("finding the git common directory of %s for the scope locks: %w", root, err)
	}
	return filepath.Join(strings.TrimSpace(string(out)), scopelock.DirName), nil
}
