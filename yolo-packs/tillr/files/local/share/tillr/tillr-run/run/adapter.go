package run

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/mschulkind-oss/tillr/setupcheck"
)

func resolveRunModuleDir(target string) (string, error) {
	root, err := setupcheck.ResolveInstallRoot()
	if err != nil {
		return "", fmt.Errorf("cannot locate tillr installation for %s: %w", target, err)
	}
	return filepath.Join(root, "tillr-run"), nil
}

// ResolveBackendsDir resolves the installed tillr-run backends directory, or the
// source checkout's tools/tillr-run/backends when invoked directly from tillr's
// source checkout. It never falls back to an operated repository's tools/.
func ResolveBackendsDir() (string, error) {
	modDir, err := resolveRunModuleDir("backends directory")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(modDir, "backends")
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("installed backends directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("installed backends directory %s is not a directory", dir)
	}
	return dir, nil
}

// ResolveBriefTemplate resolves the installed tillr-run brief template, or the
// source checkout's tools/tillr-run/backends/brief-template.md when invoked
// directly from tillr's source checkout. It never falls back to an operated
// repository's tools/.
func ResolveBriefTemplate() (string, error) {
	modDir, err := resolveRunModuleDir("brief template")
	if err != nil {
		return "", err
	}
	path := filepath.Join(modDir, "backends", "brief-template.md")
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("installed brief template %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("installed brief template %s is not a regular file", path)
	}
	return path, nil
}

// ResolvePolicyAdapter resolves only tillr's built-in policy names. Other command
// names and explicit paths keep their existing semantics.
func ResolvePolicyAdapter(adapter string) (string, error) {
	rel, ok := setupcheck.BuiltinAdapters[adapter]
	if !ok {
		return adapter, nil
	}
	modDir, err := resolveRunModuleDir("adapter " + adapter)
	if err != nil {
		return "", err
	}
	path := filepath.Join(modDir, "backends", filepath.FromSlash(rel))
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("installed adapter %s: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", fmt.Errorf("installed adapter %s is not an executable file", path)
	}
	return path, nil
}
