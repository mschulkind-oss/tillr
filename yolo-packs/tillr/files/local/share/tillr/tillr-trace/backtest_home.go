package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// harnessCredentialFiles returns the relative credential allowlist under operator
// $HOME for the named harness. Session-history directories are never copied.
func harnessCredentialFiles(harness string) []string {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "", "pi":
		return []string{
			".pi/agent/auth.json",
			".pi/agent/models.json",
			".pi/agent/settings.json",
		}
	case "claude":
		return []string{
			".claude/.credentials.json",
		}
	case "codex":
		return []string{
			".codex/auth.json",
			".codex/config.toml",
		}
	case "agy":
		return []string{
			".gemini/antigravity-cli/antigravity-oauth-token",
			".gemini/antigravity-cli/settings.json",
		}
	default:
		return nil
	}
}

// stageTempHome creates a 0700 temporary HOME directory with XDG_* subdirectories,
// copies each existing credential file in relFiles from srcHome as a dereferenced
// 0600 regular file, and returns the staged file paths and isolated environment slice.
func stageTempHome(runHome, srcHome string, relFiles []string) (stagedFiles []string, env []string, err error) {
	if strings.TrimSpace(runHome) == "" {
		return nil, nil, fmt.Errorf("runHome must not be empty")
	}
	runHome = filepath.Clean(runHome)

	if err := ensurePrivateDir(runHome); err != nil {
		return nil, nil, err
	}

	xdgConfig := filepath.Join(runHome, ".config")
	xdgLocal := filepath.Join(runHome, ".local")
	xdgData := filepath.Join(xdgLocal, "share")
	xdgState := filepath.Join(xdgLocal, "state")
	xdgCache := filepath.Join(runHome, ".cache")

	for _, dir := range []string{xdgConfig, xdgLocal, xdgData, xdgState, xdgCache} {
		if err := ensurePrivateDir(dir); err != nil {
			return nil, nil, err
		}
	}

	if strings.TrimSpace(srcHome) != "" {
		for _, rel := range relFiles {
			cleanRel, err := sanitizeRelPath(rel)
			if err != nil {
				return nil, nil, err
			}
			srcPath := filepath.Join(srcHome, cleanRel)
			info, err := os.Stat(srcPath) // follows symlinks
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, nil, fmt.Errorf("stat credential %s: %w", srcPath, err)
			}
			if !info.Mode().IsRegular() {
				return nil, nil, fmt.Errorf("credential %s is not a regular file", srcPath)
			}

			dstPath, err := stageOneCredentialFile(runHome, srcPath, cleanRel)
			if err != nil {
				return nil, nil, err
			}
			stagedFiles = append(stagedFiles, dstPath)
		}
		envFiles, err := stageYoloAgentEnv(runHome, srcHome)
		if err != nil {
			return nil, nil, err
		}
		stagedFiles = append(stagedFiles, envFiles...)
	}

	env = buildIsolatedHomeEnv(runHome, xdgConfig, xdgData, xdgState, xdgCache)
	return stagedFiles, env, nil
}

func stageOneCredentialFile(runHome, srcPath, cleanRel string) (string, error) {
	dstPath := filepath.Join(runHome, cleanRel)
	if err := ensurePrivateDirTree(runHome, filepath.Dir(dstPath)); err != nil {
		return "", err
	}
	if err := copyFile0600(srcPath, dstPath); err != nil {
		return "", err
	}
	return dstPath, nil
}

// stageYoloAgentEnv copies .config/yolo-agent-env/* scripts (such as pi.sh,
// provider-keys/pi.sh, and sessions/<id>/*) into runHome so YOLO launcher
// wrappers can load provider API keys even under an isolated HOME.
func stageYoloAgentEnv(runHome, srcHome string) ([]string, error) {
	srcRoot := filepath.Join(srcHome, ".config", "yolo-agent-env")
	info, err := os.Stat(srcRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat %s: %w", srcRoot, err)
	}
	if !info.IsDir() {
		return nil, nil
	}

	var staged []string
	err = filepath.WalkDir(srcRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		st, err := os.Stat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("stat credential %s: %w", path, err)
		}
		if !st.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(srcHome, path)
		if err != nil {
			return fmt.Errorf("relative credential %s: %w", path, err)
		}
		dstPath, err := stageOneCredentialFile(runHome, path, rel)
		if err != nil {
			return err
		}
		staged = append(staged, dstPath)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return staged, nil
}

