package drain

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/mschulkind-oss/tillr/settings"
)

var sharedDependencyExcludeMu sync.Mutex

// reconcileSharedDependencies makes configured dependency directories in worktree refer to
// the main checkout only while every lockfile is byte-identical. Existing real directories
// and foreign symlinks are lane-owned and are never replaced.
func reconcileSharedDependencies(ctx context.Context, root, worktree string, deps []settings.SharedDependency, gitEnv []string, laneRoot string) error {
	for _, dep := range deps {
		rel := filepath.Clean(filepath.FromSlash(dep.Path))
		if !cleanSharedDependencyPath(rel) {
			return fmt.Errorf("shared dependency path %q is not a clean repository-relative path", dep.Path)
		}
		source := filepath.Join(root, rel)
		absoluteSource, err := filepath.Abs(source)
		if err != nil {
			return fmt.Errorf("resolving shared dependency source %s: %w", rel, err)
		}
		destination := filepath.Join(worktree, rel)
		if err := checkSharedDependencyParents(worktree, rel); err != nil {
			return err
		}

		info, err := os.Lstat(destination)
		if err == nil && info.Mode()&os.ModeSymlink == 0 {
			// A real dependency tree may hold a lane's own installed packages. Reuse is
			// strictly non-destructive and never adopts or replaces that tree.
			continue
		}
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("inspecting shared dependency path %s: %w", rel, err)
		}
		managedSymlink := false
		if err == nil {
			actual, readErr := os.Readlink(destination)
			if readErr != nil {
				return fmt.Errorf("reading shared dependency symlink %s: %w", rel, readErr)
			}
			if actual != absoluteSource {
				// This symlink is lane- or repository-owned, not one created by reuse.
				continue
			}
			managedSymlink = true
		}

		if !sharedDependenciesMatch(root, worktree, dep.Lockfiles) {
			if managedSymlink {
				if err := os.Remove(destination); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("removing stale shared dependency symlink %s: %w", rel, err)
				}
			}
			continue
		}
		sourceInfo, err := os.Stat(source)
		if os.IsNotExist(err) {
			if managedSymlink {
				if err := os.Remove(destination); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("removing shared dependency symlink without a source %s: %w", rel, err)
				}
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("inspecting shared dependency source %s: %w", rel, err)
		}
		if !sourceInfo.IsDir() {
			if managedSymlink {
				if err := os.Remove(destination); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("removing shared dependency symlink with non-directory source %s: %w", rel, err)
				}
			}
			continue
		}
		if managedSymlink {
			continue
		}
		ignored, err := sharedDependencyIgnored(ctx, worktree, rel, gitEnv, laneRoot)
		if err != nil {
			return err
		}
		if !ignored {
			return fmt.Errorf("shared dependency path %s is not ignored by git; add it to .gitignore before enabling reuse", rel)
		}
		if err := ensureSharedDependencyExcluded(ctx, worktree, rel, gitEnv, laneRoot); err != nil {
			return err
		}
		if err := prepareSharedDependencyParent(worktree, rel); err != nil {
			return err
		}
		if err := os.Symlink(absoluteSource, destination); err != nil {
			return fmt.Errorf("linking shared dependency %s: %w", rel, err)
		}
	}
	return nil
}

func checkSharedDependencyParents(worktree, rel string) error {
	parts := strings.Split(filepath.Clean(rel), string(filepath.Separator))
	current := worktree
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspecting parent for shared dependency %s: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("shared dependency %s has symlinked parent %s", rel, current)
		}
		if !info.IsDir() {
			return fmt.Errorf("shared dependency %s has non-directory parent %s", rel, current)
		}
	}
	return nil
}

func prepareSharedDependencyParent(worktree, rel string) error {
	parts := strings.Split(filepath.Clean(rel), string(filepath.Separator))
	current := worktree
	for _, part := range parts[:len(parts)-1] {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0o755); err != nil {
				return fmt.Errorf("creating parent for shared dependency %s: %w", rel, err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("inspecting parent for shared dependency %s: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("shared dependency %s has symlinked parent %s", rel, current)
		}
		if !info.IsDir() {
			return fmt.Errorf("shared dependency %s has non-directory parent %s", rel, current)
		}
	}
	return nil
}

func sharedDependenciesMatch(root, worktree string, lockfiles []string) bool {
	if len(lockfiles) == 0 {
		return false
	}
	for _, raw := range lockfiles {
		rel := filepath.Clean(filepath.FromSlash(raw))
		if !cleanSharedDependencyPath(rel) {
			return false
		}
		left, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return false
		}
		right, err := os.ReadFile(filepath.Join(worktree, rel))
		if err != nil || !bytes.Equal(left, right) {
			return false
		}
	}
	return true
}

