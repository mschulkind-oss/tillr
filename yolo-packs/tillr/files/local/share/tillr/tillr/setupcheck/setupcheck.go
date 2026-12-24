package setupcheck

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/definition"
)

const relBackendsPrefix = "tools/tillr-run/backends/"

var workflowRefShape = regexp.MustCompile(`^[a-z][a-z0-9-]*@v[1-9][0-9]*$`)

const tillrModuleLine = "module github.com/mschulkind-oss/tillr\n"

// resolveCheckoutDirFrom looks for a tillr source checkout from the directory of exe
// and from cwd: a binary in the checkout, or a start at its root, module root or
// package subdirectory. The checkout is verified by moduleRel declaring moduleLine.
func resolveCheckoutDirFrom(exe, cwd, moduleRel, moduleLine string) (string, bool) {
	var dirs []string
	if exe != "" {
		dirs = append(dirs, filepath.Dir(exe))
	}
	if cwd != "" {
		dirs = append(dirs, cwd)
	}
	for _, dir := range dirs {
		checkout := dir
		parent := filepath.Dir(dir)
		grandparent := filepath.Dir(parent)
		switch {
		case filepath.Base(parent) == "tools":
			checkout = grandparent
		case filepath.Base(grandparent) == "tools":
			checkout = filepath.Dir(grandparent)
		}
		module, err := os.ReadFile(filepath.Join(checkout, moduleRel))
		if err == nil && strings.HasPrefix(string(module), moduleLine) {
			return checkout, true
		}
	}
	return "", false
}

// resolveExecutable returns the running executable with symlinks followed, so a
// <prefix>/bin/tillr symlink into Cellar/tillr/<ver>/bin resolves beside its files.
// Linux appends " (deleted)" to a replaced binary's path; that suffix is stripped first.
func resolveExecutable() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return evalExecutable(exe)
}

func evalExecutable(exe string) string {
	exe = strings.TrimSuffix(exe, " (deleted)")
	if exe == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

// CheckoutWorkflowsDir returns <checkout>/config/tillr/workflows when root is the tools
// directory of a verified tillr source checkout (tools/tillr or tools/tillr-item declaring
// its module) and that directory exists.
func CheckoutWorkflowsDir(root string) (string, bool) {
	if filepath.Base(root) != "tools" {
		return "", false
	}
	checkout := filepath.Dir(root)
	verified := false
	for _, m := range [][2]string{
		{"tillr", tillrModuleLine},
		{"tillr-item", "module github.com/mschulkind-oss/tillr-item\n"},
	} {
		mod, err := os.ReadFile(filepath.Join(root, m[0], "go.mod"))
		if err == nil && strings.HasPrefix(string(mod), m[1]) {
			verified = true
		}
	}
	if !verified {
		return "", false
	}
	wfDir := filepath.Join(checkout, "config", "tillr", "workflows")
	if info, err := os.Stat(wfDir); err == nil && info.IsDir() {
		return wfDir, true
	}
	return "", false
}

// ResolveInstallRoot resolves the install root for this process: see ResolveInstallRootFrom.
func ResolveInstallRoot() (string, error) {
	cwd, _ := os.Getwd()
	return ResolveInstallRootFrom(os.Getenv("TILLR_INSTALL_ROOT"), resolveExecutable(), cwd)
}

// ResolveInstallRootFrom resolves the install root in four rungs. First, an explicit
// envRoot (TILLR_INSTALL_ROOT) must be absolute and is returned without fallback.
// Second, <exe>/../../share/tillr when it holds tillr/buildstamp/support-revision or
// tillr-run/backends. Third, <checkout>/tools when exePath or cwd is in a tillr source checkout.
// Fourth, the user install root: $XDG_DATA_HOME/tillr (when absolute), else $HOME/.local/share/tillr,
// probed with the same markers as the second rung. A share rung is used only when its
// support-revision matches this binary. Otherwise, or when no rung holds an install, the
// embedded support files are self-extracted into <user cache>/tillr/support/<digest>.
// A stale share is returned only when that extraction fails.
func ResolveInstallRootFrom(envRoot, exePath, cwd string) (string, error) {
	if envRoot != "" {
		if !filepath.IsAbs(envRoot) {
			return "", fmt.Errorf("TILLR_INSTALL_ROOT must be absolute: %s", envRoot)
		}
		return envRoot, nil
	}
	exePath = evalExecutable(exePath)
	var staleShare string
	if exePath != "" {
		share := filepath.Join(filepath.Dir(filepath.Dir(exePath)), "share", "tillr")
		if installShareMatches(share) {
			return share, nil
		}
		staleShare = keepStale(staleShare, share)
	}
	if checkout, ok := resolveCheckoutDirFrom(exePath, cwd,
		filepath.Join("tools", "tillr", "go.mod"), tillrModuleLine); ok {
		return filepath.Join(checkout, "tools"), nil
	}
	if share, ok := userInstallShare(); ok {
		if installShareMatches(share) {
			return share, nil
		}
		staleShare = keepStale(staleShare, share)
	}
	if cacheHome, err := os.UserCacheDir(); err == nil {
		if dir, err := extractEmbeddedSupport(cacheHome); err == nil {
			return dir, nil
		} else if staleShare == "" {
			return "", err
		}
	}
	if staleShare != "" {
		return staleShare, nil
	}
	return "", fmt.Errorf("cannot locate tillr installation root; set TILLR_INSTALL_ROOT")
}

// keepStale returns the first install share that holds a tillr install whose support revision
// differs from this binary's, so a failed self-extraction can still fall back to it.
func keepStale(current, share string) string {
	if current == "" && installShareHasMarker(share) {
		return share
	}
	return current
}

// installShareMatches reports whether share holds a tillr install recording this binary's
// support revision.
func installShareMatches(share string) bool {
	rev, _, err := ReadInstallSupportRevision(share)
	return err == nil && rev == buildstamp.SupportRevision()
}

// installShareHasMarker reports whether share holds a tillr install: the build stamp
// support revision or the tillr-run backends directory.
func installShareHasMarker(share string) bool {
	for _, marker := range []string{
		filepath.Join(share, "tillr", "buildstamp", "support-revision"),
		filepath.Join(share, "tillr-run", "backends"),
	} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// userInstallShare returns the user install root under the XDG data home (an absolute
// XDG_DATA_HOME, else $HOME/.local/share) when it holds a tillr install.
func userInstallShare() (string, bool) {
	dataHome := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(dataHome) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		dataHome = filepath.Join(home, ".local", "share")
	}
	share := filepath.Join(dataHome, "tillr")
	return share, installShareHasMarker(share)
}

// ReadInstallSupportRevision reads <installRoot>/tillr/buildstamp/support-revision.
func ReadInstallSupportRevision(installRoot string) (string, string, error) {
	path := filepath.Join(installRoot, "tillr", "buildstamp", "support-revision")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", path, err
	}
	return strings.TrimSpace(string(data)), path, nil
}