// scrubTempHome removes staged credential files and ephemeral cache directories
// (such as .cache and any fallback go/pkg/mod) under runHome, ignoring missing paths.
func scrubTempHome(runHome string, stagedCreds []string) error {
	var errs []error
	for _, p := range stagedCreds {
		if p == "" {
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("scrub %s: %w", p, err))
		}
	}
	if strings.TrimSpace(runHome) != "" {
		runHome = filepath.Clean(runHome)
		for _, rel := range []string{
			".cache",
			filepath.Join("go", "pkg", "mod"),
		} {
			target := filepath.Join(runHome, rel)
			if err := removeAllForce(target); err != nil {
				errs = append(errs, fmt.Errorf("scrub cache %s: %w", target, err))
			}
		}
	}
	return errors.Join(errs...)
}

func removeAllForce(path string) error {
	err := os.RemoveAll(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	return os.RemoveAll(path)
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("chmod 0700 %s: %w", dir, err)
	}
	return nil
}

func ensurePrivateDirTree(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return fmt.Errorf("relative dir %s: %w", target, err)
	}
	if rel == "." {
		return nil
	}
	cur := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if err := ensurePrivateDir(cur); err != nil {
			return err
		}
	}
	return nil
}

func sanitizeRelPath(rel string) (string, error) {
	if strings.TrimSpace(rel) == "" {
		return "", fmt.Errorf("credential relative path must not be empty")
	}
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("credential path %q must be relative", rel)
	}
	cleaned := filepath.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("credential path %q escapes runHome", rel)
	}
	return cleaned, nil
}

func copyFile0600(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open credential %s: %w", srcPath, err)
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create staged credential %s: %w", dstPath, err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return fmt.Errorf("copy credential %s -> %s: %w", srcPath, dstPath, err)
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return fmt.Errorf("close staged credential %s: %w", dstPath, err)
	}
	if err := os.Chmod(dstPath, 0o600); err != nil {
		_ = os.Remove(dstPath)
		return fmt.Errorf("chmod 0600 %s: %w", dstPath, err)
	}
	return nil
}

// buildIsolatedHomeEnv redirects HOME and XDG_* into runHome while preserving
// shared GOCACHE and GOMODCACHE so Go subprocesses do not rebuild stdlib.
func buildIsolatedHomeEnv(home, xdgConfig, xdgData, xdgState, xdgCache string) []string {
	overrides := map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": xdgConfig,
		"XDG_DATA_HOME":   xdgData,
		"XDG_STATE_HOME":  xdgState,
		"XDG_CACHE_HOME":  xdgCache,
	}
	overrideOrder := []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"}

	if strings.TrimSpace(os.Getenv("GOCACHE")) == "" {
		if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
			defaultGoCache := filepath.Join(cacheDir, "go-build")
			if info, err := os.Stat(defaultGoCache); err == nil && info.IsDir() {
				overrides["GOCACHE"] = defaultGoCache
				overrideOrder = append(overrideOrder, "GOCACHE")
			}
		}
	}
	if strings.TrimSpace(os.Getenv("GOMODCACHE")) == "" && strings.TrimSpace(os.Getenv("GOPATH")) == "" {
		if hostHome, err := os.UserHomeDir(); err == nil && hostHome != "" {
			defaultModCache := filepath.Join(hostHome, "go", "pkg", "mod")
			if info, err := os.Stat(defaultModCache); err == nil && info.IsDir() {
				overrides["GOMODCACHE"] = defaultModCache
				overrideOrder = append(overrideOrder, "GOMODCACHE")
			}
		}
	}

	base := os.Environ()
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, replaced := overrides[key]; replaced {
				continue
			}
		}
		out = append(out, entry)
	}
	for _, k := range overrideOrder {
		out = append(out, k+"="+overrides[k])
	}
	return out
}
