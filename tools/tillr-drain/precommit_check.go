package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var precommitGoTestAllPattern = regexp.MustCompile(`(^|[^A-Za-z0-9_])go\s+test\b[^\n]*\./\.\.\.`)

// precommitHookWarning inspects <root>/.git/hooks/pre-commit and returns a
// warning line when the hook appears to invoke `go test ./...` without
// guarding on TILLR_SHIM_DIR. Missing, unreadable, guarded, or non-matching
// hooks return "".
func precommitHookWarning(root string) string {
	hookPath := filepath.Join(root, ".git", "hooks", "pre-commit")
	data, err := os.ReadFile(hookPath)
	if err != nil {
		return ""
	}
	var hasGoTestAll, hasShimGuard bool
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(line, "TILLR_SHIM_DIR") {
			hasShimGuard = true
		}
		if precommitGoTestAllPattern.MatchString(line) {
			hasGoTestAll = true
		}
	}
	if !hasGoTestAll || hasShimGuard {
		return ""
	}
	return fmt.Sprintf("loop: warning: %s invokes `go test ./...` without guarding on TILLR_SHIM_DIR; lane commits will deadlock under tillr-shim (guard on TILLR_SHIM_DIR to skip whole-suite tests under tillr-shim)", hookPath)
}