func cleanSharedDependencyPath(path string) bool {
	return path != "." && path != "" && !filepath.IsAbs(path) && path != ".." &&
		!strings.HasPrefix(path, ".."+string(filepath.Separator)) &&
		path != ".git" && !strings.HasPrefix(path, ".git"+string(filepath.Separator))
}

func sharedDependencyIgnored(ctx context.Context, worktree, rel string, gitEnv []string, laneRoot string) (bool, error) {
	path := filepath.ToSlash(rel) + "/"
	out, err := sharedDependencyGit(ctx, worktree, gitEnv, laneRoot, "check-ignore", "-v", "--", path)
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return false, nil
		}
		return false, fmt.Errorf("checking whether shared dependency path %s is ignored: %w", rel, err)
	}
	fields := strings.SplitN(string(out), "\t", 2)
	if len(fields) != 2 {
		return false, fmt.Errorf("checking whether shared dependency path %s is ignored: malformed git output %q", rel, out)
	}
	source := strings.SplitN(fields[0], ":", 2)[0]
	isExclude, err := sharedDependencyExcludeSource(ctx, worktree, source, gitEnv, laneRoot)
	if err != nil {
		return false, err
	}
	if isExclude {
		return false, fmt.Errorf("shared dependency path %s is ignored by info/exclude, not .gitignore", rel)
	}
	if filepath.Base(filepath.FromSlash(source)) != ".gitignore" {
		return false, nil
	}
	return true, nil
}

func sharedDependencyExcludeSource(ctx context.Context, worktree, source string, gitEnv []string, laneRoot string) (bool, error) {
	out, err := sharedDependencyGit(ctx, worktree, gitEnv, laneRoot, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return false, fmt.Errorf("locating worktree exclusion file: %w", err)
	}
	exclude := filepath.Clean(strings.TrimSpace(string(out)))
	candidate := filepath.FromSlash(source)
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(worktree, candidate)
	}
	return filepath.Clean(candidate) == exclude || source == ".git/info/exclude" || source == "info/exclude", nil
}

func ensureSharedDependencyExcluded(ctx context.Context, worktree, rel string, gitEnv []string, laneRoot string) error {
	sharedDependencyExcludeMu.Lock()
	defer sharedDependencyExcludeMu.Unlock()

	_, err := sharedDependencyGit(ctx, worktree, gitEnv, laneRoot, "check-ignore", "-q", "--", filepath.ToSlash(rel))
	if err == nil {
		return nil
	}
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		return fmt.Errorf("checking whether shared dependency symlink %s is ignored: %w", rel, err)
	}

	out, err := sharedDependencyGit(ctx, worktree, gitEnv, laneRoot, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	if err != nil {
		return fmt.Errorf("locating worktree exclusion file: %w", err)
	}
	path := strings.TrimSpace(string(out))
	pattern := "/" + escapeGitIgnorePattern(filepath.ToSlash(rel))
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading worktree exclusion file: %w", err)
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSuffix(line, "\r") == pattern {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating worktree exclusion directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("opening worktree exclusion file: %w", err)
	}
	defer file.Close()
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		if _, err := file.WriteString("\n"); err != nil {
			return fmt.Errorf("appending worktree exclusion separator: %w", err)
		}
	}
	if _, err := file.WriteString(pattern + "\n"); err != nil {
		return fmt.Errorf("excluding shared dependency symlink %s: %w", rel, err)
	}
	return nil
}

func sharedDependencyGit(ctx context.Context, worktree string, gitEnv []string, laneRoot string, args ...string) (string, error) {
	gitBin := "git"
	if resolved, err := lookPathInEnv("git", gitEnv); err == nil {
		gitBin = resolved
	}
	cmd := exec.CommandContext(ctx, gitBin, append([]string{"-C", worktree}, args...)...)
	cmd.Env = withGitCeilingEnv(append(os.Environ(), gitEnv...), laneRoot)
	out, err := cmd.Output()
	return string(out), err
}

func escapeGitIgnorePattern(path string) string {
	var out strings.Builder
	for _, r := range path {
		if strings.ContainsRune(`\*?[]#! `, r) {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}