// CheckSupportFile verifies that path exists and is a regular file.
func CheckSupportFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

// CheckGateRunner verifies that <installRoot>/tillr-gate/<name> exists as a regular file.
func CheckGateRunner(name string) (string, string, error) {
	installRoot, err := ResolveInstallRoot()
	if err != nil {
		return "", "", err
	}
	path := filepath.Join(installRoot, "tillr-gate", name)
	if err := CheckSupportFile(path); err != nil {
		return installRoot, path, fmt.Errorf("installed gate runner %s: %w", path, err)
	}
	return installRoot, path, nil
}

func resolveRunModuleDir(target string) (string, error) {
	root, err := ResolveInstallRoot()
	if err != nil {
		return "", fmt.Errorf("cannot locate tillr installation for %s: %w", target, err)
	}
	return filepath.Join(root, "tillr-run"), nil
}

func resolveBackendsDir() (string, error) {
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

func checkExecutableFile(adapter, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("adapter %q (%s) is missing: %w", adapter, path, err)
		}
		return "", fmt.Errorf("adapter %q (%s): %w", adapter, path, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("adapter %q (%s) is a directory, not an executable file", adapter, path)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("adapter %q (%s) is not a regular file", adapter, path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("adapter %q (%s) is not executable", adapter, path)
	}
	return path, nil
}

// CheckAdapter resolves adapter against root (when relative) or tillr's
// installation/PATH, and verifies that the resolved path exists, is a regular
// file (not a directory), and has at least one executable bit set.
func CheckAdapter(root, adapter string) (string, error) {
	path, _, err := CheckAdapterWithOrigin(root, adapter)
	return path, err
}

// BuiltinAdapters maps tillr's built-in policy adapter names to their path under
// <tillr-run>/backends.
var BuiltinAdapters = map[string]string{
	"run-pi":     "pi/run-pi",
	"run-claude": "claude/run-claude",
	"run-agy":    "agy/run-agy",
	"run-muse":   "muse/run-muse",
	"run-native": "native/run-native",
}

// CheckAdapterWithOrigin behaves like CheckAdapter and also reports whether the
// adapter resolved from tillr's installation rather than root, an absolute path,
// or PATH.
func CheckAdapterWithOrigin(root, adapter string) (string, bool, error) {
	if adapter == "" {
		return "", false, fmt.Errorf("adapter must not be empty")
	}
	if rel, ok := BuiltinAdapters[adapter]; ok {
		modDir, err := resolveRunModuleDir("adapter " + adapter)
		if err != nil {
			return "", true, err
		}
		checked, err := checkExecutableFile(adapter, filepath.Join(modDir, "backends", filepath.FromSlash(rel)))
		return checked, true, err
	}
	if filepath.IsAbs(adapter) {
		checked, err := checkExecutableFile(adapter, adapter)
		return checked, false, err
	}
	if strings.ContainsRune(adapter, filepath.Separator) {
		firstPath := adapter
		if root != "" {
			base := root
			if absRoot, err := filepath.Abs(root); err == nil {
				base = absRoot
			}
			firstPath = filepath.Join(base, adapter)
		} else if absAdapter, err := filepath.Abs(adapter); err == nil {
			firstPath = absAdapter
		}
		if _, err := os.Stat(firstPath); err == nil {
			checked, err := checkExecutableFile(adapter, firstPath)
			return checked, false, err
		}
		clean := filepath.ToSlash(filepath.Clean(adapter))
		if rest, ok := strings.CutPrefix(clean, relBackendsPrefix); ok && rest != "" {
			backendsDir, err := resolveBackendsDir()
			if err != nil {
				return "", true, fmt.Errorf("adapter %q is missing (tried %s; installed backends fallback failed: %w)", adapter, firstPath, err)
			}
			installPath := filepath.Join(backendsDir, filepath.FromSlash(rest))
			checked, err := checkExecutableFile(adapter, installPath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return "", true, fmt.Errorf("adapter %q is missing (tried %s and %s): %w", adapter, firstPath, installPath, err)
				}
				return "", true, fmt.Errorf("adapter %q (tried %s, found %s): %w", adapter, firstPath, installPath, err)
			}
			return checked, true, nil
		}
		checked, err := checkExecutableFile(adapter, firstPath)
		return checked, false, err
	}
	resolved, err := exec.LookPath(adapter)
	if err != nil {
		return "", false, fmt.Errorf("adapter %q is missing from PATH: %w", adapter, err)
	}
	checked, err := checkExecutableFile(adapter, resolved)
	return checked, false, err
}

