// Package userenv is the one child-environment contract that the go-affected runner and the
// shard runner share for user-space test processes: private scratch, a private git
// configuration, a fixed time zone, and no inherited git repository selection.
package userenv

import (
	"os"
	"path/filepath"
	"strings"
)

// GitSelectionVars are the git variables that pick a repository, index, or object store.
// A child process inherits none of them, so it cannot be steered into the caller's repository.
var GitSelectionVars = []string{
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_INDEX_FILE",
	"GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
}

// GitConfigOverrideVars are the git variables that inject or redirect configuration
// outside GIT_CONFIG_GLOBAL. A child process inherits none of them, so its private
// gitconfig is the sole configuration source.
var GitConfigOverrideVars = []string{
	"GIT_CONFIG",
	"GIT_CONFIG_PARAMETERS",
	"GIT_CONFIG_COUNT",
	"GIT_CONFIG_SYSTEM",
}

// Apply writes the contract into env for one invocation whose private scratch is scratch:
// TMPDIR, GOTMPDIR and YOLO_DURABLE_DIR live under scratch, GIT_CONFIG_NOSYSTEM is 1,
// GIT_CONFIG_GLOBAL is scratch/gitconfig (the caller writes that file), GIT_CEILING_DIRECTORIES
// contains scratch, TZ is UTC, and inherited git selection and config-override variables
// are removed.
// It returns the absolute GOTMPDIR it created.
func Apply(env map[string]string, scratch string) string {
	absScratch, err := filepath.Abs(scratch)
	if err != nil {
		absScratch = scratch
	}
	gotmp := filepath.Join(absScratch, "gotmp")
	_ = os.MkdirAll(gotmp, 0o755)
	xdgConfig := filepath.Join(absScratch, "xdg-config")
	_ = os.MkdirAll(xdgConfig, 0o755)
	notifyDir := filepath.Join(absScratch, "n")
	_ = os.MkdirAll(notifyDir, 0o700)
	env["TMPDIR"] = absScratch
	env["GOTMPDIR"] = gotmp
	env["TILLR_NOTIFY_DIR"] = notifyDir
	env["XDG_CONFIG_HOME"] = xdgConfig
	env["YOLO_DURABLE_DIR"] = absScratch
	env["GIT_CONFIG_NOSYSTEM"] = "1"
	env["GIT_CONFIG_GLOBAL"] = filepath.Join(absScratch, "gitconfig")
	env["GIT_CEILING_DIRECTORIES"] = WithGitCeiling(env["GIT_CEILING_DIRECTORIES"], absScratch)
	env["TZ"] = "UTC"
	for _, k := range GitSelectionVars {
		delete(env, k)
	}
	for _, k := range GitConfigOverrideVars {
		delete(env, k)
	}
	for k := range env {
		if strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
			delete(env, k)
		}
	}
	return gotmp
}

// WithGitCeiling appends dir to a GIT_CEILING_DIRECTORIES list, dropping empty and duplicate entries.
func WithGitCeiling(existing, dir string) string {
	if dir == "" {
		return existing
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		absDir = dir
	}
	var out []string
	seen := make(map[string]bool)
	for _, entry := range filepath.SplitList(existing) {
		if entry == "" || seen[entry] {
			continue
		}
		seen[entry] = true
		out = append(out, entry)
	}
	if !seen[absDir] {
		out = append(out, absDir)
	}
	return strings.Join(out, string(os.PathListSeparator))
}