// ResolveBriefTemplate resolves the installed tillr-run brief template, or the
// source checkout's tools/tillr-run/backends/brief-template.md when invoked
// directly from tillr's source checkout.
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

func resolveWorkflowsDir() (string, error) {
	root, err := ResolveInstallRoot()
	if err != nil {
		return "", fmt.Errorf("cannot locate tillr installation for workflows: %w", err)
	}
	dir := filepath.Join(root, "workflows")
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("installed workflows directory %s is not a directory", dir)
		}
		return dir, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		if wfDir, ok := CheckoutWorkflowsDir(root); ok {
			return wfDir, nil
		}
	}
	return "", fmt.Errorf("installed workflows directory %s: %w", dir, err)
}

// ResolveWorkflow resolves ref (<name>@v<N>) in order:
//  1. A configured charter workflows directory (from .tillr.toml [charter])
//  2. <root>/config/tillr/workflows/<ref>.json
//  3. The active built-in charter workflow
//  4. Embedded git-lean charter workflows
//  5. Installed or checkout workflows fallback
func ResolveWorkflow(root, ref string) (string, WorkflowOrigin, error) {
	if !workflowRefShape.MatchString(ref) {
		return "", "", fmt.Errorf("workflow-reference: %q", ref)
	}
	charterPath, charterOrigin, charterFound, err := ResolveCharterWorkflowFile(root, ref)
	if err != nil {
		return "", "", err
	}
	if charterFound && charterOrigin != WorkflowOriginBuiltinCharter {
		return charterPath, charterOrigin, nil
	}
	if root != "" {
		repoPath := filepath.Join(root, "config", "tillr", "workflows", ref+".json")
		if _, err := os.Stat(repoPath); err == nil {
			return repoPath, WorkflowOriginRepo, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
	}
	if charterFound {
		return charterPath, charterOrigin, nil
	}
	if embeddedDir, ok, err := definition.BuiltinAssetsDir(definition.GitLeanName); err != nil {
		return "", "", err
	} else if ok {
		embeddedPath := filepath.Join(embeddedDir, "workflows", ref+".json")
		if _, err := os.Stat(embeddedPath); err == nil {
			return embeddedPath, WorkflowOriginBuiltinCharter, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
	}
	dir, err := resolveWorkflowsDir()
	if err != nil {
		return "", "", err
	}
	installedPath := filepath.Join(dir, ref+".json")
	if _, err := os.Stat(installedPath); err != nil {
		return "", "", err
	}
	return installedPath, WorkflowOriginInstall, nil
}

// ResolveWorkflowFile resolves ref (<name>@v<N>) against charter workflows first,
// then root/config/tillr/workflows, falling back to the tillr installation when no
// file exists in the operated repository. It returns the resolved path and whether
// it came from the repository or its charter (false means the installation fallback).
func ResolveWorkflowFile(root, ref string) (string, bool, error) {
	p, origin, err := ResolveWorkflow(root, ref)
	if err != nil {
		return "", false, err
	}
	return p, origin != WorkflowOriginInstall, nil
}
